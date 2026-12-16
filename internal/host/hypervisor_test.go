package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyWHPXState(t *testing.T) {
	cases := []struct {
		name      string
		dll       bool
		hvPresent bool
		firmVirt  bool
		want      WHPXState
	}{
		{"missing dll without firmware virt", false, false, false, WHPXMissing},
		{"missing dll with firmware virt", false, false, true, WHPXMissing},
		{"hypervisor running (firmware virt reported false under root partition)", true, true, false, WHPXReady},
		{"hypervisor running (firmware virt true)", true, true, true, WHPXReady},
		{"hypervisor launch off with BIOS virtualization enabled", true, false, true, WHPXHypervisorOff},
		{"BIOS virtualization off or nested guest without VMX", true, false, false, WHPXNoHypervisor},
	}
	for _, tc := range cases {
		if got := ClassifyWHPXState(tc.dll, tc.hvPresent, tc.firmVirt); got != tc.want {
			t.Errorf("%s: ClassifyWHPXState(%v, %v, %v) = %q, want %q", tc.name, tc.dll, tc.hvPresent, tc.firmVirt, got, tc.want)
		}
	}
}

func TestEvaluateDeviceGuard(t *testing.T) {
	cases := []struct {
		name                     string
		vbs, hvci, secureKernel  uint32
		wantHVCI, wantVBSRunning bool
	}{
		{"all off", 0, 0, 0, false, false},
		{"hvci scenario enabled with secure kernel running and top-level vbs 0", 0, 1, 1, true, true},
		{"hvci scenario enabled pending reboot", 0, 1, 0, true, false},
		{"top-level vbs enabled without hvci", 1, 0, 0, false, true},
		{"secure kernel running without hvci", 0, 0, 1, false, true},
	}
	for _, tc := range cases {
		hvci, vbs := EvaluateDeviceGuard(tc.vbs, tc.hvci, tc.secureKernel)
		if hvci != tc.wantHVCI || vbs != tc.wantVBSRunning {
			t.Errorf("%s: EvaluateDeviceGuard(%d, %d, %d) = (%v, %v), want (%v, %v)",
				tc.name, tc.vbs, tc.hvci, tc.secureKernel, hvci, vbs, tc.wantHVCI, tc.wantVBSRunning)
		}
	}
}

