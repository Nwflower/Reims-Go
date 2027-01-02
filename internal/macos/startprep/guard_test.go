package startprep

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

const testGuardVMToml = `name = 'mac'
profile = 'q35-x86_64'
cpus = 4
memory_mib = 8192
disk = 'disk.qcow2'
[q35]
opencore = 'opencore.qcow2'
firmware_code = 'OVMF_CODE.fd'
firmware_vars = 'OVMF_VARS.fd'
`

func writeGuardVMDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(testGuardVMToml), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeLiveFyRunState(t *testing.T, dir string) {
	t.Helper()
	pid := os.Getpid()
	createdAt, _ := host.ProcessCreateTime(uint32(pid))
	raw, err := json.Marshal(fyrun.RuntimeState{
		PID:       pid,
		CreatedAt: createdAt,
		Endpoint:  `\\.\pipe\reims-test`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMutationGuardBlocksLiveFyRunAndLegacyQEMU(t *testing.T) {
	t.Run("stopped VM passes", func(t *testing.T) {
		dir := writeGuardVMDir(t)
		guard := MutationGuard{Locale: i18n.EnUS}
		st, err := guard.Inspect(dir)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if st.Running() || st.Suspended() {
			t.Fatalf("unexpected state for stopped VM: %+v", st)
		}
		if err := guard.Check(dir, "mac", "deleting"); err != nil {
			t.Fatalf("Check(stopped): %v", err)
		}
		release, err := guard.LockAndCheck(t.Context(), dir, "mac", "deleting")
		if err != nil {
			t.Fatalf("LockAndCheck(stopped): %v", err)
		}
		release()
	})

	t.Run("live FyRun process blocks all mutations", func(t *testing.T) {
		dir := writeGuardVMDir(t)
		writeLiveFyRunState(t, dir)
		guard := MutationGuard{Locale: i18n.EnUS}
		st, err := guard.Inspect(dir)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if !st.FyRunRunning || !st.Running() || st.FyRunState.PID != os.Getpid() {
			t.Fatalf("expected live FyRun state, got %+v", st)
		}
		for _, action := range []string{"deleting", "modifying settings", "cloning", "resizing", "compacting", "upgrading to NVMe"} {
			err := guard.Check(dir, "mac", action)
			if !errors.Is(err, ErrFyRunRunning) {
				t.Fatalf("action %q: err = %v, want ErrFyRunRunning", action, err)
			}
		}
		// Even AllowLegacyQEMURunning must NEVER permit mutating a live FyRun VM.
		err = guard.CheckWithOptions(dir, "mac", "modifying settings", MutationCheckOptions{AllowLegacyQEMURunning: true})
		if !errors.Is(err, ErrFyRunRunning) {
			t.Fatalf("AllowLegacyQEMURunning unexpectedly permitted live FyRun VM: %v", err)
		}
	})

	t.Run("live legacy qemu.pid blocks mutations", func(t *testing.T) {
		dir := writeGuardVMDir(t)
		if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := MutationGuard{Locale: i18n.EnUS}
		st, err := guard.Inspect(dir)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if !st.LegacyQEMURunning || st.LegacyQEMUPID != os.Getpid() {
			t.Fatalf("expected active legacy QEMU PID, got %+v", st)
		}
		err = guard.Check(dir, "mac", "deleting")
		if !errors.Is(err, ErrLegacyQEMURunning) {
			t.Fatalf("Check(legacy QEMU): err = %v, want ErrLegacyQEMURunning", err)
		}
		// AllowLegacyQEMURunning allows legacy QEMU online Set while still guarding FyRun/suspend.
		if err := guard.CheckWithOptions(dir, "mac", "modifying settings", MutationCheckOptions{AllowLegacyQEMURunning: true}); err != nil {
			t.Fatalf("CheckWithOptions(AllowLegacyQEMURunning): %v", err)
		}
	})

	t.Run("stale qemu.pid does not block", func(t *testing.T) {
		dir := writeGuardVMDir(t)
		if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("2147483647\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := MutationGuard{Locale: i18n.EnUS}
		if err := guard.Check(dir, "mac", "deleting"); err != nil {
			t.Fatalf("stale qemu.pid should not block, got %v", err)
		}
	})

	t.Run("corrupt qemu.pid fails closed", func(t *testing.T) {
		dir := writeGuardVMDir(t)
		if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("not-a-pid"), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := MutationGuard{Locale: i18n.EnUS}
		if err := guard.Check(dir, "mac", "deleting"); err == nil {
			t.Fatal("expected corrupt qemu.pid to fail closed")
		}
	})
}

func TestMutationGuardBlocksAllLegacySuspendFormats(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(t *testing.T, dir string)
		wantFormat string
	}{
		{
			name: "go_published_suspend",
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "suspend.vmstate"), []byte("state"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "suspend.json"), []byte(`{"schema_version":2}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantFormat: "suspend.vmstate/suspend.json",
		},
		{
			name: "go_staged_tmp_suspend",
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "suspend.vmstate.tmp"), []byte("state"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "suspend.json.tmp"), []byte(`{"schema_version":2}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantFormat: "suspend.vmstate/suspend.json",
		},
		{
			name: "ctl_suspended_dir",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, "suspended"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			wantFormat: "suspended/",
		},
		{
			name: "ctl_suspended_part_dir",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, "suspended.part"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			wantFormat: "suspended.part/",
		},
		{
			name: "go_resume_pending",
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, ".reims-go-resume.json"), []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantFormat: ".reims-go-resume.json",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeGuardVMDir(t)
			tc.setup(t, dir)
			guard := MutationGuard{Locale: i18n.EnUS}
			st, err := guard.Inspect(dir)
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if !st.Suspended() {
				t.Fatalf("expected Suspended=true, got %+v", st)
			}
			if !strings.Contains(strings.Join(st.SuspendFormats(), ","), tc.wantFormat) {
				t.Fatalf("SuspendFormats = %q, want %q", st.SuspendFormats(), tc.wantFormat)
			}
			err = guard.CheckWithOptions(dir, "mac", "cloning", MutationCheckOptions{SuspendCode: "E_VM_CLONE_SUSPENDED"})
			if !errors.Is(err, ErrLegacySuspended) {
				t.Fatalf("Check err = %v, want ErrLegacySuspended", err)
			}
			var ce *i18n.CodedError
			if !errors.As(err, &ce) || ce.Code != "E_VM_CLONE_SUSPENDED" {
				t.Fatalf("expected CodedError E_VM_CLONE_SUSPENDED, got %v", err)
			}
		})
	}
}
