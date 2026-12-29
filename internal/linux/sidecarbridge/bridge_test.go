package sidecarbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestSidecarPluginManifestsValidateCleanly(t *testing.T) {
	t.Setenv("REIMS_GO_PLATFORM", "windows/amd64")
	manifests := []struct {
		rel      string
		wantID   string
		wantCap  string
		wantRoot string
	}{
		{
			rel:      filepath.Join("..", "cmd", "reims-driver-wsl", "plugin.json"),
			wantID:   "reims.driver.wsl",
			wantCap:  driver.CapCreatePlan,
			wantRoot: "vms/wsl",
		},
		{
			rel:      filepath.Join("..", "cmd", "reims-driver-linux-vmm", "plugin.json"),
			wantID:   "reims.driver.linux-vmm",
			wantCap:  driver.CapCreatePlan,
			wantRoot: "vms/linux-vmm",
		},
		{
			rel:      filepath.Join("..", "..", "android", "cmd", "reims-driver-android", "plugin.json"),
			wantID:   "reims.driver.android",
			wantCap:  driver.CapADB,
			wantRoot: "vms/android",
		},
	}

	for _, tc := range manifests {
		t.Run(tc.wantID, func(t *testing.T) {
			raw, err := os.ReadFile(tc.rel)
			if err != nil {
				t.Fatalf("read %s: %v", tc.rel, err)
			}
			var m plugin.Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.rel, err)
			}
			if m.ID != tc.wantID {
				t.Fatalf("manifest id = %q, want %q", m.ID, tc.wantID)
			}
			if err := plugin.ValidateManifest(m, "1.0.0", false); err != nil {
				t.Fatalf("ValidateManifest(%s) failed: %v", tc.wantID, err)
			}
			if findings := plugin.ContractFindings(m, raw); len(findings) > 0 {
				t.Fatalf("ContractFindings(%s) unexpected findings: %+v", tc.wantID, findings)
			}
			if len(m.Contributes.GuestDrivers) != 1 {
				t.Fatalf("expected 1 guestDriver in %s, got %d", tc.wantID, len(m.Contributes.GuestDrivers))
			}
			gd := m.Contributes.GuestDrivers[0]
			if !driver.HasCapability(gd.Capabilities, tc.wantCap) {
				t.Fatalf("%s missing capability %q", tc.wantID, tc.wantCap)
			}
			if len(gd.VMRoots) != 1 || gd.VMRoots[0] != tc.wantRoot {
				t.Fatalf("%s vmRoots = %v, want [%s]", tc.wantID, gd.VMRoots, tc.wantRoot)
			}
		})
	}

	// H10: Windows-only manifests must be explicitly rejected on non-Windows platforms.
	t.Run("rejects_on_darwin", func(t *testing.T) {
		t.Setenv("REIMS_GO_PLATFORM", "darwin/arm64")
		for _, tc := range manifests {
			raw, err := os.ReadFile(tc.rel)
			if err != nil {
				t.Fatalf("read %s: %v", tc.rel, err)
			}
			var m plugin.Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.rel, err)
			}
			if err := plugin.ValidateManifest(m, "1.0.0", false); err == nil {
				t.Fatalf("ValidateManifest(%s) unexpectedly succeeded on darwin/arm64", tc.wantID)
			}
		}
	})

	// M1: Shared reims-vmm runtimeKind must register through real plugin.Registry and
	// survive disposal of one provider while the other remains active.
	t.Run("shared_runtime_kind_registry_ownership", func(t *testing.T) {
		ctx := context.Background()
		reg := plugin.NewRegistry(nil)
		var loaded []plugin.Manifest
		for _, rel := range []string{
			filepath.Join("..", "cmd", "reims-driver-linux-vmm", "plugin.json"),
			filepath.Join("..", "..", "android", "cmd", "reims-driver-android", "plugin.json"),
		} {
			raw, err := os.ReadFile(rel)
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			var m plugin.Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal %s: %v", rel, err)
			}
			if err := reg.Register(plugin.PluginDef{
				Manifest:            m,
				Trust:               plugin.TrustOfficial,
				Desired:             true,
				ApprovedPermissions: m.Permissions,
				Activate:            func(context.Context, *plugin.Scope) error { return nil },
			}); err != nil {
				t.Fatalf("Register(%s): %v", m.ID, err)
			}
			loaded = append(loaded, m)
		}
		reg.Reconcile(ctx)
		rks := reg.RuntimeKinds()
		if len(rks) != 1 || rks[0].Kind != "reims-vmm" || rks[0].ControlExecutable != "reims-vmm" {
			t.Fatalf("RuntimeKinds = %+v, want single valid reims-vmm entry", rks)
		}
		// Disabling the first provider must keep reims-vmm registered for the second.
		if err := reg.SetDesired(ctx, loaded[0].ID, false); err != nil {
			t.Fatalf("SetDesired(%s, false): %v", loaded[0].ID, err)
		}
		rks = reg.RuntimeKinds()
		if len(rks) != 1 || rks[0].Kind != "reims-vmm" || rks[0].PluginID != loaded[1].ID {
			t.Fatalf("RuntimeKinds after disabling %s = %+v, want ownership handed to %s", loaded[0].ID, rks, loaded[1].ID)
		}
		if err := reg.SetDesired(ctx, loaded[1].ID, false); err != nil {
			t.Fatalf("SetDesired(%s, false): %v", loaded[1].ID, err)
		}
		if got := reg.RuntimeKinds(); len(got) != 0 {
			t.Fatalf("RuntimeKinds after all disabled = %+v, want empty", got)
		}
	})
}