func TestPendingHypervisorBootLifecycle(t *testing.T) {
	defer func() {
		pendingBootMu.Lock()
		pendingBootMem = nil
		pendingBootMu.Unlock()
	}()

	root := t.TempDir()
	// Before <dataRoot>/tmp exists, ReadPendingHypervisorBoot must not create files,
	// while in-memory state still tracks the current session.
	const boot1 = int64(1_700_000_000)
	if got := recordPendingHypervisorBootAt(root, WHPXReady, false, boot1); got != HypervisorBootOff {
		t.Fatalf("record disable while ready = %q, want %q", got, HypervisorBootOff)
	}
	if _, err := os.Stat(filepath.Join(root, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("must not create <dataRoot>/tmp before setup; stat err=%v", err)
	}
	if got := readPendingHypervisorBootAt(root, WHPXReady, boot1+30); got != HypervisorBootOff {
		t.Fatalf("read within NTP tolerance = %q, want %q", got, HypervisorBootOff)
	}

	// Undoing (setting enable=true while WHPX is still live Ready) clears pending state.
	if got := recordPendingHypervisorBootAt(root, WHPXReady, true, boot1+35); got != "" {
		t.Fatalf("undo back to live state = %q, want empty", got)
	}
	if got := readPendingHypervisorBootAt(root, WHPXReady, boot1+35); got != "" {
		t.Fatalf("read after undo = %q, want empty", got)
	}

	// With <dataRoot>/tmp present, record persists across process restarts (simulated by clearing memory)
	// within the same Windows boot session, and expires once Windows reboots (boot2).
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := recordPendingHypervisorBootAt(root, WHPXHypervisorOff, true, boot1); got != HypervisorBootAuto {
		t.Fatalf("record enable while hypervisor_off = %q, want %q", got, HypervisorBootAuto)
	}
	pendingBootMu.Lock()
	pendingBootMem = nil
	pendingBootMu.Unlock()

	if got := readPendingHypervisorBootAt(root, WHPXHypervisorOff, boot1+10); got != HypervisorBootAuto {
		t.Fatalf("read from disk in same boot = %q, want %q", got, HypervisorBootAuto)
	}
	// Simulated OS reboot (boot epoch jumps by 600s): stale record is ignored.
	const boot2 = boot1 + 600
	if got := readPendingHypervisorBootAt(root, WHPXHypervisorOff, boot2); got != "" {
		t.Fatalf("read after simulated reboot = %q, want empty", got)
	}
	// Also ignored if live state already converged to target in same boot.
	if got := readPendingHypervisorBootAt(root, WHPXReady, boot1+10); got != "" {
		t.Fatalf("read once live state is WHPXReady = %q, want empty", got)
	}
}

// The epoch-only helpers stand in for a boot session without a volatile marker.
func recordPendingHypervisorBootAt(dataRoot string, liveState WHPXState, enable bool, bootEpoch int64) string {
	return recordPendingHypervisorBootSession(dataRoot, liveState, enable, bootSession{EpochSec: bootEpoch})
}

func readPendingHypervisorBootAt(dataRoot string, liveState WHPXState, bootEpoch int64) string {
	return readPendingHypervisorBootSession(dataRoot, liveState, bootSession{EpochSec: bootEpoch})
}

func TestPendingHypervisorBootUndoAcrossDataRoots(t *testing.T) {
	defer func() {
		pendingBootMu.Lock()
		pendingBootMem = nil
		pendingBootPath = ""
		pendingBootMu.Unlock()
	}()

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootA, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootB, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}

	const boot1 = int64(1_700_000_000)
	if got := recordPendingHypervisorBootAt(rootA, WHPXReady, false, boot1); got != HypervisorBootOff {
		t.Fatalf("record disable in rootA = %q, want %q", got, HypervisorBootOff)
	}
	// Verify atomic write leaves no leftover temporary files in <rootA>/tmp.
	entries, err := os.ReadDir(filepath.Join(rootA, "tmp"))
	if err != nil || len(entries) != 1 || entries[0].Name() != pendingBootFileName {
		t.Fatalf("unexpected files in rootA/tmp after atomic write: %v (err=%v)", entries, err)
	}

	// User switches DataRoot to rootB and clicks Undo before restarting Windows.
	if got := recordPendingHypervisorBootAt(rootB, WHPXReady, true, boot1+5); got != "" {
		t.Fatalf("undo in rootB = %q, want empty", got)
	}
	// Simulate restarting Reims-Go process and switching back to rootA in the same boot session:
	// stale pending file in rootA/tmp must have been cleaned up on undo.
	pendingBootMu.Lock()
	pendingBootMem = nil
	pendingBootPath = ""
	pendingBootMu.Unlock()
	if got := readPendingHypervisorBootAt(rootA, WHPXReady, boot1+10); got != "" {
		t.Fatalf("stale pending record remained in rootA after undo in rootB: got %q, want empty", got)
	}
}

