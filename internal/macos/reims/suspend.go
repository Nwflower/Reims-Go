package reims

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	rt "github.com/Nwflower/reims-go/internal/runtime"
)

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
	nonEmpty := func(path string) bool {
		st, err := os.Stat(path)
		return err == nil && st.Mode().IsRegular() && st.Size() > 0
	}
	if nonEmpty(meta) {
		if nonEmpty(state) {
			return state, meta
		}
		return "", ""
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
		if err := os.Remove(filepath.Join(vmDir, name)); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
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

// HasIncomingDeferArg reports whether extraArgs contains `-incoming defer`.
func HasIncomingDeferArg(extraArgs string) bool {
	tokens := splitShellTokens(extraArgs)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-incoming" && i+1 < len(tokens) && tokens[i+1] == "defer" {
			return true
		}
		if tok == "-incoming=defer" {
			return true
		}
	}
	return false
}

// StripIncomingDeferArgs removes any `-incoming defer` / `-incoming=defer`
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripIncomingDeferArgs(existing string) string {
	tokens := splitShellTokens(existing)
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
