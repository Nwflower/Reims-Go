package reims

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// ErrSuspendArtifactsUncertain indicates that cleanup could not inspect all suspend artifacts.
var ErrSuspendArtifactsUncertain = errors.New("could not determine suspend artifact state")

// ErrSuspendStatePresent indicates that cleanup found a recoverable snapshot.
var ErrSuspendStatePresent = errors.New("recoverable suspend snapshot exists")

const (
	// SuspendStateFileName holds the QEMU mapped-ram + device VMState snapshot.
	SuspendStateFileName = "suspend.vmstate"
	// SuspendMetaFileName records the hardware and runtime fingerprint used to
	// create suspend.vmstate so incompatible resumes are caught before launch.
	SuspendMetaFileName = "suspend.json"
	// SuspendSchemaVersion is the current metadata schema version.
	SuspendSchemaVersion = 2
)

// SuspendInfo describes a VM's saved suspend-to-disk state inside its VM folder.
type SuspendInfo struct {
	SchemaVersion    int    `json:"schema_version"`
	VMName           string `json:"vm_name"`
	CPUs             int    `json:"cpus"`
	Memory           string `json:"memory"`
	Graphics         string `json:"graphics"`
	Displays         int    `json:"displays"`
	Resolution       string `json:"resolution"`
	DiskController   string `json:"disk_controller"`
	CPUModel         string `json:"cpu_model,omitempty"`
	Audio            bool   `json:"audio"`
	AudioBackend     string `json:"audio_backend,omitempty"`
	Network          bool   `json:"network"`
	SSHPort          int    `json:"ssh_port"`
	ExtraArgs        string `json:"extra_args,omitempty"`
	RuntimeCommit    string `json:"runtime_commit"`
	VendorQemuCommit string `json:"vendor_qemu_commit,omitempty"`
	SuspendCompatID  string `json:"suspend_compat_id,omitempty"`
	CreatedAt        string `json:"created_at"`
	VMStateSize      int64  `json:"vmstate_size"`
}

// SuspendStatePath returns the path to a VM's suspend snapshot file.
func SuspendStatePath(vmDir string) string {
	return filepath.Join(vmDir, SuspendStateFileName)
}

// SuspendMetaPath returns the path to a VM's suspend metadata JSON file.
func SuspendMetaPath(vmDir string) string {
	return filepath.Join(vmDir, SuspendMetaFileName)
}

// HasSuspendState reports whether vmDir contains a complete suspend snapshot
// (both a non-empty suspend.vmstate and its suspend.json metadata).
func HasSuspendState(vmDir string) bool {
	state, _ := suspendFiles(vmDir)
	return state != ""
}

func suspendFiles(vmDir string) (state, meta string) {
	if strings.TrimSpace(vmDir) == "" {
		return "", ""
	}
	state, meta = SuspendStatePath(vmDir), SuspendMetaPath(vmDir)
	return suspendPair(state, meta, func(path string) bool {
		st, err := os.Stat(path)
		return err == nil && nonEmptySuspendFile(st)
	})
}

func nonEmptySuspendFile(st os.FileInfo) bool {
	return st != nil && st.Mode().IsRegular() && st.Size() > 0
}

func suspendPair(state, meta string, nonEmpty func(string) bool) (string, string) {
	if nonEmpty(meta) && nonEmpty(state) {
		return state, meta
	}
	// A staged record is written only after the full state file was
	// synced. Preserve that pair if either of the publication steps fails.
	if nonEmpty(meta + ".tmp") {
		if nonEmpty(state) {
			return state, meta + ".tmp"
		}
		if nonEmpty(state + ".tmp") {
			return state + ".tmp", meta + ".tmp"
		}
	}
	return "", ""
}

// ReadSuspendInfo reads suspend.json from vmDir and refreshes VMStateSize from
// the actual suspend.vmstate file on disk.
func ReadSuspendInfo(vmDir string) (*SuspendInfo, error) {
	state, meta := suspendFiles(vmDir)
	if state == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(meta)
	if err != nil {
		return nil, err
	}
	var info SuspendInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, fmt.Errorf("parse %s: %w", SuspendMetaFileName, err)
	}
	if st, err := os.Stat(state); err == nil {
		info.VMStateSize = st.Size()
	}
	return &info, nil
}

