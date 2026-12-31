# device-plugin

Kubernetes device plugin for the servonet nodes. Exposes host hardware as
schedulable **extended resources** so workloads can use accelerators **without
`privileged: true` or `hostPath` mounts**:

| Resource | Host devices | Granularity | Use case |
|---|---|---|---|
| `servonet/accel` | `/dev/accel/accel*` | one device per NPU node | RK3588 NPU (mainline `accel/rocket` driver) for llama.cpp / ggml-rocket |
| `servonet/dvb` | `/dev/dvb/adapter*` | one device per adapter (all frontend/demux/dvr/ca nodes injected together) | TVHeadend DVB tuners |

## Why a device plugin (and not CDI specs alone)

containerd has **no native pod-level CDI request mechanism**: Kubernetes
consumes CDI devices through device plugins (KEP-4009) or DRA. The plugin
therefore uses the classic `ContainerAllocateResponse.Devices` (`DeviceSpec`)
path — supported by every CRI runtime — which delivers the device node **and**
its device-cgroup rule to the container. No CDI spec files are written on the
node; the `CdiDevices` field is intentionally unused.

Device ownership inside the container (uid/gid) comes from the pod's
`securityContext` via containerd's `device_ownership_from_security_context =
true`, already enabled in `provision/servonet/machineconfig.yaml.j2`.

## Usage

Request the resource in a pod spec (the device node appears at the same path
in the container, mode `rw`):

```yaml
resources:
  limits:
    servonet/accel: 1   # or servonet/dvb: 1
```

Nodes without a given device register zero devices for it, so the DaemonSet
runs cluster-wide and hotplugged adapters are picked up on the next rescan
(30s).

## Build & publish

Built by [`.github/workflows/device-plugin.yaml`](../../.github/workflows/device-plugin.yaml)
on a native arm64 runner. Push a `device-plugin-v*.*.*` tag (or use
`workflow_dispatch`) to publish `ghcr.io/lambchop4prez/device-plugin:<version>`.
Pin consumers to the published **digest** once it exists.

Local development (Go 1.27 via mise):

```sh
just # see repo .mise.toml for pinned tooling
go test ./...
go build -o device-plugin .
```

## Deployment

`cluster/apps/device-plugins/` — DaemonSet in the `device-plugins` namespace
(PSA `privileged` opt-in: the plugin needs `hostPath` for `/dev` and the
kubelet device-plugin socket dir, which `baseline` forbids). The plugin itself
runs as root with all capabilities dropped, read-only root filesystem, and
seccomp RuntimeDefault; it only enumerates devices and speaks the kubelet
device-plugin gRPC API. **The workloads it serves do not need privileged.**

## Verification status

- [x] `go vet` / `go test` / `go build` pass (Go 1.27, `k8s.io/kubelet`
      deviceplugin v1beta1 API v0.38.0)
- [x] Resource names accepted by the cluster's admission webhook
      (`servonet/accel`, `servonet/dvb` — server dry-run)
- [x] Image published + DaemonSet registered with kubelet — v0.1.0 live on all
      3 nodes; `servonet/accel: 1` allocatable on the RK1s (DVB `0` until
      hardware is attached)
- [x] Re-registration churn diagnosed + fixed (v0.1.1 timer fix, superseded by
      v0.1.2): the unconditional 2-minute fizzle timer tore down healthy
      ListAndWatch streams. But tearing the server down on a *rejected*
      registration also deleted the socket while the kubelet still held a
      stale registration for that endpoint → lab pods failed admission with
      `UnexpectedAdmissionError` ("no such file or directory"). v0.1.2 keeps
      the server + socket up for the pod's lifetime, refreshes the device map
      on an independent ticker, and retries registration in the background.
- [ ] Lab workloads switched off `privileged` onto `servonet/accel` —
      manifests updated; embed-lab scaled to 0 to stop the admission-failure
      pod loop; pending v0.1.2 rollout, then scale back to 1 + verify
- [ ] tvheadend switched onto `servonet/dvb` — pending DVB hardware + Phase 3