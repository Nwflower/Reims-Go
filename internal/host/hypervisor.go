package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/Nwflower/reims-go/internal/atomicfile"
)

const (
	HypervisorBootAuto = "auto"
	HypervisorBootOff  = "off"

	// bootEpochToleranceSec absorbs small wall-clock NTP adjustments when the
	// fallback wall-clock boot epoch is used without a kernel volatile boot marker.
	bootEpochToleranceSec = 120
	pendingBootFileName   = "hypervisor-boot-pending.json"
)

// HypervisorExecError reports a non-zero exit code from an elevated Windows
// virtualization configuration command (bcdedit / dism).
type HypervisorExecError struct {
	Command  string
	ExitCode uint32
}

func (e *HypervisorExecError) Error() string {
	return fmt.Sprintf("%s exited with code %d (0x%X)", e.Command, e.ExitCode, e.ExitCode)
}

// ClassifyWHPXState maps unprivileged Windows capability probes into a concrete
// WHPX readiness state, distinguishing "hypervisor launch turned off in BCD"
// (where firmware virtualization is still available) from BIOS VT-x/AMD-V off.
func ClassifyWHPXState(dllPresent, hypervisorPresent, firmwareVirtEnabled bool) WHPXState {
	if !dllPresent {
		return WHPXMissing
	}
	if hypervisorPresent {
		return WHPXReady
	}
	if firmwareVirtEnabled {
		return WHPXHypervisorOff
	}
	return WHPXNoHypervisor
}

// EvaluateDeviceGuard interprets unprivileged DeviceGuard registry values into
// HVCI (Memory Integrity) and VBS running flags.
func EvaluateDeviceGuard(vbsEnable, hvciEnabled, secureKernelRunning uint32) (hvci, vbs bool) {
	hvci = hvciEnabled == 1
	vbs = secureKernelRunning == 1 || vbsEnable == 1
	return hvci, vbs
}

type bootSession struct {
	Marker   string
	EpochSec int64
	TickMs   uint64
}

func (s bootSession) valid() bool {
	return s.Marker != "" || s.EpochSec > 0
}

type pendingHypervisorRecord struct {
	BootMarker string `json:"boot_marker,omitempty"`
	BootEpoch  int64  `json:"boot_epoch"`
	TickMs     uint64 `json:"tick_ms,omitempty"`
	Target     string `json:"target"` // "auto" | "off"
}

var (
	pendingBootMu   sync.Mutex
	pendingBootMem  *pendingHypervisorRecord
	pendingBootPath string
)

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func sameBootSession(saved pendingHypervisorRecord, cur bootSession) bool {
	if !cur.valid() {
		return false
	}
	// Monotonic uptime guard: within a single OS boot session (including across
	// S3 sleep or S4 hibernate), GetTickCount64 never goes backwards, whereas a
	// fast reboot resets uptime back near zero.
	if saved.TickMs > 0 && cur.TickMs > 0 && cur.TickMs < saved.TickMs {
		return false
	}
	if saved.BootMarker != "" && cur.Marker != "" {
		return saved.BootMarker == cur.Marker
	}
	if saved.BootEpoch <= 0 || cur.EpochSec <= 0 {
		return false
	}
	return absInt64(saved.BootEpoch-cur.EpochSec) <= bootEpochToleranceSec
}

// ResolvePendingHypervisorTarget computes the new pending boot target after a
// successful SetHypervisorBootElevated(enable) call against liveState.
// Returning "" means the requested boot state matches the currently running
// state (for example, undoing a pending change before restarting Windows).
func ResolvePendingHypervisorTarget(liveState WHPXState, enable bool) string {
	if enable {
		if liveState == WHPXReady {
			return ""
		}
		return HypervisorBootAuto
	}
	if liveState != WHPXReady {
		return ""
	}
	return HypervisorBootOff
}

func pendingBootFilePath(dataRoot string) string {
	if dataRoot == "" {
		return ""
	}
	return filepath.Join(dataRoot, "tmp", pendingBootFileName)
}

// RecordPendingHypervisorBoot records (or clears) the pending hypervisor boot
// mode for the current OS boot session. If <dataRoot>/tmp already exists, it is
// also persisted atomically there so reopening Reims-Go before restarting
// Windows retains the indicator without writing to uninitialized paths.
func RecordPendingHypervisorBoot(dataRoot string, liveState WHPXState, enable bool) string {
	return recordPendingHypervisorBootSession(dataRoot, liveState, enable, currentBootSession())
}

func recordPendingHypervisorBootSession(dataRoot string, liveState WHPXState, enable bool, sess bootSession) string {
	target := ResolvePendingHypervisorTarget(liveState, enable)
	pendingBootMu.Lock()
	defer pendingBootMu.Unlock()

	p := pendingBootFilePath(dataRoot)
	if target == "" || !sess.valid() {
		pendingBootMem = nil
		if p != "" {
			_ = os.Remove(p)
		}
		if pendingBootPath != "" && pendingBootPath != p {
			_ = os.Remove(pendingBootPath)
		}
		pendingBootPath = ""
		return ""
	}

	rec := pendingHypervisorRecord{
		BootMarker: sess.Marker,
		BootEpoch:  sess.EpochSec,
		TickMs:     sess.TickMs,
		Target:     target,
	}
	pendingBootMem = &rec
	if p != "" {
		tmpDir := filepath.Dir(p)
		if st, err := os.Stat(tmpDir); err == nil && st.IsDir() {
			if raw, merr := json.Marshal(rec); merr == nil {
				if atomicfile.Write(p, append(raw, '\n'), 0o600) == nil {
					if pendingBootPath != "" && pendingBootPath != p {
						_ = os.Remove(pendingBootPath)
					}
					pendingBootPath = p
				}
			}
		}
	}
	return target
}

