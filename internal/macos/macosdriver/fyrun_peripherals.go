package macosdriver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

// FyRunPeripherals captures optional FyRun hardware attachments from vm.toml.
type FyRunPeripherals struct {
	Trackpad    bool
	Wireless    bool
	WirelessBus string
	USBHostID   string
	USBHostPath string
	USBHostName string
	VirtioFS    *fyrun.VirtioFSExport
}

type fyRunProbedUSB struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Manufacturer string `json:"manufacturer"`
	Service      string `json:"service"`
	Path         string `json:"path"`
	WinUSBReady  bool   `json:"winusb_ready"`
}

func ReadFyRunPeripherals(doc registry.VMConfig, vmDir string) FyRunPeripherals {
	input := doc.Table("input")
	wireless := doc.Table("wireless")
	usb := doc.Table(registry.FyUSB)
	if usb == nil {
		usb = doc.Table("usb")
	}
	p := FyRunPeripherals{
		Trackpad:    input["trackpad"] == true,
		Wireless:    doc["wireless"] == true || wireless["enabled"] == true,
		WirelessBus: strings.TrimSpace(fyString(wireless["bus"])),
		USBHostID:   strings.ToLower(strings.TrimSpace(fyString(usb["host_id"]))),
		USBHostPath: strings.TrimSpace(fyString(usb["host_path"])),
		USBHostName: strings.TrimSpace(fyString(usb["host_name"])),
	}
	if vfs := doc.Table("virtio_fs"); len(vfs) > 0 {
		if vfs["enabled"] != false {
			tag := strings.TrimSpace(fyString(vfs["tag"]))
			dir := strings.TrimSpace(fyString(vfs["path"]))
			if tag == "" {
				tag = "reims-share"
			}
			if dir != "" && isExistingDir(dir) {
				p.VirtioFS = &fyrun.VirtioFSExport{Tag: tag, HostDir: dir, ReadOnly: vfs["readonly"] == true}
			}
		}
		return p
	}
	if vmDir != "" {
		if raw, err := os.ReadFile(filepath.Join(vmDir, ".reims-go-tools.json")); err == nil {
			var cfg struct {
				SharedFolders []struct {
					Name     string `json:"name"`
					HostPath string `json:"host_path"`
					Enabled  bool   `json:"enabled"`
					Writable bool   `json:"writable"`
				} `json:"shared_folders"`
			}
			if json.Unmarshal(raw, &cfg) == nil {
				for _, f := range cfg.SharedFolders {
					if f.Enabled && isExistingDir(f.HostPath) {
						tag := sanitizeVirtioFSTag(f.Name)
						p.VirtioFS = &fyrun.VirtioFSExport{Tag: tag, HostDir: f.HostPath, ReadOnly: !f.Writable}
						break
					}
				}
			}
		}
	}
	return p
}

func isExistingDir(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func sanitizeVirtioFSTag(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 32 {
			break
		}
	}
	if b.Len() == 0 {
		return "reims-share"
	}
	return b.String()
}

func probeFyRunUSB(ctx context.Context, fyrunExe string) ([]fyRunProbedUSB, error) {
	if strings.TrimSpace(fyrunExe) == "" {
		return nil, errors.New("missing FyRun executable")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, fyrunExe, "probe", "usb")
	host.HideConsole(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("fyrun probe usb: %s", msg)
	}
	var items []fyRunProbedUSB
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &items); err != nil {
		return nil, fmt.Errorf("parse fyrun probe usb output: %w", err)
	}
	return items, nil
}

// ListFyRunUSB enumerates Windows host USB devices via `fyrun probe usb` and
// merges the VM's persisted WinUSB passthrough selection from the VM directory.
func ListFyRunUSB(ctx context.Context, fyrunExe, vmDir string) (reims.USBStatus, error) {
	doc, err := registry.ReadFyRunConfig(vmDir)
	if err != nil {
		return reims.USBStatus{}, err
	}
	periph := ReadFyRunPeripherals(doc, vmDir)
	probed, err := probeFyRunUSB(ctx, fyrunExe)
	if err != nil {
		return reims.USBStatus{}, err
	}
	counts := map[string]int{}
	for _, d := range probed {
		counts[strings.ToLower(d.ID)]++
	}
	var out reims.USBStatus
	matchedSelected := false
	for _, d := range probed {
		id := strings.ToLower(d.ID)
		selected := periph.USBHostPath != "" && strings.EqualFold(periph.USBHostPath, d.Path)
		if selected {
			matchedSelected = true
		}
		var notes []string
		if d.WinUSBReady {
			notes = append(notes, "WinUSB")
		} else {
			drv := strings.TrimSpace(d.Service)
			if drv == "" {
				drv = "unknown"
			}
			notes = append(notes, fmt.Sprintf("driver=%s (requires WinUSB)", drv))
		}
		out.Devices = append(out.Devices, reims.USBDevice{
			ID:        id,
			Name:      d.Name,
			Notes:     strings.Join(notes, " · "),
			Selected:  selected,
			Ambiguous: counts[id] > 1,
		})
	}
	if periph.USBHostPath != "" && !matchedSelected {
		name := periph.USBHostName
		if name == "" {
			name = "Saved USB Device"
		}
		out.Devices = append(out.Devices, reims.USBDevice{
			ID:       periph.USBHostID,
			Name:     name,
			Notes:    "disconnected",
			Selected: true,
		})
	}
	if len(out.Devices) == 0 {
		out.Message = "No host USB devices detected."
	}
	return out, nil
}