func TestPendingHypervisorBootFastRebootAndSleepResilience(t *testing.T) {
	defer func() {
		pendingBootMu.Lock()
		pendingBootMem = nil
		pendingBootPath = ""
		pendingBootMu.Unlock()
	}()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. S3 sleep / S4 hibernate wake: wall-clock minus GetTickCount64 drifts by 3600s
	// (> 120s tolerance), while kernel volatile BootMarker stays identical and TickMs increases.
	sessBeforeSleep := bootSession{Marker: "hw:1a2b3c4d", EpochSec: 1_700_000_000, TickMs: 25_000}
	if got := recordPendingHypervisorBootSession(root, WHPXReady, false, sessBeforeSleep); got != HypervisorBootOff {
		t.Fatalf("record before sleep = %q, want %q", got, HypervisorBootOff)
	}
	sessAfterSleep := bootSession{Marker: "hw:1a2b3c4d", EpochSec: 1_700_003_600, TickMs: 30_000}
	if got := readPendingHypervisorBootSession(root, WHPXReady, sessAfterSleep); got != HypervisorBootOff {
		t.Fatalf("pending state lost after sleep drift: got %q, want %q", got, HypervisorBootOff)
	}

	// 2. Fast NVMe reboot (completed in 30s, well within 120s wall-clock tolerance):
	// both volatile BootMarker change AND monotonic TickMs reset expire the stale record.
	sessFastRebootMarker := bootSession{Marker: "hw:9f8e7d6c", EpochSec: 1_700_000_030, TickMs: 40_000}
	if got := readPendingHypervisorBootSession(root, WHPXReady, sessFastRebootMarker); got != "" {
		t.Fatalf("fast reboot with new boot marker must expire pending state, got %q", got)
	}

	// Fallback path (no volatile marker): monotonic TickMs reset from 60s -> 8s detects fast reboot.
	sessFallbackBefore := bootSession{EpochSec: 1_700_000_000, TickMs: 60_000}
	_ = recordPendingHypervisorBootSession(root, WHPXReady, false, sessFallbackBefore)
	sessFallbackFastReboot := bootSession{EpochSec: 1_700_000_065, TickMs: 8_000}
	if got := readPendingHypervisorBootSession(root, WHPXReady, sessFallbackFastReboot); got != "" {
		t.Fatalf("fallback fast reboot with reset TickMs must expire pending state, got %q", got)
	}
}