// ReadPendingHypervisorBoot returns "auto", "off", or "" for the current Windows
// boot session. Read-only: never creates directories or writes files during Inspect.
func ReadPendingHypervisorBoot(dataRoot string, liveState WHPXState) string {
	return readPendingHypervisorBootSession(dataRoot, liveState, currentBootSession())
}

func readPendingHypervisorBootSession(dataRoot string, liveState WHPXState, sess bootSession) string {
	if !sess.valid() {
		return ""
	}
	validTarget := func(rec pendingHypervisorRecord) string {
		if !sameBootSession(rec, sess) {
			return ""
		}
		switch rec.Target {
		case HypervisorBootAuto:
			if liveState == WHPXReady {
				return ""
			}
			return HypervisorBootAuto
		case HypervisorBootOff:
			if liveState != WHPXReady {
				return ""
			}
			return HypervisorBootOff
		default:
			return ""
		}
	}

	pendingBootMu.Lock()
	if pendingBootMem != nil {
		t := validTarget(*pendingBootMem)
		if t == "" {
			pendingBootMem = nil
			pendingBootPath = ""
		}
		pendingBootMu.Unlock()
		if t != "" {
			return t
		}
	} else {
		pendingBootMu.Unlock()
	}

	p := pendingBootFilePath(dataRoot)
	if p == "" {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var rec pendingHypervisorRecord
	if json.Unmarshal(raw, &rec) != nil {
		return ""
	}
	return validTarget(rec)
}

// hypervisorBootStateFileName stores the last hypervisorlaunchtype value this
// app wrote to BCD. Unlike the pending marker above, it intentionally survives
// Windows restarts: after a reboot the Settings page still needs to know that
// the configured boot state is "off" (or "auto") so it can offer the opposite
// action.
const hypervisorBootStateFileName = "hypervisor-boot-state.json"

type hypervisorBootStateRecord struct {
	Target   string `json:"target"` // "auto" | "off"
	DataRoot string `json:"data_root,omitempty"`
}

var (
	hypervisorBootStateMu   sync.Mutex
	hypervisorBootStateMem  *hypervisorBootStateRecord
	hypervisorBootStatePath string
)

func hypervisorBootStateFilePath(dataRoot string) string {
	if dataRoot == "" {
		return ""
	}
	return filepath.Join(dataRoot, "tmp", hypervisorBootStateFileName)
}

func normalizeHypervisorBootTarget(target string) string {
	switch target {
	case HypervisorBootAuto, HypervisorBootOff:
		return target
	default:
		return ""
	}
}

// RecordHypervisorBootState persists the boot launch value written to BCD by a
// successful elevated SetHypervisorBootElevated call. It is not scoped to the
// current Windows boot session, so the configured state stays visible after a
// restart and after the app itself is restarted.
func RecordHypervisorBootState(dataRoot, target string) string {
	target = normalizeHypervisorBootTarget(target)
	hypervisorBootStateMu.Lock()
	defer hypervisorBootStateMu.Unlock()

	rec := &hypervisorBootStateRecord{Target: target, DataRoot: dataRoot}
	hypervisorBootStateMem = rec

	p := hypervisorBootStateFilePath(dataRoot)
	if hypervisorBootStatePath != "" && hypervisorBootStatePath != p {
		_ = os.Remove(hypervisorBootStatePath)
	}
	hypervisorBootStatePath = ""
	if p == "" {
		return target
	}
	// Never create <dataRoot>/tmp: an unconfirmed / first-run root must stay clean.
	if st, err := os.Stat(filepath.Dir(p)); err != nil || !st.IsDir() {
		return target
	}
	if raw, err := json.Marshal(rec); err == nil {
		if atomicfile.Write(p, append(raw, '\n'), 0o600) == nil {
			hypervisorBootStatePath = p
		}
	}
	return target
}

// ReadHypervisorBootState returns the last boot launch value recorded by this
// app ("auto" or "off"), or "" when the value is unknown (for example when the
// user changed BCD from an elevated command line outside the app).
func ReadHypervisorBootState(dataRoot string) string {
	hypervisorBootStateMu.Lock()
	defer hypervisorBootStateMu.Unlock()
	if rec := hypervisorBootStateMem; rec != nil && rec.DataRoot == dataRoot {
		return normalizeHypervisorBootTarget(rec.Target)
	}
	p := hypervisorBootStateFilePath(dataRoot)
	if p == "" {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var rec hypervisorBootStateRecord
	if json.Unmarshal(raw, &rec) != nil {
		return ""
	}
	rec.DataRoot = dataRoot
	hypervisorBootStateMem = &rec
	hypervisorBootStatePath = p
	return normalizeHypervisorBootTarget(rec.Target)
}
