// Command device-plugin exposes host hardware devices to Kubernetes pods as
// schedulable extended resources, so workloads can use accelerators without
// privileged: true or hostPath mounts.
//
// Supported resources (one per process, selected with --resource):
//
//	servonet/accel — /dev/accel/accel*  (RK3588 NPU, mainline accel/rocket driver)
//	servonet/dvb   — /dev/dvb/adapter*  (DVB adapters; one device per adapter,
//	                 allocating it injects all of its child device nodes)
//
// The DaemonSet runs one container per resource (see
// cluster/apps/device-plugins/plugin/daemonset.yaml). Each container listens
// on its own socket under /var/lib/kubelet/device-plugins and registers with
// the kubelet device plugin registration service.
//
// Allocation uses the classic ContainerAllocateResponse.Devices (DeviceSpec)
// path, which every CRI runtime supports. The newer CdiDevices field
// (KEP-4009) is intentionally NOT used: containerd consumes CDI devices only
// through device plugins/DRA, and the DeviceSpec path already delivers the
// device node plus its cgroup rule without any CDI spec files on the node.
// Device uid/gid inside the container comes from the pod securityContext via
// containerd's device_ownership_from_security_context (see
// provision/servonet/machineconfig.yaml.j2).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

const (
	defaultKubeletSocket = "/var/lib/kubelet/device-plugins/kubelet.sock"
	defaultSocketDir     = "/var/lib/kubelet/device-plugins"
	defaultRescan        = 30 * time.Second

	// If the kubelet accepts our registration but never opens a
	// ListAndWatch stream, re-register anyway.
	watchStartTimeout = 2 * time.Minute
)

type kindConfig struct {
	resource string
	baseDir  string
	socket   string
}

var kinds = map[string]kindConfig{
	"accel": {resource: "servonet/accel", baseDir: "/dev/accel", socket: "servonet-accel.sock"},
	"dvb":   {resource: "servonet/dvb", baseDir: "/dev/dvb", socket: "servonet-dvb.sock"},
}

// device is one schedulable unit: a single accel node, or a DVB adapter with
// all of its child device nodes (frontend/demux/dvr/ca/net).
type device struct {
	id    string   // kubelet device ID, <= 63 chars ("accel0", "adapter0")
	paths []string // host paths injected into the container
}

// enumerate scans baseDir for devices of the given kind. A missing baseDir
// (node without that hardware) yields zero devices, not an error.
func enumerate(kind, baseDir string) []device {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("warn: cannot scan %s: %v", baseDir, err)
		}
		return nil
	}

	var out []device
	switch kind {
	case "accel":
		// Each /dev/accel/accelN is its own device.
		for _, e := range entries {
			if e.IsDir() || len(e.Name()) < 6 || e.Name()[:5] != "accel" {
				continue
			}
			p := filepath.Join(baseDir, e.Name())
			out = append(out, device{id: e.Name(), paths: []string{p}})
		}
	case "dvb":
		// Each /dev/dvb/adapterN directory is one device; injecting it
		// means injecting every device node inside.
		for _, e := range entries {
			if !e.IsDir() || len(e.Name()) < 8 || e.Name()[:7] != "adapter" {
				continue
			}
			adapterDir := filepath.Join(baseDir, e.Name())
			nodes, err := os.ReadDir(adapterDir)
			if err != nil {
				log.Printf("warn: cannot scan %s: %v", adapterDir, err)
				continue
			}
			var paths []string
			for _, n := range nodes {
				if n.IsDir() {
					continue
				}
				paths = append(paths, filepath.Join(adapterDir, n.Name()))
			}
			if len(paths) == 0 {
				continue
			}
			out = append(out, device{id: e.Name(), paths: paths})
		}
	}
	return out
}

// watchState carries the per-registration-cycle channels that ListAndWatch
// signals: started fires when the kubelet opens the stream, ended fires when
// the stream terminates (kubelet restart, pod shutdown, or our teardown).
type watchState struct {
	started     chan struct{}
	startedOnce sync.Once
	ended       chan struct{}
	endedOnce   sync.Once
}

type server struct {
	pluginapi.UnimplementedDevicePluginServer

	kind       string
	cfg        kindConfig
	socketPath string

	mu       sync.Mutex
	watch    *watchState
	latest   map[string]device
	grpcSrv  *grpc.Server
	listener net.Listener
}

func (s *server) snapshot() map[string]device {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]device, len(s.latest))
	for k, v := range s.latest {
		m[k] = v
	}
	return m
}

func (s *server) rescan() map[string]device {
	devs := enumerate(s.kind, s.cfg.baseDir)
	m := make(map[string]device, len(devs))
	for _, d := range devs {
		m[d.id] = d
	}
	s.mu.Lock()
	s.latest = m
	s.mu.Unlock()
	return m
}

func (s *server) GetDevicePluginOptions(_ context.Context, _ *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return &pluginapi.DevicePluginOptions{
		PreStartRequired:                false,
		GetPreferredAllocationAvailable: false,
	}, nil
}

func (s *server) GetPreferredAllocation(_ context.Context, _ *pluginapi.PreferredAllocationRequest) (*pluginapi.PreferredAllocationResponse, error) {
	// No preference: any healthy device is equivalent.
	return &pluginapi.PreferredAllocationResponse{}, nil
}

