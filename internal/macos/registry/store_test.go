package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/pelletier/go-toml/v2"
)

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRegistryKeepsRowsAndExtensions(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", t.TempDir())
	t.Setenv("REIMS_CTL_DATA_DIR", t.TempDir())
	s := Store{Dir: Dir("unused")}
	if s.Dir != os.Getenv("REIMS_CTL_CONFIG_DIR") || DataDir(nil) != os.Getenv("REIMS_CTL_DATA_DIR") {
		t.Fatal("ctl environment ignored")
	}
	path := filepath.Join(s.Dir, "vms.toml")
	dir := t.TempDir()
	original := fmt.Sprintf(`schema = 7
[[vm]]
name = 'zulu'
dir = '%s'
pin = 0xCAFE # kept with zulu
[vm.extensions]
roles = ['local','test']
[future]
date = 2026-12-31
`, dir)
	writeText(t, path, original)
	other := t.TempDir()
	if err := s.RegisterVM(t.Context(), "alpha", other); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListRegistered()
	if err != nil || !reflect.DeepEqual(got, []Entry{{Name: "alpha", Dir: other}, {Name: "zulu", Dir: dir}}) {
		t.Fatal(got, err)
	}
	if !strings.Contains(readText(t, path), "pin = 0xCAFE # kept with zulu") {
		t.Fatal("untouched row reformatted")
	}
	for _, input := range []Entry{{"zulu", other}, {"another", dir}} {
		if err := s.RegisterVM(t.Context(), input.Name, input.Dir); err == nil {
			t.Fatalf("accepted duplicate: %+v", input)
		}
	}
	if err := s.UnregisterVM(t.Context(), "alpha"); err != nil {
		t.Fatal(err)
	}
	moved := t.TempDir()
	if err := s.UpdateRegistry(t.Context(), func(r *Registry) error { r.VMs[0].Dir = moved; return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readText(t, path), "pin = 0xCAFE # kept with zulu") {
		t.Fatal("relocation changed extension spelling")
	}
	var saved struct {
		Schema int
		VM     []struct {
			Name, Dir  string
			Pin        int
			Extensions struct{ Roles []string }
		}
		Future struct{ Date toml.LocalDate }
	}
	if err := toml.Unmarshal([]byte(readText(t, path)), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Schema != 7 || len(saved.VM) != 1 || saved.VM[0].Name != "zulu" || saved.VM[0].Dir != moved || saved.VM[0].Pin != 0xcafe || len(saved.VM[0].Extensions.Roles) != 2 || saved.Future.Date.Year != 2026 {
		t.Fatalf("%+v", saved)
	}
	if err := s.UnregisterVM(t.Context(), "zulu"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ListRegistered(); err != nil || len(rows) != 0 || !strings.Contains(readText(t, path), "future") {
		t.Fatal(rows, err)
	}
}

func TestFailedRegistryChangesLeaveOriginal(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	path := filepath.Join(s.Dir, "vms.toml")
	for _, bad := range []string{"[vm", "vm=2", "[[vm]]\nname='broken'", "[[vm]]\nname='a'\ndir='one'\n[[vm]]\nname='a'\ndir='two'"} {
		writeText(t, path, bad)
		if err := s.RegisterVM(t.Context(), "new", t.TempDir()); err == nil || readText(t, path) != bad {
			t.Fatalf("overwrote %s: %v", bad, err)
		}
	}
	const original = "vm=[]\n"
	writeText(t, path, original)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.UpdateRegistry(ctx, func(r *Registry) error { cancel(); return r.Append("late", s.Dir) })
	if !errors.Is(err, context.Canceled) || readText(t, path) != original {
		t.Fatal(err)
	}
	if err := s.UnregisterVM(t.Context(), "missing"); !errors.Is(err, os.ErrNotExist) || readText(t, path) != original {
		t.Fatal(err)
	}
}

func TestConcurrentWritersReloadUnderLock(t *testing.T) {
	s, vmDir := testVM(t)
	const workers = 12
	errs := make(chan error, workers)
	for i := range workers {
		go func() {
			name := fmt.Sprintf("mac-%02d", i)
			err := s.RegisterVM(t.Context(), name, filepath.Join(vmDir, name))
			if err == nil {
				err = s.UpdateVMConfig(t.Context(), vmDir, func(c VMConfig) error {
					c["cpus"] = c["cpus"].(int64) + 1
					return nil
				})
			}
			errs <- err
		}()
	}
	for range workers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if rows, err := s.ListRegistered(); err != nil || len(rows) != workers {
		t.Fatal(rows, err)
	}
	if cfg, err := ReadVMConfig(vmDir); err != nil || cfg["cpus"] != int64(4+workers) {
		t.Fatal(cfg, err)
	}
}

func TestRegistryProcessExclusion(t *testing.T) {
	const key = "REIMS_REGISTRY_TEST_LOCK_DIR"
	if dir := os.Getenv(key); dir != "" {
		ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
		defer cancel()
		if err := WithRegistryLock(ctx, dir, func() error { return errors.New("child entered critical section") }); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	err := WithRegistryLock(t.Context(), dir, func() error {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRegistryProcessExclusion$")
		host.HideConsole(cmd)
		cmd.Env = append(os.Environ(), key+"="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("lock child: %w: %s", err, out)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WithRegistryLock(t.Context(), dir, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestWriterWaitsForBothLockConventions(t *testing.T) {
	s, vmDir := testVM(t)
	for _, path := range []string{
		filepath.Join(s.Dir, "vms.toml.lock"), filepath.Join(s.Dir, "vms.lock"),
		filepath.Join(vmDir, ".reims-go-vm-operation.lock"), filepath.Join(vmDir, ".reims-ctl-lock"),
	} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			release, err := filelock.Acquire(t.Context(), path, time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
			defer cancel()
			if err := s.EjectMedia(ctx, vmDir); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		})
	}
	if err := s.EjectMedia(t.Context(), vmDir); err != nil {
		t.Fatal(err)
	}
}
