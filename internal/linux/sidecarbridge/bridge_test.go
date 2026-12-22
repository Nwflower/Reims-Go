package sidecarbridge

import (
	"bufio"
	"context"
	"encoding/json"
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

	call(6, "driver/delete", map[string]any{"name": "rpc-linux", "keep_files": false})
	if err := json.Unmarshal(call(7, "driver/list", nil), &listResp); err != nil {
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
