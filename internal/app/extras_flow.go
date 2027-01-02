package app

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

const vmNoteFileName = ".reims-go-note"

// VMStorageItem is one VM's disk footprint under DataRoot.
type VMStorageItem struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// StorageBreakdown summarizes DataRoot space usage: VM files, installers, ARM images, and other data.
type StorageBreakdown struct {
	VMsBytes        int64           `json:"vms_bytes"`
	InstallersBytes int64           `json:"installers_bytes"`
	ImagesBytes     int64           `json:"images_bytes"`
	RuntimesBytes   int64           `json:"runtimes_bytes"`
	TotalBytes      int64           `json:"total_bytes"`
	VMs             []VMStorageItem `json:"vms"`
}

// vmDirectoryForDriver uses the polled directory when available and keeps
// same-name VMs under different drivers separate.
func (a *App) vmDirectoryForDriver(driverID, name string) string {
	if vm, ok := a.polledVMForDriver(driverID, name); ok && vm.Dir != "" {
		return vm.Dir
	}
	if info, err := a.resolveVMInfo(driverID, name); err == nil {
		return info.Directory
	}
	return ""
}

// getVMNote returns the optional single-line note saved for a VM.
func (a *App) getVMNote(driverID, name string) string {
	return readVMNote(a.vmDirectoryForDriver(driverID, name))
}

func readVMNote(dir string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, vmNoteFileName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// SetVMNote stores a short single-line note next to the VM directory.
func (a *App) SetVMNote(driverID, name, note string) error {
	release, err := a.beginVMStart()
	if err != nil {
		return err
	}
	defer release()
	note = sanitizeVMNote(note)
	dir := a.vmDirectoryForDriver(driverID, name)
	if dir == "" {
		return fmt.Errorf("VM directory not found")
	}
	p := filepath.Join(dir, vmNoteFileName)
	if note == "" {
		_ = os.Remove(p)
		return nil
	}
	return os.WriteFile(p, []byte(note+"\n"), 0o644)
}

func sanitizeVMNote(note string) string {
	note = strings.ReplaceAll(note, "\r", " ")
	note = strings.ReplaceAll(note, "\n", " ")
	note = strings.TrimSpace(note)
	runes := []rune(note)
	if len(runes) > 120 {
		return string(runes[:120])
	}
	return note
}

// GetStorageBreakdown computes disk usage across DataRoot subdirectories.
func (a *App) GetStorageBreakdown() StorageBreakdown {
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	vmsDir := filepath.Join(cfgCopy.XDGDataDir(), "reims-ctl", "vms")
	if guest.UsesAppleVirtualization() {
		return computeStorageBreakdown(cfgCopy.DataRoot, guest.AppleVMRoot(cfgCopy.DataRoot), installer.RestoreDir(&cfgCopy), "")
	}
	return computeStorageBreakdown(cfgCopy.DataRoot, vmsDir, installer.Dir(&cfgCopy), cfgCopy.ImagesDir())
}

func computeStorageBreakdown(dataRoot, vmsDir, installersDir, imagesDir string) StorageBreakdown {
	var out StorageBreakdown
	if entries, err := os.ReadDir(vmsDir); err == nil {
		for _, e := range entries {
			// .locks holds the per-VM operation locks, not a VM.
			if !e.IsDir() || e.Name() == ".locks" {
				continue
			}
			sz := dirSizeBytes(filepath.Join(vmsDir, e.Name()))
			out.VMs = append(out.VMs, VMStorageItem{Name: e.Name(), Bytes: sz})
			out.VMsBytes += sz
		}
	}
	sort.Slice(out.VMs, func(i, j int) bool {
		return out.VMs[i].Bytes > out.VMs[j].Bytes
	})
	out.InstallersBytes = dirSizeBytes(installersDir)
	if imagesDir != "" {
		out.ImagesBytes = dirSizeBytes(filepath.Join(imagesDir, "arm64"))
		out.VMsBytes += dirSizeBytes(imagesDir) - out.ImagesBytes
	}
	// Remaining DataRoot usage (runtimes, config, cache, releases, etc.) is attributed to Reims-Go.
	out.RuntimesBytes = dirSizeBytes(dataRoot) - out.VMsBytes - out.InstallersBytes - out.ImagesBytes
	if out.RuntimesBytes < 0 {
		out.RuntimesBytes = 0
	}
	out.TotalBytes = out.VMsBytes + out.InstallersBytes + out.ImagesBytes + out.RuntimesBytes
	return out
}

func dirSizeBytes(root string) int64 {
	if root == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
