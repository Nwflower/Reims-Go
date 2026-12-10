package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestInstallReportsLockedStagingCleanupFailure(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	staged := exe + ".new"
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, download, "candidate")
	started, err := installWithStageWriter(exe, exe, download, false, func(src string, out *os.File) error {
		if err := writeExecutable(src, out); err != nil {
			t.Fatal(err)
		}
		path, err := windows.UTF16PtrFromString(staged)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := windows.CloseHandle(handle); err != nil {
				t.Error(err)
			}
		})
		return nil
	}, startOK)
	var moveErr *os.LinkError
	var removeErr *os.PathError
	if started || !errors.As(err, &moveErr) || moveErr.Old != staged || moveErr.New != exe ||
		!errors.As(err, &removeErr) || removeErr.Op != "remove" || removeErr.Path != staged ||
		!errors.Is(removeErr, windows.ERROR_SHARING_VIOLATION) || !strings.Contains(err.Error(), removeErr.Error()) {
		t.Fatalf("missing move or cleanup failure: started=%v err=%v", started, err)
	}
	if read(t, exe) != "running" || read(t, staged) != "candidate" {
		t.Fatal("failed installation changed the original executable or staged bytes")
	}
}