func TestHypervisorBootStatePersistsAcrossRestarts(t *testing.T) {
	hypervisorBootStateMu.Lock()
	hypervisorBootStateMem = nil
	hypervisorBootStatePath = ""
	hypervisorBootStateMu.Unlock()
	t.Cleanup(func() {
		hypervisorBootStateMu.Lock()
		hypervisorBootStateMem = nil
		hypervisorBootStatePath = ""
		hypervisorBootStateMu.Unlock()
	})

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ReadHypervisorBootState(root); got != "" {
		t.Fatalf("unknown boot state = %q, want empty", got)
	}
	if got := RecordHypervisorBootState(root, HypervisorBootOff); got != HypervisorBootOff {
		t.Fatalf("record off = %q, want %q", got, HypervisorBootOff)
	}

	// Simulate restarting Windows and the app: unlike the pending marker, this
	// record must survive so the UI can still offer the reverse action.
	hypervisorBootStateMu.Lock()
	hypervisorBootStateMem = nil
	hypervisorBootStatePath = ""
	hypervisorBootStateMu.Unlock()
	if got := ReadHypervisorBootState(root); got != HypervisorBootOff {
		t.Fatalf("boot state after restart = %q, want %q", got, HypervisorBootOff)
	}

	// Re-enabling overwrites the stored target so the button flips back.
	if got := RecordHypervisorBootState(root, HypervisorBootAuto); got != HypervisorBootAuto {
		t.Fatalf("record auto = %q, want %q", got, HypervisorBootAuto)
	}
	hypervisorBootStateMu.Lock()
	hypervisorBootStateMem = nil
	hypervisorBootStatePath = ""
	hypervisorBootStateMu.Unlock()
	if got := ReadHypervisorBootState(root); got != HypervisorBootAuto {
		t.Fatalf("boot state after re-enable = %q, want %q", got, HypervisorBootAuto)
	}

	// A root without <dataRoot>/tmp must never be created by a state write.
	root2 := t.TempDir()
	if got := RecordHypervisorBootState(root2, HypervisorBootOff); got != HypervisorBootOff {
		t.Fatalf("record off without tmp = %q, want %q", got, HypervisorBootOff)
	}
	if _, err := os.Stat(filepath.Join(root2, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("must not create <dataRoot>/tmp, stat err=%v", err)
	}

	// Invalid targets are ignored rather than persisted as a bogus state.
	if got := RecordHypervisorBootState(root, "bogus"); got != "" {
		t.Fatalf("invalid target = %q, want empty", got)
	}
}

// A malformed, empty, foreign or hand-edited record must read as "unknown"
// instead of producing a bogus boot target that would flip the action button.
func TestReadHypervisorBootStateEdgeCases(t *testing.T) {
	reset := func() {
		hypervisorBootStateMu.Lock()
		hypervisorBootStateMem = nil
		hypervisorBootStatePath = ""
		hypervisorBootStateMu.Unlock()
	}
	reset()
	defer reset()

	if got := ReadHypervisorBootState(""); got != "" {
		t.Fatalf("empty dataRoot = %q, want empty", got)
	}

	cases := []struct {
		name      string
		raw       string
		writeFile bool
		mkdirTmp  bool
	}{
		{"missing tmp dir", "", false, false},
		{"missing file", "", false, true},
		{"malformed json", "{", true, true},
		{"empty file", "", true, true},
		{"non-string target", `{"target":1}`, true, true},
		{"invalid target", `{"target":"on","data_root":"x"}`, true, true},
		{"wrong case target", `{"target":"Auto"}`, true, true},
	}
	for _, tc := range cases {
		root := t.TempDir()
		if tc.mkdirTmp {
			if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if tc.writeFile {
			if err := os.WriteFile(hypervisorBootStateFilePath(root), []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		reset()
		if got := ReadHypervisorBootState(root); got != "" {
			t.Fatalf("%s: got %q, want empty", tc.name, got)
		}
	}
}

// Each data root keeps its own record; switching roots and restarting the app
// must not leak the other root's value into the current one.
func TestHypervisorBootStatePerDataRoot(t *testing.T) {
	reset := func() {
		hypervisorBootStateMu.Lock()
		hypervisorBootStateMem = nil
		hypervisorBootStatePath = ""
		hypervisorBootStateMu.Unlock()
	}
	reset()
	defer reset()

	rootA, rootB := t.TempDir(), t.TempDir()
	for _, r := range []string{rootA, rootB} {
		if err := os.MkdirAll(filepath.Join(r, "tmp"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if got := RecordHypervisorBootState(rootA, HypervisorBootOff); got != HypervisorBootOff {
		t.Fatalf("record rootA = %q, want %q", got, HypervisorBootOff)
	}
	reset()
	if got := ReadHypervisorBootState(rootA); got != HypervisorBootOff {
		t.Fatalf("rootA after restart = %q, want %q", got, HypervisorBootOff)
	}

	if got := RecordHypervisorBootState(rootB, HypervisorBootAuto); got != HypervisorBootAuto {
		t.Fatalf("record rootB = %q, want %q", got, HypervisorBootAuto)
	}
	reset()
	if got := ReadHypervisorBootState(rootB); got != HypervisorBootAuto {
		t.Fatalf("rootB after restart = %q, want %q", got, HypervisorBootAuto)
	}
}

// Whether a pending marker is written must depend on the live state that the
// WHv capability probe now reports correctly (no more permanent "ready").
func TestResolvePendingHypervisorTargetCombinations(t *testing.T) {
	cases := []struct {
		live   WHPXState
		enable bool
		want   string
	}{
		{WHPXReady, true, ""},
		{WHPXReady, false, HypervisorBootOff},
		{WHPXHypervisorOff, true, HypervisorBootAuto},
		{WHPXHypervisorOff, false, ""},
		{WHPXNoHypervisor, true, HypervisorBootAuto},
		{WHPXNoHypervisor, false, ""},
		{WHPXMissing, true, HypervisorBootAuto},
		{WHPXMissing, false, ""},
	}
	for _, tc := range cases {
		if got := ResolvePendingHypervisorTarget(tc.live, tc.enable); got != tc.want {
			t.Errorf("ResolvePendingHypervisorTarget(%s, %v) = %q, want %q", tc.live, tc.enable, got, tc.want)
		}
	}
}
