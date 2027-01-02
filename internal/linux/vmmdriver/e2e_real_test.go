package vmmdriver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"golang.org/x/crypto/ssh"
)

func TestPortForwardUnmarshalFyRunWireFormat(t *testing.T) {
	// Exact JSON format emitted by fyrun BoundPortForward.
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

// TestRealFyRunEndToEnd verifies vmmdriver driving a real fyrun.exe binary
// against the official Debian 13 netboot kernel & initrd when both are present locally.
func TestRealFyRunEndToEnd(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("REIMS_REAL_FYRUN_E2E") != "1" {
		t.Skip("set REIMS_REAL_FYRUN_E2E=1 on Windows to run real WHP FyRun E2E")
	}
	vmmExe := strings.TrimSpace(os.Getenv("REIMS_FYRUN_EXE"))
	kernel := strings.TrimSpace(os.Getenv("REIMS_FYRUN_TEST_KERNEL"))
	initrd := strings.TrimSpace(os.Getenv("REIMS_FYRUN_TEST_INITRD"))
	if vmmExe == "" || kernel == "" || initrd == "" {
		t.Skip("set REIMS_FYRUN_EXE, REIMS_FYRUN_TEST_KERNEL, and REIMS_FYRUN_TEST_INITRD to run real WHP E2E")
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

	// Exercise Control Plane v1 serial.write RPC against live fyrun.exe.
	if err := d.SerialWrite(ctx, vmName, "\r"); err != nil {
		t.Fatalf("SerialWrite RPC failed: %v", err)
	}

	// Graceful stop does NOT auto-force-kill when netboot initrd ignores ACPI KEY_POWER;
	// verify driver.ErrGracefulShutdownTimeout and then perform explicit forced termination.
	if err := d.Stop(ctx, vmName, false, nil, nil); err != nil {
		if !errors.Is(err, driver.ErrGracefulShutdownTimeout) {
			t.Fatalf("graceful Stop failed unexpectedly: %v", err)
		}
		if err := d.Stop(ctx, vmName, true, nil, nil); err != nil {
			t.Fatalf("forced Stop failed: %v", err)
		}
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

// TestRealUbuntuCloudInitSSHEndToEnd validates P0-2 end-to-end on real Windows WHP:
// pure-Go qcow2->NTFS-sparse-raw conversion of official Ubuntu 24.04 cloudimg,
// CIDATA Cloud-Init SSH key injection, live NAT + 127.0.0.1 port-forward SSH login,
// remote command execution, and clean ACPI S5 poweroff with zero leaked processes.
func TestRealUbuntuCloudInitSSHEndToEnd(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("REIMS_REAL_FYRUN_E2E") != "1" {
		t.Skip("set REIMS_REAL_FYRUN_E2E=1 on Windows to run real WHP Ubuntu Cloud-Init E2E")
	}
	vmmExe := strings.TrimSpace(os.Getenv("REIMS_FYRUN_EXE"))
	ubDir := strings.TrimSpace(os.Getenv("REIMS_UBUNTU_DIR"))
	if vmmExe == "" || ubDir == "" {
		t.Skip("set REIMS_FYRUN_EXE and REIMS_UBUNTU_DIR to run real WHP Ubuntu Cloud-Init E2E")
	}
	kernel := filepath.Join(ubDir, "ubuntu-24.04-server-cloudimg-amd64-vmlinuz-generic")
	initrd := filepath.Join(ubDir, "ubuntu-24.04-server-cloudimg-amd64-initrd-generic")
	cloudImg := filepath.Join(ubDir, "ubuntu-24.04-server-cloudimg-amd64.img")
	for _, p := range []string{vmmExe, kernel, initrd, cloudImg} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("Ubuntu P0-2 E2E asset unavailable (%s): %v", p, err)
		}
	}

	// Generate an ephemeral ed25519 SSH keypair for Cloud-Init injection.
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		t.Fatalf("ssh public key: %v", err)
	}
	sshSigner, err := ssh.NewSignerFromKey(privKey)
	if err != nil {
		t.Fatalf("ssh signer: %v", err)
	}
	authorizedKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	dataRoot := t.TempDir()
	d := Options{
		DataRoot:             func() string { return dataRoot },
		VMMPath:              vmmExe,
		ReadyTimeout:         20 * time.Second,
		ACPIShutdownTimeout:  20 * time.Second,
		ForceShutdownTimeout: 5 * time.Second,
	}.NewDriver()
	defer d.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	const vmName = "ubuntu-p02-e2e"
	t0 := time.Now()
	// Exercise automatic Cloud-Init seed generation (no manual user-data/meta-data files).
	if err := d.Create(ctx, driver.CreateRequest{
		Name: vmName,
		Options: map[string]any{
			"kernel":             kernel,
			"initrd":             initrd,
			"disk_path":          cloudImg,
			"cmdline":            "root=LABEL=cloudimg-rootfs rw console=ttyS0,115200n8 ds=nocloud",
			"cpus":               2,
			"memory_mib":         2048,
			"distro":             "ubuntu",
			"version":            "24.04",
			"net_enabled":        true,
			"ssh_port":           22,
			"ssh_authorized_key": authorizedKey,
		},
	}, nil, nil); err != nil {
		t.Fatalf("Create (including pure-Go qcow2->raw + auto cloud-init) failed: %v", err)
	}
	t.Logf("Create + pure-Go QCOW2->RAW + auto cloud-init finished in %s", time.Since(t0).Round(time.Millisecond))

	if _, err := d.Start(ctx, driver.StartRequest{
		Ref: driver.VMRef{DriverID: d.ID(), Name: vmName},
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	// Guarantee VM process is always stopped even if an assertion fails mid-test.
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		_ = d.Stop(stopCtx, vmName, true, nil, nil)
	}()

	vm, err := d.Show(ctx, vmName)
	if err != nil {
		t.Fatalf("Show failed: %v", err)
	}
	if vm.State != "running" || vm.SSHPort <= 0 {
		t.Fatalf("unexpected VM state=%q ssh_port=%d", vm.State, vm.SSHPort)
	}

	sshAddr := fmt.Sprintf("127.0.0.1:%d", vm.SSHPort)
	sshCfg := &ssh.ClientConfig{
		User:            "ubuntu",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(sshSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}

	bootStart := time.Now()
	var sshClient *ssh.Client
	var lastDialErr error
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		c, derr := ssh.Dial("tcp", sshAddr, sshCfg)
		if derr == nil {
			sshClient = c
			break
		}
		lastDialErr = derr
		// Abort early if the VM unexpectedly exited.
		if cur, serr := d.Show(ctx, vmName); serr == nil && cur.State != "running" {
			serialLog, _ := d.ReadLogs(ctx, vmName, true)
			vmmLog, _ := d.ReadLogs(ctx, vmName, false)
			t.Fatalf("VM exited early (state=%q)\n--- fyrun.log ---\n%s\n--- serial.log (tail) ---\n%s",
				cur.State, vmmLog, tailString(serialLog, 4000))
		}
		time.Sleep(1 * time.Second)
	}
	if sshClient == nil {
		serialLog, _ := d.ReadLogs(ctx, vmName, true)
		vmmLog, _ := d.ReadLogs(ctx, vmName, false)
		t.Fatalf("timed out waiting for SSH at %s (last err: %v)\n--- fyrun.log ---\n%s\n--- serial.log (tail) ---\n%s",
			sshAddr, lastDialErr, vmmLog, tailString(serialLog, 6000))
	}
	defer sshClient.Close()
	t.Logf("SSH connected to %s in %s", sshAddr, time.Since(bootStart).Round(time.Millisecond))

	sess, err := sshClient.NewSession()
	if err != nil {
		t.Fatalf("SSH NewSession failed: %v", err)
	}
	outBytes, err := sess.CombinedOutput(`uname -srm && . /etc/os-release && echo "OS=$PRETTY_NAME" && echo "HOST=$(hostname)" && echo REIMS-UBUNTU-SSH-OK`)
	_ = sess.Close()
	_ = sshClient.Close()
	if err != nil {
		t.Fatalf("SSH command failed: %v\noutput: %s", err, string(outBytes))
	}
	out := string(outBytes)
	if !strings.Contains(out, "REIMS-UBUNTU-SSH-OK") || !strings.Contains(out, "Ubuntu 24.04") {
		t.Fatalf("unexpected SSH command output:\n%s", out)
	}
	t.Logf("SSH command output:\n%s", strings.TrimSpace(out))

	// Graceful ACPI poweroff.
	stopStart := time.Now()
	if err := d.Stop(ctx, vmName, false, nil, nil); err != nil {
		t.Fatalf("graceful Stop failed: %v", err)
	}
	t.Logf("Graceful ACPI stop completed in %s", time.Since(stopStart).Round(time.Millisecond))

	vmAfter, err := d.Show(ctx, vmName)
	if err != nil || vmAfter.State != "stopped" {
		t.Fatalf("expected stopped state after Stop, got state=%q err=%v", vmAfter.State, err)
	}

	// Verify offline sparse snapshot + clone on real Ubuntu RAW disk.
	snapT0 := time.Now()
	if err := d.RunSnapshot(ctx, vmName, "create", "post-boot", nil, nil); err != nil {
		t.Fatalf("RunSnapshot(create) failed: %v", err)
	}
	t.Logf("Offline sparse snapshot created in %s", time.Since(snapT0).Round(time.Millisecond))
	cloneT0 := time.Now()
	cloned, err := d.CloneCoWWithInfo(ctx, vmName, "ubuntu-p02-clone", nil, nil)
	if err != nil {
		t.Fatalf("CloneCoWWithInfo failed: %v", err)
	}
	t.Logf("Offline sparse clone created (%s) in %s", cloned.Directory, time.Since(cloneT0).Round(time.Millisecond))
	if err := d.Delete(ctx, cloned.Name, false, nil, nil); err != nil {
		t.Fatalf("Delete clone failed: %v", err)
	}
	if err := d.RunSnapshot(ctx, vmName, "delete", "post-boot", nil, nil); err != nil {
		t.Fatalf("RunSnapshot(delete) failed: %v", err)
	}

	if err := d.Delete(ctx, vmName, false, nil, nil); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
}

func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}
