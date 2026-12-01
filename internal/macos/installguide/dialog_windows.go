package installguide

import (
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/i18n"
)

const (
	idTitle     = 100
	idBody      = 101
	idInputHint = 102
	idCode      = 103
	idStage     = 104
	idFold      = 110
	idLeft      = 111
	idRight     = 112
	idExtra     = 113
	idJump      = 114
	idCancel    = 2 // IDCANCEL, including Escape in the dialog message loop.
	wmAction    = 0x8001
)

// dialogTemplate emits a minimal Win32 DLGTEMPLATE containing real native
// controls (for Tab navigation, Enter/Esc, and accessibility). Exact DPI-scaled
// pixel geometry and typography matching tokens.css are applied in layoutPanel
// during WM_INITDIALOG.
func dialogTemplate(p page, c content, locale i18n.Locale) []uint16 {
	const (
		button = 0x80
		label  = 0x82
	)

	// WS_POPUP | WS_CLIPCHILDREN | DS_SETFONT, WS_EX_TOOLWINDOW | WS_EX_LAYERED.
	data := []uint16{0x40, 0x8200, 0x80, 8, 0, 0, 0, 180, 40, 0, 0}
	addString := func(s string) {
		data = append(data, utf16.Encode([]rune(s))...)
		data = append(data, 0)
	}
	addString(c.title)
	data = append(data, 9)
	addString(dialogBaseFontFace(locale))
	item := func(class, id uint16, caption string) {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		style := uint16(0x5000) // WS_CHILD | WS_VISIBLE
		var controlStyle uint16
		if class == button {
			style |= 1          // WS_TABSTOP
			controlStyle = 0x0b // BS_OWNERDRAW
			if id == idRight && c.disableRight {
				style |= 0x0800 // WS_DISABLED
			}
		} else {
			controlStyle = 0x0d // SS_OWNERDRAW
		}
		data = append(data, controlStyle, style, 0, 0, 0, 0, 10, 10, id, 0xffff, class)
		addString(caption)
		data = append(data, 0)
		data[4]++
	}

	if p == compact {
		item(button, idFold, c.right)
		return data
	}

	if c.stage != "" {
		item(label, idStage, c.stage)
	}
	if c.fold != "" {
		item(button, idFold, c.fold)
	}
	item(label, idTitle, c.title)
	if c.body != "" {
		item(label, idBody, c.body)
	}
	if c.code != "" {
		item(label, idCode, c.code)
	}
	if c.inputHint != "" {
		item(label, idInputHint, c.inputHint)
	}
	if c.left != "" {
		item(button, idLeft, c.left)
	}
	if c.extra != "" {
		item(button, idExtra, c.extra)
	}
	if c.right != "" {
		item(button, idRight, c.right)
	}
	if c.cancel != "" {
		item(button, idCancel, c.cancel)
	}
	if c.jump != "" {
		item(button, idJump, c.jump)
	}
	return data
}

var dialogProc = syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case 0x0110: // WM_INITDIALOG
		stylePanel(hwnd, lp)
	case 0x0005: // WM_SIZE
		roundPanel(hwnd)
	case 0x02e0: // WM_DPICHANGED
		layoutPanel(hwnd)
		roundPanel(hwnd)
		invalidateRect.Call(hwnd, 0, 0)
		return 1
	case 0x000f: // WM_PAINT
		paintDialogFrame(hwnd)
		return 1
	case 0x0014: // WM_ERASEBKGND (WM_PAINT fills the client area)
		return 1
	case 0x0318: // WM_PRINTCLIENT
		if wp != 0 {
			paintDialogDC(hwnd, wp)
			return 1
		}
	case 0x0136, 0x0138: // WM_CTLCOLORDLG, WM_CTLCOLORSTATIC
		return panelBrush(hwnd, wp)
	case 0x002b: // WM_DRAWITEM
		if lp != 0 {
			var it drawItem
			rtlMoveMemory.Call(uintptr(unsafe.Pointer(&it)), lp, unsafe.Sizeof(it))
			paintItem(&it)
			return 1
		}
	case 0x0111: // WM_COMMAND
		id := wp & 0xffff
		if wp>>16 == 0 && (id == idFold || id == idLeft || id == idRight || id == idExtra || id == idJump || id == idCancel) {
			postMessage.Call(hwnd, wmAction, id, 0)
			return 1
		}
	case 0x0010: // WM_CLOSE: leave a way to reopen the guide.
		postMessage.Call(hwnd, wmAction, idCancel, 0)
		return 1
	case 0x0082: // WM_NCDESTROY
		cleanupPanelState(hwnd)
	}
	return 0
})