func TestResolveDataRootAndBoundedLogBuffer(t *testing.T) {
	// H2: AppDataRoot takes precedence over plugin-private DataDir; legacy DataDir derives app root.
	appRoot := filepath.Join(t.TempDir(), "reims-data")
	pluginData := filepath.Join(appRoot, "plugins", "data", "reims.driver.linux-vmm")
	if got := ResolveDataRoot("", pluginsdk.InitInfo{AppDataRoot: appRoot, DataDir: pluginData}); got != appRoot {
		t.Fatalf("ResolveDataRoot(AppDataRoot) = %q, want %q", got, appRoot)
	}
	if got := ResolveDataRoot("", pluginsdk.InitInfo{DataDir: pluginData}); got != appRoot {
		t.Fatalf("ResolveDataRoot(legacy DataDir) = %q, want %q", got, appRoot)
	}

	// H8: boundedLogBuffer caps memory and ignores writes after FreezeAndLines without racing.
	var lb boundedLogBuffer
	_, _ = lb.Write([]byte("line1\nline2\n"))
	lines := lb.FreezeAndLines()
	if len(lines) != 2 || lines[0] != "line1" || lines[1] != "line2" {
		t.Fatalf("FreezeAndLines = %v, want [line1 line2]", lines)
	}
	_, _ = lb.Write(make([]byte, maxCapturedLogBytes*2))
	if again := lb.FreezeAndLines(); len(again) != 2 {
		t.Fatalf("writes after freeze mutated buffer: %v", again)
	}
}

