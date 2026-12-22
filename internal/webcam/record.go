// Package webcam provides a pure-Go virtual UVC 1.00 Bulk webcam over QEMU
// usb-redir for passing a host camera into macOS guests without kernel drivers.
package webcam

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// RecordFile stores per-VM webcam settings outside vm.toml.
	RecordFile       = ".reims-go-webcam.json"
	DefaultChardevID = "reims-webcam-ch"
	DefaultDeviceID  = "reims-webcam-dev"
	DefaultUSBBus    = "xhci.0"
	recordVersion    = 1
)

// Record persists per-VM webcam intent in <vmDir>/.reims-go-webcam.json.
type Record struct {
	Version  int    `json:"version"`
	Enabled  bool   `json:"enabled"`
	DeviceID string `json:"device_id,omitempty"`
}

// CameraDevice describes a selectable host video capture device.
type CameraDevice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	IsIR bool   `json:"is_ir,omitempty"`
}

// Status reports the runtime state of a VM's webcam passthrough bridge.
type Status struct {
	Attached   bool   `json:"attached"`
	Streaming  bool   `json:"streaming"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	LastError  string `json:"last_error,omitempty"`
}

// FrameSource supplies MJPEG frames while a UVC Bulk stream is active.
type FrameSource interface {
	Open(ctx context.Context, frameIndex uint8) error
	WaitNextFrame(ctx context.Context, lastSeq uint64, frameIndex uint8) (uint64, []byte)
	Close()
}

// ReadRecord loads the VM's webcam record. Missing files default to Enabled=false.
// Corrupt or unsupported records return an error without overwriting the file.
func (*Manager) ReadRecord(vmDir string) (Record, error) {
	def := Record{Version: recordVersion, Enabled: false}
	if strings.TrimSpace(vmDir) == "" {
		return def, nil
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, RecordFile))
	if errors.Is(err, os.ErrNotExist) {
		return def, nil
	}
	if err != nil {
		return Record{}, err
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Record{}, err
	}
	if rec.Version != recordVersion {
		return Record{}, errors.New("unsupported webcam record version")
	}
	return rec, nil
}

// SaveRecord atomically writes the VM's webcam record.
func (*Manager) SaveRecord(vmDir string, rec Record) error {
	if strings.TrimSpace(vmDir) == "" {
		return errors.New("webcam record directory is empty")
	}
	rec.Version = recordVersion
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(vmDir, RecordFile), raw, 0o600)
}
