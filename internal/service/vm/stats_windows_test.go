package vm

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"golang.org/x/sys/windows"
)

func TestDiskUsageRetriesAfterSharingViolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.qcow2")
	data := make([]byte, 1024)
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint64(data[24:], 128<<30)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	detail := Detail{Info: driver.VMInfo{DiskPath: path}, disk: &diskCache{}}
	func() {
		h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		if f, err := os.Open(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			if f != nil {
				f.Close()
			}
			t.Fatalf("expected sharing violation, got %v", err)
		}
		if du := detail.Usage(); du.Format != "raw" || detail.disk.info != nil {
			t.Fatalf("cached unreadable header: %+v", du)
		}
	}()
	if du := detail.Usage(); du.Format != "qcow2" || du.VirtualBytes != 128<<30 {
		t.Fatalf("did not retry unchanged disk after unlock: %+v", du)
	}
}
