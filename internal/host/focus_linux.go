//go:build linux

package host

/*
#cgo pkg-config: x11
#include <X11/Xlib.h>
#include <X11/Xatom.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>

static int reims_focus_pids(Display *d, Window root, const uint32_t *pids, int count) {
	Atom clientList = XInternAtom(d, "_NET_CLIENT_LIST", False);
	Atom wmPid = XInternAtom(d, "_NET_WM_PID", False);
	Atom active = XInternAtom(d, "_NET_ACTIVE_WINDOW", False);
	Atom actual = None;
	int fmt = 0;
	unsigned long n = 0, left = 0;
	unsigned char *data = NULL;
	if (XGetWindowProperty(d, root, clientList, 0, 0x7fffffff, False, XA_WINDOW,
		&actual, &fmt, &n, &left, &data) != Success || !data || n == 0) {
		if (data) XFree(data);
		return 0;
	}
	Window *windows = (Window *)data;
	int focused = 0;
	for (unsigned long i = 0; i < n && !focused; i++) {
		Window w = windows[i];
		Atom pidActual = None;
		int pidFmt = 0;
		unsigned long pidN = 0, pidLeft = 0;
		unsigned char *pidData = NULL;
		if (XGetWindowProperty(d, w, wmPid, 0, 1, False, XA_CARDINAL,
			&pidActual, &pidFmt, &pidN, &pidLeft, &pidData) != Success || !pidData || pidN == 0) {
			if (pidData) XFree(pidData);
			continue;
		}
		uint32_t pid = ((uint32_t *)pidData)[0];
		XFree(pidData);
		for (int j = 0; j < count; j++) {
			if (pids[j] == 0 || pids[j] != pid) continue;
			XEvent ev;
			memset(&ev, 0, sizeof(ev));
			ev.xclient.type = ClientMessage;
			ev.xclient.window = w;
			ev.xclient.message_type = active;
			ev.xclient.format = 32;
			ev.xclient.data.l[0] = 1;
			ev.xclient.data.l[1] = CurrentTime;
			ev.xclient.data.l[2] = (long)w;
			ev.xclient.data.l[3] = 0;
			ev.xclient.data.l[4] = 0;
			XSendEvent(d, root, False, SubstructureRedirectMask | SubstructureNotifyMask, &ev);
			XSetInputFocus(d, w, RevertToParent, CurrentTime);
			focused = 1;
			break;
		}
	}
	XFree(data);
	XFlush(d);
	return focused;
}
*/
import "C"

import (
	"unsafe"
)

// FocusProcessTreeWindow activates the first X11 client window owned by one of
// the supplied PIDs (normally the QEMU process for a VM).
func FocusProcessTreeWindow(pids []uint32) bool {
	if len(pids) == 0 {
		return false
	}
	display := C.XOpenDisplay(nil)
	if display == nil {
		return false
	}
	defer C.XCloseDisplay(display)
	root := C.XDefaultRootWindow(display)
	ptr := (*C.uint32_t)(unsafe.Pointer(&pids[0]))
	ok := C.reims_focus_pids(display, root, ptr, C.int(len(pids)))
	return ok != 0
}