// SetFyRunUSB updates the private USB selection for a stopped FyRun VM.
func SetFyRunUSB(ctx context.Context, dataRoot, fyrunExe, vmDir, id string, selected bool) (reims.USBStatus, error) {
	st, err := (startprep.MutationGuard{}).Inspect(vmDir)
	if err != nil {
		return reims.USBStatus{}, err
	}
	if st.Running() || st.Suspended() {
		return reims.USBStatus{}, ErrFyRunVMRunning
	}
	id = strings.ToLower(strings.TrimSpace(id))
	var target fyRunProbedUSB
	if selected {
		probed, err := probeFyRunUSB(ctx, fyrunExe)
		if err != nil {
			return reims.USBStatus{}, err
		}
		var matches []fyRunProbedUSB
		for _, d := range probed {
			if strings.EqualFold(d.ID, id) {
				matches = append(matches, d)
			}
		}
		if len(matches) == 0 {
			return reims.USBStatus{}, fmt.Errorf("USB device %s is no longer connected", id)
		}
		if len(matches) > 1 {
			return reims.USBStatus{}, fmt.Errorf("multiple USB devices match %s; disconnect duplicates first", id)
		}
		target = matches[0]
		if !target.WinUSBReady {
			return reims.USBStatus{}, fmt.Errorf("USB device %s (%s) uses Windows driver %q; bind WinUSB before attaching to FyRun", target.Name, id, target.Service)
		}
	}
	store := registry.Store{Dir: registry.Dir(dataRoot)}
	err = store.UpdateFyRunConfig(ctx, vmDir, func(doc registry.VMConfig) error {
		if !selected {
			delete(doc, registry.FyUSB)
			return nil
		}
		usb := fyTable(doc, registry.FyUSB)
		usb["host_id"] = id
		usb["host_path"] = target.Path
		usb["host_name"] = target.Name
		return nil
	})
	if err != nil {
		return reims.USBStatus{}, err
	}
	return ListFyRunUSB(ctx, fyrunExe, vmDir)
}

// StartFyRunWirelessHub starts a managed `fyrun hub wireless-bus` instance for
// the VM and returns its IPC address plus an idempotent teardown callback.
func StartFyRunWirelessHub(ctx context.Context, fyrunExe, vmDir string) (string, func(), error) {
	if strings.TrimSpace(fyrunExe) == "" {
		return "", nil, errors.New("missing FyRun executable")
	}
	endpoint := "reims-rf-" + strings.ToLower(rand.Text()[:12])
	if runtime.GOOS != "windows" {
		endpoint = filepath.Join(vmDir, endpoint+".sock")
	}
	cmd := exec.Command(fyrunExe, "hub", "wireless-bus", "--listen", endpoint)
	host.HideConsole(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return "", nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return "", nil, fmt.Errorf("start wireless hub: %w", err)
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_, _ = io.WriteString(stdin, "quit\n")
			_ = stdin.Close()
			done := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				<-done
			}
		})
	}
	readyCh := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			readyCh <- fmt.Errorf("wireless hub exited early: %w (%s)", readErr, strings.TrimSpace(stderr.String()))
			return
		}
		var ev struct {
			Event string `json:"event"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Event != "ready" {
			readyCh <- fmt.Errorf("unexpected wireless hub greeting: %q", strings.TrimSpace(line))
			return
		}
		readyCh <- nil
		_, _ = io.Copy(io.Discard, reader)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-readyCh:
		if err != nil {
			cleanup()
			return "", nil, err
		}
		return endpoint, cleanup, nil
	case <-ctx.Done():
		cleanup()
		return "", nil, ctx.Err()
	case <-timer.C:
		cleanup()
		return "", nil, errors.New("timed out waiting for FyRun wireless hub")
	}
}
