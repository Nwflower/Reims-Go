package vm

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

type continuationSpy struct {
	driver.InstallSupervisor
	calls int
	err   error
}

func (s *continuationSpy) NeedsContinuation(string) (bool, error) {
	s.calls++
	return false, s.err
}

func TestIdleProfileInvalidation(t *testing.T) {
	var cache IdleProfiles
	sup := &continuationSpy{}
	pid := 42
	vm := driver.VMInfo{DriverID: driver.BuiltinStambhaDriverID, Name: "arm", Directory: t.TempDir(), PID: &pid}
	check := func(want int) {
		t.Helper()
		if cache.NeedsContinuation(vm, sup) || sup.calls != want {
			t.Fatalf("checks=%d, want %d", sup.calls, want)
		}
	}
	check(1)
	check(1)
	if err := os.WriteFile(filepath.Join(vm.Directory, "stambha.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(2)
	check(2)
	pid++
	sup.err = errors.New("busy")
	check(3)
	sup.err = nil
	check(4)
	check(4)
}

func TestAspectSettingInvalidation(t *testing.T) {
	dir := t.TempDir()
	stamp, enabled := AspectSetting(dir, 42, FileStamp{}, false)
	if enabled {
		t.Fatal("unexpected default")
	}
	if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
		t.Fatal(err)
	}
	next, on := AspectSetting(dir, 42, stamp, enabled)
	if next == stamp || !on {
		t.Fatal("display change not observed")
	}
	if same, again := AspectSetting(dir, 42, next, on); same != next || !again {
		t.Fatal("did not reuse setting")
	}
	if _, err := vmstart.SaveVMLockAspectRatio(dir, false); err != nil {
		t.Fatal(err)
	}
	if _, on = AspectSetting(dir, 42, next, on); on {
		t.Fatal("disabled setting not observed")
	}
}

func TestStopListedVMsPicksUpNewBatch(t *testing.T) {
	var calls []string
	lists := 0
	err := StopListedVMs(t.Context(), i18n.EnUS, func(context.Context) ([]driver.VMListItem, error) {
		lists++
		switch lists {
		case 1:
			return []driver.VMListItem{{Name: "vm", DriverID: "one", State: "running"}, {Name: "vm", DriverID: "two", State: "running"}}, nil
		case 2:
			return []driver.VMListItem{{Name: "vm", DriverID: "three", State: "running"}}, nil
		}
		return nil, nil
	}, func(_ context.Context, vm driver.VMListItem) error {
		calls = append(calls, vm.DriverID)
		return nil
	})
	if err != nil || lists != 3 || !slices.Equal(calls, []string{"one", "two", "three"}) {
		t.Fatalf("err=%v lists=%d calls=%v", err, lists, calls)
	}
}

func TestAspectSettingRetriesUnreadablePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".reims-go-display.json"), 0700); err != nil {
		t.Fatal(err)
	}
	stamp, on := AspectSetting(dir, 42, FileStamp{}, true)
	if stamp != (FileStamp{}) || !on {
		t.Fatalf("cached read failure: %+v %t", stamp, on)
	}
}

func TestStopBatchConvergesAfterIndependentExit(t *testing.T) {
	lists, stops := 0, 0
	err := StopListedVMs(t.Context(), i18n.EnUS, func(context.Context) ([]driver.VMListItem, error) {
		lists++
		if lists == 1 {
			return []driver.VMListItem{{Name: "one", State: "running"}, {Name: "two", State: "running"}, {Name: "three", State: "running"}}, nil
		}
		return nil, nil
	}, func(context.Context, driver.VMListItem) error {
		stops++
		return []error{driver.ErrVMNotRunning, os.ErrNotExist, nil}[stops-1]
	})
	if err != nil || lists != 2 || stops != 3 {
		t.Fatalf("lists=%d stops=%d err=%v", lists, stops, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = StopListedVMs(ctx, i18n.EnUS, func(context.Context) ([]driver.VMListItem, error) { cancel(); return nil, nil }, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled empty list returned %v", err)
	}
}

func TestDiskUsageDoesNotCacheRawFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.QCOW2")
	data := make([]byte, 1024)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	detail := Detail{Info: driver.VMInfo{DiskPath: path}, disk: &diskCache{}}
	// A missing or unreadable header has the same raw fallback. Recover
	// with an identical Stat fingerprint so only a fresh read can succeed.
	if du := detail.Usage(); du.Format != "raw" || detail.disk.info != nil {
		t.Fatalf("cached raw placeholder: %+v", du)
	}
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint64(data[24:], 128<<30)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if du := detail.Usage(); du.Format != "qcow2" || du.VirtualBytes != 128<<30 || detail.disk.info == nil {
		t.Fatalf("failed to refresh and cache recovered header: %+v", du)
	}
}
