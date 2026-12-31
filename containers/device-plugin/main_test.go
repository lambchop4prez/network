package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnumerateAccel(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"accel0", "accel1"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte{}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "notadevice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}

	devs := enumerate("accel", dir)
	if len(devs) != 2 {
		t.Fatalf("want 2 devices, got %d: %+v", len(devs), devs)
	}
	seen := map[string]bool{}
	for _, d := range devs {
		seen[d.id] = true
		if len(d.paths) != 1 {
			t.Fatalf("accel device %q should have exactly 1 path, got %+v", d.id, d.paths)
		}
	}
	if !seen["accel0"] || !seen["accel1"] {
		t.Fatalf("unexpected ids: %+v", devs)
	}
}

func TestEnumerateDVb(t *testing.T) {
	dir := t.TempDir()
	adapter := filepath.Join(dir, "adapter0")
	if err := os.MkdirAll(adapter, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"frontend0", "demux0", "dvr0"} {
		if err := os.WriteFile(filepath.Join(adapter, n), []byte{}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Empty adapter directory: nothing to inject, must be skipped.
	if err := os.Mkdir(filepath.Join(dir, "adapter1"), 0o755); err != nil {
		t.Fatal(err)
	}

	devs := enumerate("dvb", dir)
	if len(devs) != 1 {
		t.Fatalf("want 1 device, got %d: %+v", len(devs), devs)
	}
	if devs[0].id != "adapter0" {
		t.Fatalf("unexpected id: %q", devs[0].id)
	}
	if len(devs[0].paths) != 3 {
		t.Fatalf("adapter0 should have 3 device nodes, got %+v", devs[0].paths)
	}
}

func TestEnumerateMissingDir(t *testing.T) {
	devs := enumerate("accel", filepath.Join(t.TempDir(), "nope"))
	if len(devs) != 0 {
		t.Fatalf("want 0 devices for missing dir, got %+v", devs)
	}
}
