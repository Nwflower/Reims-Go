package vmmdriver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestPortForwardUnmarshalReimsVMMWireFormat(t *testing.T) {
	// Exact JSON format emitted by reims-vmm 0.3.0 BoundPortForward.
	raw := `{"event":"ready","forwards":[{"guest":22,"host":"127.0.0.1:63699","proto":"tcp"}],"pid":13868,"protocol":1}`
	var ev ReadyEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatalf("unmarshal ready event: %v", err)
	}
	if ev.Protocol != 1 || ev.PID != 13868 {
		t.Fatalf("unexpected ready header: %+v", ev)
	}
	if len(ev.Forwards) != 1 {
		t.Fatalf("expected 1 forward, got %d", len(ev.Forwards))
	}
	fw := ev.Forwards[0]
	if fw.Host != "127.0.0.1" || fw.HostPort != 63699 || fw.GuestPort != 22 || fw.Proto != "tcp" {
		t.Fatalf("unexpected parsed forward: %+v", fw)
	}
}

// TestRealReimsVMMEndToEnd verifies vmmdriver driving a real reims-vmm.exe binary
// against the official Debian 13 netboot kernel & initrd when both are present locally.
func TestRealReimsVMMEndToEnd(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("REIMS_REAL_VMM_E2E") != "1" {
		t.Skip("set REIMS_REAL_VMM_E2E=1 on Windows to run real WHP vmmdriver E2E")
	}
	vmmExe := strings.TrimSpace(os.Getenv("REIMS_VMM_EXE"))
	kernel := strings.TrimSpace(os.Getenv("REIMS_VMM_TEST_KERNEL"))
	initrd := strings.TrimSpace(os.Getenv("REIMS_VMM_TEST_INITRD"))
	if vmmExe == "" || kernel == "" || initrd == "" {
		t.Skip("set REIMS_VMM_EXE, REIMS_VMM_TEST_KERNEL, and REIMS_VMM_TEST_INITRD to run real WHP E2E")
	}
	for _, p := range []string{vmmExe, kernel, initrd} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("real E2E asset unavailable (%s): %v", p, err)
		}
	}

	dataRoot := t.TempDir()
	d := Options{
		DataRoot:             func() string { return dataRoot },
		VMMPath:              vmmExe,
		ReadyTimeout:         15 * time.Second,
		ACPIShutdownTimeout:  2 * time.Second, // Debian netboot initrd omits button.ko, exercises ACPI->force fallback
		ForceShutdownTimeout: 5 * time.Second,
	}.NewDriver()
	defer d.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Create a tiny cloud-init user-data file to test CIDATA wiring end-to-end.
	udPath := filepath.Join(dataRoot, "user-data")
	if err := os.WriteFile(udPath, []byte("#cloud-config\nhostname: reims-e2e\n"), 0o644); err != nil {
		t.Fatalf("write user-data: %v", err)
	}

	const vmName = "debian-e2e"
	if err := d.Create(ctx, driver.CreateRequest{
		Name: vmName,
		Options: map[string]any{
			"kernel":               kernel,
			"initrd":               initrd,
			"cmdline":              "console=ttyS0,115200n8 DEBIAN_FRONTEND=text",
			"cpus":                 2,
			"memory_mib":           1024,
			"distro":               "debian",
			"version":              "13",
			"ssh_user":             "debian",
			"net_enabled":          true,
			"ssh_port":             22,
			"cloud_init_user_data": udPath,
		},
	}, nil, nil); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if _, err := d.Start(ctx, driver.StartRequest{
		Ref: driver.VMRef{DriverID: d.ID(), Name: vmName},
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	vm, err := d.Show(ctx, vmName)
	if err != nil {
		t.Fatalf("Show failed: %v", err)
	}
	if vm.State != "running" {
		t.Fatalf("expected running state, got %q", vm.State)
	}
	if vm.SSHPort <= 0 {
		t.Fatalf("expected dynamically assigned SSHPort > 0 from ready event, got %d (data=%+v)", vm.SSHPort, vm.DriverData)
	}

	eps, err := d.Endpoints(ctx, vmName)
	if err != nil {
		t.Fatalf("Endpoints failed: %v", err)
	}
	foundSSH := false
	for _, ep := range eps {
		if ep.Kind == driver.EndpointSSH && ep.Host == "127.0.0.1" && ep.Port == vm.SSHPort && ep.Ready {
			foundSSH = true
		}
	}
	if !foundSSH {
		t.Fatalf("expected ready 127.0.0.1:%d SSH endpoint, got %+v", vm.SSHPort, eps)
	}

	// Wait up to 12s for Debian kernel + initramfs to emit kernel banner and /init to serial.log.
	deadline := time.Now().Add(12 * time.Second)
	var serialLog string
	for time.Now().Before(deadline) {
		serialLog, err = d.ReadLogs(ctx, vmName, true)
		if err == nil && strings.Contains(serialLog, "Linux version") && strings.Contains(serialLog, "Run /init") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !strings.Contains(serialLog, "Linux version") || !strings.Contains(serialLog, "Run /init") {
		t.Fatalf("expected Debian kernel banner and /init in serial.log, got %d bytes:\n%s", len(serialLog), serialLog)
	}

	// Exercise Control Plane v1 serial.write RPC against live reims-vmm.exe.
	if err := d.SerialWrite(ctx, vmName, "\r"); err != nil {
		t.Fatalf("SerialWrite RPC failed: %v", err)
	}

	// Graceful stop (ACPI power button -> fallback to force when netboot initrd ignores KEY_POWER).
	if err := d.Stop(ctx, vmName, false, nil, nil); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	vmAfter, err := d.Show(ctx, vmName)
	if err != nil {
		t.Fatalf("Show after Stop failed: %v", err)
	}
	if vmAfter.State != "stopped" {
		t.Fatalf("expected stopped state after Stop, got %q", vmAfter.State)
	}

	if err := d.Delete(ctx, vmName, false, nil, nil); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	vms, err := d.List(ctx)
	if err != nil {
		t.Fatalf("List after Delete failed: %v", err)
	}
	if len(vms) != 0 {
		t.Fatalf("expected 0 VMs after Delete, got %d", len(vms))
	}
	t.Logf("REAL E2E PASS: vm=%s dynamic_ssh=127.0.0.1:%d serial_log_bytes=%d", vmName, vm.SSHPort, len(serialLog))
}