// BuildSuspendInfo snapshots a VM's hardware and runtime fingerprint for suspend.json.
func BuildSuspendInfo(d VMDetail, active rt.Installed, vmstateSize int64) SuspendInfo {
	return SuspendInfo{
		SchemaVersion:    SuspendSchemaVersion,
		VMName:           d.Name,
		CPUs:             d.CPUs,
		Memory:           strings.TrimSpace(d.Memory),
		Graphics:         strings.TrimSpace(d.Graphics),
		Displays:         d.Displays,
		Resolution:       strings.TrimSpace(d.Resolution),
		DiskController:   strings.TrimSpace(d.DiskController),
		CPUModel:         strings.TrimSpace(d.CPUModel),
		Audio:            d.Audio,
		AudioBackend:     strings.TrimSpace(d.AudioBackend),
		Network:          d.Network,
		SSHPort:          d.SSHPort,
		ExtraArgs:        StripIncomingDeferArgs(d.ExtraArgs),
		RuntimeCommit:    strings.TrimSpace(active.Commit),
		VendorQemuCommit: strings.TrimSpace(active.Manifest.VendorQemuCommit),
		SuspendCompatID:  rt.SuspendCompatibilityID(active.Commit, active.Manifest.SuspendCompatID),
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		VMStateSize:      vmstateSize,
	}
}

