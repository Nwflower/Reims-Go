package registry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LegacyState describes evidence on disk. An active PID is a live process,
// not proof of its identity. Even incomplete suspend markers block mutation.
type LegacyState struct {
	PID              int
	PIDFile          bool
	ActivePID        bool
	GoSuspended      bool
	CTLSuspended     bool
	CTLSuspendedPart bool
	ResumePending    bool
	MidInstallSATA   bool
	ExternalDisk     bool
	ExternalDisks    []string
}

// Suspended includes partial saves and an interrupted Go resume.
func (s LegacyState) Suspended() bool {
	return s.GoSuspended || s.CTLSuspended || s.CTLSuspendedPart || s.ResumePending
}

// InspectLegacyState never creates a lock, removes stale state, changes a
// controller or persists migrations. Treat errors as indeterminate state.
func InspectLegacyState(vmDir string) (LegacyState, error) {
	if strings.TrimSpace(vmDir) == "" {
		return LegacyState{}, errors.New("VM directory is required")
	}
	state, err := inspectMarkers(vmDir)
	if err != nil {
		return state, err
	}
	cfg, err := ReadVMConfig(vmDir)
	if err != nil {
		return state, err
	}
	state.MidInstallSATA = cfg.midInstallSATA()
	disk, _ := cfg["disk"].(string)
	if strings.TrimSpace(disk) == "" {
		return state, errors.New("VM system disk is missing")
	}
	if externalDisk(vmDir, disk) {
		state.ExternalDisks = append(state.ExternalDisks, disk)
	}
	disks, ok := cfg["host_disk"].([]any)
	if !ok && cfg["host_disk"] != nil {
		return state, errors.New("invalid host_disk list")
	}
	for _, item := range disks {
		row, _ := item.(map[string]any)
		path, _ := row["path"].(string)
		if strings.TrimSpace(path) == "" {
			return state, errors.New("missing host_disk path")
		}
		state.ExternalDisks = append(state.ExternalDisks, path)
	}
	state.ExternalDisk = len(state.ExternalDisks) > 0
	return state, nil
}

func inspectMarkers(dir string) (LegacyState, error) {
	var s LegacyState
	for _, marker := range []struct {
		name    string
		present *bool
	}{
		{"suspend.vmstate", &s.GoSuspended}, {"suspend.json", &s.GoSuspended},
		{"suspended", &s.CTLSuspended}, {"suspended.part", &s.CTLSuspendedPart},
		{".reims-go-resume.json", &s.ResumePending},
	} {
		if _, err := os.Lstat(filepath.Join(dir, marker.name)); err == nil {
			*marker.present = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return s, err
		}
	}
	pidPath := filepath.Join(dir, "qemu.pid")
	info, err := os.Lstat(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.PIDFile = true
	if !info.Mode().IsRegular() || info.Size() > 64 {
		return s, fmt.Errorf("invalid %s", pidPath)
	}
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return s, err
	}
	pid, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 32)
	if err != nil || pid <= 0 {
		return s, fmt.Errorf("invalid %s", pidPath)
	}
	s.PID = int(pid)
	s.ActivePID, err = processAlive(s.PID)
	return s, err
}

// A disk is internal only if both its spelling and resolved location stay
// under the VM. Check existing ancestors too, including for a missing disk.
func externalDisk(dir, disk string) bool {
	if strings.HasPrefix(disk, `\\`) || strings.HasPrefix(disk, "//") || strings.Contains(disk, "://") || strings.HasPrefix(disk, "file:") {
		return true
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	local := filepath.FromSlash(strings.ReplaceAll(disk, `\`, "/"))
	if filepath.IsAbs(local) {
		local, err = filepath.Rel(absDir, local)
		if err != nil {
			return true
		}
	} else if len(local) >= 2 && local[1] == ':' {
		return true
	}
	if !filepath.IsLocal(local) || local == "." {
		return true
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return true
	}
	target := filepath.Join(absDir, local)
	for target != absDir {
		_, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			parent := filepath.Dir(target)
			if parent == target {
				return true
			}
			target = parent
			continue
		}
		if err != nil {
			return true
		}
		real, err := filepath.EvalSymlinks(target)
		if err != nil {
			return true
		}
		rel, err := filepath.Rel(realDir, real)
		return err != nil || !filepath.IsLocal(rel)
	}
	return false
}
