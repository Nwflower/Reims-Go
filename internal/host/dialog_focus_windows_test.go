package host

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestDialogFocusGuardErrors(t *testing.T) {
	if err := guardDialogWindow("reims-go-missing-dialog-window-test"); err == nil {
		t.Fatal("missing window was accepted")
	}
	if err := installDialogFocusGuard(0); err == nil {
		t.Fatal("invalid HWND was accepted")
	}
}

func TestDialogFocusGuard(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Use a hidden window so the test never takes keyboard focus from the user.
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)),
		0, 0x80000000, 0, 0, 10, 10, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer vcDestroyWindow.Call(hwnd)

	const probe = 0x8001 // WM_APP + 1
	var focuses int
	def := user32.NewProc("DefWindowProcW")
	observer := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		switch msg {
		case dialogSetFocus:
			focuses++
			return wp
		case probe:
			return wp + lp
		}
		result, _, _ := def.Call(h, msg, wp, lp)
		return result
	})
	setProc := setDialogProc
	if unsafe.Sizeof(hwnd) == 4 {
		setProc = user32.NewProc("SetWindowLongW")
	}
	old, _, err := setProc.Call(hwnd, dialogWndProc, observer)
	if old == 0 {
		t.Fatal(err)
	}
	defer setProc.Call(hwnd, dialogWndProc, old)
	if err := installDialogFocusGuard(hwnd); err != nil {
		t.Fatal(err)
	}
	send := user32.NewProc("SendMessageW")
	enable := user32.NewProc("EnableWindow")
	for i := 0; i < 50; i++ {
		enable.Call(hwnd, 0)
		send.Call(hwnd, dialogSetFocus, 1, 0)
		if focuses != i {
			t.Fatal("forwarded focus to a disabled window")
		}
		if r, _, _ := send.Call(hwnd, probe, 5, 7); r != 12 {
			t.Fatal("unrelated message or return value changed")
		}
		if i%2 == 0 {
			send.Call(hwnd, dialogKillFocus, 0, 0)
		}
		enable.Call(hwnd, 1)
		if focuses != i {
			t.Fatal("replayed focus to a background window")
		}
		if r, _, _ := send.Call(hwnd, dialogSetFocus, 42, 0); r != 42 || focuses != i+1 {
			t.Fatal("normal focus was not forwarded exactly once")
		}
	}
}
