package vmstart

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

const BridgeWorkerArg = "--packet-bridge-worker"

// BridgeRequest pins the VM and uplink, never an interface index that Windows can reassign.
type BridgeRequest struct {
	VMDir, QEMUPath, SocketPath, AdapterGUID, GuestMAC string
	FyRunPath                                          string
	PID                                                uint32
}

// PrepareFyRun opens the listener before launch. Pass "switch:"+endpoint
// to --net-mode, publish fyrun.state.json immediately after Start, then
// WaitConnected. The caller owns the bridge until the supervised VM exits.
func (req BridgeRequest) PrepareFyRun(ctx context.Context) (*packetbridge.Bridge, string, error) {
	if req.VMDir == "" || req.FyRunPath == "" || req.QEMUPath != "" || req.SocketPath != "" {
		return nil, "", networkmsg.Error("packet_peer", nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	req.SocketPath = "reims-switch-" + rand.Text()
	if runtime.GOOS != "windows" {
		req.SocketPath = filepath.Join(req.VMDir, req.SocketPath+".sock")
	}
	release, err := packetbridge.AcquireBridgeStart()
	if err != nil {
		return nil, "", err
	}
	defer release()
	bridge, err := req.open(ctx)
	if err != nil {
		return nil, "", err
	}
	return bridge, req.SocketPath, nil
}

func (req BridgeRequest) open(ctx context.Context) (*packetbridge.Bridge, error) {
	adapter, err := CheckBridge(ctx, true, req.AdapterGUID)
	if err != nil {
		return nil, err
	}
	return packetbridge.Open(packetbridge.Config{
		AdapterGUID: adapter.GUID, AdapterIndex: adapter.Index, GuestMAC: req.GuestMAC,
		SocketPath: req.SocketPath, VMDir: req.VMDir, QEMUPath: req.QEMUPath, FyRunPath: req.FyRunPath,
	})
}

// CheckBridge resolves the selected physical interface again after hotplug or reboot.
func CheckBridge(ctx context.Context, enabled bool, guid string) (packetbridge.Adapter, error) {
	if !enabled {
		return packetbridge.Adapter{}, networkmsg.Error("plugin_disabled", nil)
	}
	adapters, err := packetbridge.ListAdapters(ctx)
	if err != nil {
		return packetbridge.Adapter{}, err
	}
	for _, adapter := range adapters {
		if strings.EqualFold(adapter.GUID, guid) && adapter.Status == "Up" {
			return adapter, packetbridge.Available()
		}
	}
	return packetbridge.Adapter{}, networkmsg.Error("physical_uplink_select", nil)
}

// StartBridge waits for an authenticated QEMU connection before reporting start success.
// The worker outlives the CLI; only its handshake belongs to the start context.
func StartBridge(ctx context.Context, req BridgeRequest, qemuAttrs *syscall.SysProcAttr) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	cmd := bridgeCommand(exe, qemuAttrs)
	cmd.Stdin = bytes.NewReader(payload)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	result := make(chan error, 1)
	go func() {
		var message string
		err := json.NewDecoder(pipe).Decode(&message)
		if err == nil && message != "" {
			err = errors.New(message)
		}
		result <- err
		_ = cmd.Wait()
	}()
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case err := <-result:
		return err
	case <-wait.Done():
		_ = cmd.Process.Kill()
		return fmt.Errorf("Npcap bridge: %w", wait.Err())
	}
}

// RunBridgeWorker keeps the existing AF_UNIX executable and pidfile checks on every reconnect.
func RunBridgeWorker(input io.Reader, output io.Writer) error {
	var req BridgeRequest
	if err := json.NewDecoder(io.LimitReader(input, 64<<10)).Decode(&req); err != nil {
		return err
	}
	if req.FyRunPath != "" || req.PID == 0 || !filepath.IsAbs(req.SocketPath) || filepath.Ext(req.SocketPath) != ".net" {
		return networkmsg.Error("packet_peer", nil)
	}
	if _, err := os.Lstat(req.SocketPath); !errors.Is(err, os.ErrNotExist) {
		return networkmsg.Error("packet_loopback", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	release, err := packetbridge.AcquireBridgeStart()
	if err != nil {
		return err
	}
	defer release()
	bridge, err := req.open(ctx)
	if err != nil {
		return err
	}
	defer bridge.Close()
	if err := bridge.WaitConnected(ctx); err != nil {
		return err
	}
	pidFile, err := os.ReadFile(filepath.Join(req.VMDir, "qemu.pid"))
	if err != nil || strings.TrimSpace(string(pidFile)) != strconv.FormatUint(uint64(req.PID), 10) {
		return networkmsg.Error("packet_peer", err)
	}
	if err := json.NewEncoder(output).Encode(""); err != nil {
		return err
	}
	return host.WaitProcessExit(context.Background(), req.PID, req.QEMUPath)
}