func (s *server) ListAndWatch(_ *pluginapi.Empty, stream grpc.ServerStreamingServer[pluginapi.ListAndWatchResponse]) error {
	w := s.currentWatch()
	w.startedOnce.Do(func() { close(w.started) })
	defer w.endedOnce.Do(func() { close(w.ended) })

	ctx := stream.Context()
	ticker := time.NewTicker(defaultRescan)
	defer ticker.Stop()

	for {
		devs := s.rescan()
		resp := &pluginapi.ListAndWatchResponse{}
		for _, d := range devs {
			resp.Devices = append(resp.Devices, &pluginapi.Device{
				ID:     d.id,
				Health: pluginapi.Healthy,
			})
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *server) Allocate(_ context.Context, req *pluginapi.AllocateRequest) (*pluginapi.AllocateResponse, error) {
	byID := s.snapshot()
	resp := &pluginapi.AllocateResponse{}
	for _, cr := range req.GetContainerRequests() {
		car := &pluginapi.ContainerAllocateResponse{}
		for _, id := range cr.GetDevicesIds() {
			d, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("device %q is no longer available", id)
			}
			for _, p := range d.paths {
				car.Devices = append(car.Devices, &pluginapi.DeviceSpec{
					ContainerPath: p,
					HostPath:      p,
					Permissions:   "rw",
				})
			}
		}
		resp.ContainerResponses = append(resp.ContainerResponses, car)
	}
	return resp, nil
}

func (s *server) PreStartContainer(_ context.Context, _ *pluginapi.PreStartContainerRequest) (*pluginapi.PreStartContainerResponse, error) {
	return &pluginapi.PreStartContainerResponse{}, nil
}

func (s *server) currentWatch() *watchState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watch
}

func (s *server) resetWatch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watch = &watchState{
		started: make(chan struct{}),
		ended:   make(chan struct{}),
	}
}

func (s *server) start() error {
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o750); err != nil {
		return err
	}
	if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lis, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return err
	}
	srv := grpc.NewServer()
	pluginapi.RegisterDevicePluginServer(srv, s)
	s.mu.Lock()
	s.grpcSrv = srv
	s.listener = lis
	s.mu.Unlock()
	go srv.Serve(lis)
	return nil
}

func (s *server) stop() {
	s.mu.Lock()
	srv, lis := s.grpcSrv, s.listener
	s.grpcSrv, s.listener = nil, nil
	s.mu.Unlock()
	if srv != nil {
		srv.Stop()
	}
	if lis != nil {
		lis.Close()
	}
	os.Remove(s.socketPath)
}

func (s *server) register(kubeletSocket string) error {
	conn, err := grpc.NewClient("unix://"+kubeletSocket,
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = pluginapi.NewRegistrationClient(conn).Register(ctx, &pluginapi.RegisterRequest{
		Version:      pluginapi.SupportedVersions[0],
		Endpoint:     filepath.Base(s.socketPath),
		ResourceName: s.cfg.resource,
		Options: &pluginapi.DevicePluginOptions{
			PreStartRequired: false,
		},
	})
	return err
}

// run keeps the plugin server (and its socket) up for the pod's lifetime and
// drives registration. The socket must NOT be torn down on a rejected
// registration: the kubelet may still hold a stale registration for this
// socket path (e.g. right after a plugin rollout) and rejects re-registration
// with "device plugin already connected", while its in-flight Allocate calls
// keep dialing the socket. Deleting the socket between retries breaks those
// calls ("no such file or directory" → pods fail with UnexpectedAdmissionError).
// So: start once, keep it up, and retry registration in the background.
func (s *server) run(ctx context.Context, kubeletSocket string) error {
	if err := s.start(); err != nil {
		return fmt.Errorf("plugin server: %w", err)
	}
	defer s.stop()

	// Keep the device map fresh independent of ListAndWatch so Allocate can
	// serve current devices even when the kubelet never opens a watch stream
	// (it may still be running off a stale registration for this socket).
	go s.scanLoop(ctx)

	regBackoff := time.Second
	for {
		s.resetWatch()
		w := s.currentWatch()

		if err := s.register(kubeletSocket); err != nil {
			// Rejected — e.g. "device plugin already connected" while the
			// kubelet holds a stale registration for this socket path. Keep
			// the server up so allocations keep working; retry with backoff.
			log.Printf("registration failed (%v); keeping server up", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(regBackoff):
			}
			regBackoff = min(regBackoff*2, 30*time.Second)
			continue
		}
		log.Printf("registered %s on %s", s.cfg.resource, s.socketPath)
		regBackoff = time.Second

		// Registration accepted: wait for the kubelet to open the
		// ListAndWatch stream, then wait for that stream to end (kubelet
		// restart or pod shutdown) before re-registering. Never tear a
		// healthy stream down on a timer.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ended:
			log.Printf("ListAndWatch stream ended; re-registering")
		case <-w.started:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-w.ended:
				log.Printf("ListAndWatch stream ended; re-registering")
			}
		case <-time.After(watchStartTimeout):
			log.Printf("no ListAndWatch after registration; re-registering")
		}
	}
}

// scanLoop refreshes the device map on a ticker so Allocate can serve current
// devices even when no ListAndWatch stream is open.
func (s *server) scanLoop(ctx context.Context) {
	t := time.NewTicker(defaultRescan)
	defer t.Stop()
	for {
		s.rescan()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func main() {
	kind := flag.String("resource", "", "device kind to serve: accel | dvb")
	kubeletSocket := flag.String("kubelet-socket", defaultKubeletSocket, "kubelet device plugin registration socket")
	socketDir := flag.String("socket-dir", defaultSocketDir, "directory for this plugin's unix socket")
	flag.Parse()

	cfg, ok := kinds[*kind]
	if !ok {
		log.Fatalf("unknown --resource %q (want accel or dvb)", *kind)
	}

	s := &server{
		kind:       *kind,
		cfg:        cfg,
		socketPath: filepath.Join(*socketDir, cfg.socket),
		latest:     map[string]device{},
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := s.run(ctx, *kubeletSocket); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatalf("device plugin exited: %v", err)
	}
}