// RemoveSuspendState deletes suspend.vmstate, suspend.json, and any partial
// temporary files inside vmDir.
func RemoveSuspendState(vmDir string) error {
	if strings.TrimSpace(vmDir) == "" {
		return nil
	}
	var firstErr error
	for _, name := range []string{
		SuspendMetaFileName,
		SuspendMetaFileName + ".tmp",
		SuspendStateFileName,
		SuspendStateFileName + ".tmp",
	} {
		if err := RemoveSuspendFile(filepath.Join(vmDir, name)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// CleanStaleSuspendArtifacts removes leftover suspend files when no snapshot
// can be recovered. It returns ErrSuspendStatePresent if a snapshot is found.
// The caller must hold the VM operation lock.
func CleanStaleSuspendArtifacts(vmDir string) ([]string, error) {
	return cleanStaleSuspendArtifacts(vmDir, os.Lstat, os.Stat)
}

func cleanStaleSuspendArtifacts(vmDir string, lstat, stat func(string) (os.FileInfo, error)) ([]string, error) {
	paths, files, present, err := scanSuspendArtifacts(vmDir, lstat, stat)
	if err != nil {
		return nil, err
	}
	if present {
		return nil, ErrSuspendStatePresent
	}
	var removed []string
	for _, path := range paths {
		if files[path] == nil {
			continue
		}
		if err := RemoveSuspendFile(path); err != nil {
			return removed, err
		}
		removed = append(removed, path)
	}
	return removed, nil
}

// InspectSuspendState checks all suspend artifacts for a recoverable snapshot.
func InspectSuspendState(vmDir string) (bool, error) {
	_, _, present, err := scanSuspendArtifacts(vmDir, os.Lstat, os.Stat)
	return present, err
}

func scanSuspendArtifacts(vmDir string, lstat, stat func(string) (os.FileInfo, error)) ([]string, map[string]os.FileInfo, bool, error) {
	if strings.TrimSpace(vmDir) == "" {
		return nil, nil, false, nil
	}
	state, meta := SuspendStatePath(vmDir), SuspendMetaPath(vmDir)
	paths := []string{state + ".tmp", meta + ".tmp", state, meta}
	files := make(map[string]os.FileInfo, len(paths))
	for _, path := range paths {
		st, err := lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, nil, false, fmt.Errorf("%w: %w", ErrSuspendArtifactsUncertain, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, err := stat(path)
			switch {
			case err == nil:
				st = target
			case !os.IsNotExist(err):
				return nil, nil, false, fmt.Errorf("%w: %w", ErrSuspendArtifactsUncertain, err)
			}
		}
		if st.IsDir() {
			return nil, nil, false, fmt.Errorf("%w: suspend artifact is a directory: %s", ErrSuspendArtifactsUncertain, path)
		}
		files[path] = st
	}
	pair, _ := suspendPair(state, meta, func(path string) bool {
		return nonEmptySuspendFile(files[path])
	})
	return paths, files, pair != "", nil
}

// ValidateSuspendCompatibility checks that the VM hardware and runtime match
// the fingerprint stored when the VM was suspended. Returns human-readable
// mismatch descriptions; an empty slice means compatible.
func ValidateSuspendCompatibility(meta SuspendInfo, cur VMDetail, active rt.Installed) []string {
	var diffs []string
	if meta.CPUs > 0 && cur.CPUs > 0 && meta.CPUs != cur.CPUs {
		diffs = append(diffs, fmt.Sprintf("CPUs (%d -> %d)", meta.CPUs, cur.CPUs))
	}
	if meta.Memory != "" && cur.Memory != "" && !strings.EqualFold(strings.TrimSpace(meta.Memory), strings.TrimSpace(cur.Memory)) {
		diffs = append(diffs, fmt.Sprintf("Memory (%s -> %s)", meta.Memory, cur.Memory))
	}
	if meta.Graphics != "" && cur.Graphics != "" && !strings.EqualFold(strings.TrimSpace(meta.Graphics), strings.TrimSpace(cur.Graphics)) {
		diffs = append(diffs, fmt.Sprintf("Graphics (%s -> %s)", meta.Graphics, cur.Graphics))
	}
	if meta.Displays > 0 && cur.Displays > 0 && meta.Displays != cur.Displays {
		diffs = append(diffs, fmt.Sprintf("Displays (%d -> %d)", meta.Displays, cur.Displays))
	}
	if meta.DiskController != "" && cur.DiskController != "" && !strings.EqualFold(strings.TrimSpace(meta.DiskController), strings.TrimSpace(cur.DiskController)) {
		diffs = append(diffs, fmt.Sprintf("Disk controller (%s -> %s)", meta.DiskController, cur.DiskController))
	}
	if meta.Audio != cur.Audio {
		diffs = append(diffs, fmt.Sprintf("Audio (%v -> %v)", meta.Audio, cur.Audio))
	}
	if meta.Network != cur.Network {
		diffs = append(diffs, fmt.Sprintf("Network (%v -> %v)", meta.Network, cur.Network))
	}
	savedID := rt.SuspendCompatibilityID(meta.RuntimeCommit, meta.SuspendCompatID)
	activeID := rt.SuspendCompatibilityID(active.Commit, active.Manifest.SuspendCompatID)
	switch {
	case savedID != "" && activeID != "":
		if savedID != activeID {
			diffs = append(diffs, fmt.Sprintf("Suspend compatibility (%s -> %s)", savedID, activeID))
		}
	case meta.VendorQemuCommit != "" && active.Manifest.VendorQemuCommit != "" &&
		!strings.EqualFold(strings.TrimSpace(meta.VendorQemuCommit), strings.TrimSpace(active.Manifest.VendorQemuCommit)):
		diffs = append(diffs, fmt.Sprintf("QEMU commit (%s -> %s)", shortRev(meta.VendorQemuCommit), shortRev(active.Manifest.VendorQemuCommit)))
	case meta.RuntimeCommit != "" && active.Commit != "" &&
		!strings.EqualFold(strings.TrimSpace(meta.RuntimeCommit), strings.TrimSpace(active.Commit)):
		diffs = append(diffs, fmt.Sprintf("Runtime (%s -> %s)", meta.RuntimeCommit, active.Commit))
	}
	return diffs
}

func shortRev(rev string) string {
	rev = strings.TrimSpace(rev)
	if len(rev) > 8 {
		return rev[:8]
	}
	return rev
}

// StripIncomingDeferArgs removes any `-incoming defer` / `-incoming=defer`
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripIncomingDeferArgs(existing string) string {
	tokens := qmp.SplitArgs(existing)
	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-incoming" && i+1 < len(tokens) && tokens[i+1] == "defer" {
			i++
			continue
		}
		if tok == "-incoming=defer" {
			continue
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

// MergeIncomingDeferArgs idempotently appends `-incoming defer` to extra-args.
func MergeIncomingDeferArgs(existing string) string {
	base := StripIncomingDeferArgs(existing)
	if base == "" {
		return "-incoming defer"
	}
	return base + " -incoming defer"
}
