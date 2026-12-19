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
	if err := installDialogFocusGuard(0, dialogFocusOwners); err == nil {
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
		case dialogActivate:
			return 0 // don't let DefWindowProc set real focus in this test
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
	owners := dialogFocusOwners
	if err := installDialogFocusGuard(hwnd, func() (uintptr, uintptr) { return owners() }); err != nil {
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

	// Control only the two HWND queries. Use real WM_ENABLE delivery and a
	// hidden window to reproduce a foreground transition deterministically.
	var focus, foreground uintptr
	owners = func() (uintptr, uintptr) { return focus, foreground }
	begin := func() {
		focus, foreground = hwnd, 0
		enable.Call(hwnd, 0)
		send.Call(hwnd, dialogSetFocus, 0, 0)
		enable.Call(hwnd, 1)
	}
	dispatchCheck := func() {
		t.Helper()
		var m winMsg
		if ok, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, 0, 0, 1); ok == 0 || m.message != dialogNull {
			t.Fatalf("expected queued focus check, got %+v (present=%d)", m, ok)
		}
		vcDispatchMsg.Call(uintptr(unsafe.Pointer(&m)))
	}
	before := focuses
	begin()
	dispatchCheck()
	if focuses != before {
		t.Fatal("forwarded focus before the owner reached the foreground")
	}
	var m winMsg
	if ok, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, 0, 0, 0); ok != 0 {
		t.Fatal("queued focus check posted another message")
	}
	foreground = hwnd
	send.Call(hwnd, dialogActivate, 1, 0)
	send.Call(hwnd, dialogActivate, 2, 0)
	if focuses != before+1 {
		t.Fatal("did not restore focus exactly once after late activation")
	}

	begin()
	foreground = hwnd
	dispatchCheck()
	if focuses != before+2 {
		t.Fatal("missing focus when foreground settled without another activation")
	}

	for _, cancel := range []uintptr{dialogKillFocus, dialogActivate} {
		begin()
		send.Call(hwnd, cancel, 0, 0)
		foreground = hwnd
		dispatchCheck()
		send.Call(hwnd, dialogActivate, 1, 0)
		if focuses != before+2 {
			t.Fatalf("replayed stale focus after message %#x", cancel)
		}
	}
	begin()
	focus = 0
	foreground = hwnd
	dispatchCheck()
	if focuses != before+2 {
		t.Fatal("replayed focus after it moved to another window")
	}
}