func TestSidecarBridgeRoundTripWithVMMDriver(t *testing.T) {
	dataRoot := t.TempDir()
	kernel := filepath.Join(dataRoot, "vmlinuz")
	if err := os.WriteFile(kernel, []byte("fake-kernel"), 0o644); err != nil {
		t.Fatal(err)
	}

	drv := vmmdriver.Options{
		DataRoot: func() string { return dataRoot },
	}.NewDriver()
	defer drv.Close()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	srv := pluginsdk.NewWithIO(c2sR, s2cW)
	Register(srv, drv)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ctx) }()

	reader := bufio.NewReader(s2cR)
	call := func(id int, method string, params any) json.RawMessage {
		t.Helper()
		req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			req["params"] = params
		}
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(c2sW, "Content-Length: %d\r\n\r\n", len(b)); err != nil {
			t.Fatal(err)
		}
		if _, err := c2sW.Write(b); err != nil {
			t.Fatal(err)
		}
		frame, err := readTestFrame(reader)
		if err != nil {
			t.Fatalf("%s read frame: %v", method, err)
		}
		var resp struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(frame, &resp); err != nil {
			t.Fatalf("%s unmarshal response: %v", method, err)
		}
		if resp.Error != nil {
			t.Fatalf("%s returned RPC error %d: %s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp.Result
	}

	call(1, "plugin/initialize", map[string]any{
		"pluginId":  vmmdriver.DriverID,
		"pluginApi": "1.3.0",
		"dataDir":   dataRoot,
		"features":  []string{"driver.createPlan", "driver.logs"},
	})

	// 1. Exercise driver/createPlan over JSON-RPC 2.0.
	planRaw := call(2, "driver/createPlan", driver.CreatePlanInput{
		DriverID:   vmmdriver.DriverID,
		SourceMode: "linux-direct",
		Distro:     "debian",
		Host:       host.Report{WHPX: host.WHPXReady, LogicalCPUs: 8, TotalRAMGB: 32},
	})
	var spec driver.CreatePlanSpec
	if err := json.Unmarshal(planRaw, &spec); err != nil {
		t.Fatalf("decode createPlan: %v", err)
	}
	if !spec.HostReady || spec.RecommendedName != "linux-debian" || spec.CPUs != 4 {
		t.Fatalf("unexpected createPlan spec: %+v", spec)
	}

	// 2. Create -> List -> Show -> ReadLogs -> Delete round-trip.
	call(3, "driver/create", driver.CreateRequest{
		Name: "rpc-linux",
		Options: map[string]any{
			"kernel":     kernel,
			"cpus":       2,
			"memory_mib": 1024,
		},
	})

	var listResp struct {
		VMs []driver.VMInfo `json:"vms"`
	}
	if err := json.Unmarshal(call(4, "driver/list", nil), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.VMs) != 1 || listResp.VMs[0].Name != "rpc-linux" {
		t.Fatalf("unexpected list response: %+v", listResp.VMs)
	}

	var logsResp struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call(5, "driver/logs", map[string]any{"name": "rpc-linux", "serial": true}), &logsResp); err != nil {
		t.Fatal(err)
	}

	// 3. Exercise driver/snapshot.* and driver/clone over JSON-RPC 2.0.
	call(6, "driver/snapshot.create", map[string]any{"name": "rpc-linux", "snapshot": "snap-1"})
	var snapsResp struct {
		Snapshots []driver.DiskSnapshot `json:"snapshots"`
	}
	if err := json.Unmarshal(call(7, "driver/snapshot.list", map[string]any{"name": "rpc-linux"}), &snapsResp); err != nil {
		t.Fatal(err)
	}
	if len(snapsResp.Snapshots) != 1 || snapsResp.Snapshots[0].Name != "snap-1" {
		t.Fatalf("unexpected snapshots response: %+v", snapsResp.Snapshots)
	}
	call(8, "driver/snapshot.restore", map[string]any{"name": "rpc-linux", "snapshot": "snap-1"})
	var cloneResp struct {
		Directory string         `json:"directory"`
		VM        *driver.VMInfo `json:"vm"`
	}
	if err := json.Unmarshal(call(9, "driver/clone", map[string]any{"name": "rpc-linux", "clone_name": "rpc-linux-clone"}), &cloneResp); err != nil {
		t.Fatal(err)
	}
	if cloneResp.Directory == "" || cloneResp.VM == nil || cloneResp.VM.Name != "rpc-linux-clone" {
		t.Fatalf("unexpected clone response: %+v", cloneResp)
	}
	call(10, "driver/snapshot.delete", map[string]any{"name": "rpc-linux", "snapshot": "snap-1"})
	call(11, "driver/delete", map[string]any{"name": "rpc-linux-clone", "keep_files": false})

	call(12, "driver/delete", map[string]any{"name": "rpc-linux", "keep_files": false})
	if err := json.Unmarshal(call(13, "driver/list", nil), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.VMs) != 0 {
		t.Fatalf("expected 0 VMs after delete, got %d", len(listResp.VMs))
	}

	_ = c2sW.Close()
	if err := <-srvDone; err != nil {
		t.Fatalf("server exited with error: %v", err)
	}
}

func readTestFrame(r *bufio.Reader) ([]byte, error) {
	n := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err = strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return nil, err
			}
		}
	}
	buf := make([]byte, n)
	_, err := io.ReadFull(r, buf)
	return buf, err
}

type failingListDriver struct{ driver.Driver }

func (*failingListDriver) ID() string                        { return "test.driver.fail" }
func (*failingListDriver) DisplayName() plugin.LocalizedText { return plugin.LocalizedText{} }
func (*failingListDriver) RuntimeKind() string               { return "" }
func (*failingListDriver) RuntimeAPIRange() string           { return "" }
func (*failingListDriver) Capabilities() []string            { return nil }
func (*failingListDriver) List(context.Context) ([]driver.VMInfo, error) {
	return nil, errors.New("backend unreachable")
}

func TestHasActiveSessionsPropagatesListError(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srv := pluginsdk.NewWithIO(c2sR, s2cW)
	Register(srv, &failingListDriver{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	req := `{"jsonrpc":"2.0","id":1,"method":"driver/hasActiveSessions"}`
	_, _ = fmt.Fprintf(c2sW, "Content-Length: %d\r\n\r\n%s", len(req), req)
	frame, err := readTestFrame(bufio.NewReader(s2cR))
	if err != nil {
		t.Fatalf("readTestFrame: %v", err)
	}
	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "backend unreachable") {
		t.Fatalf("expected RPC error propagating List failure (never active:false), got: %s", string(frame))
	}
	_ = c2sW.Close()
	<-done
}
