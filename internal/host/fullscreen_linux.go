//go:build linux

package host

/*
#cgo pkg-config: x11
#include <X11/Xlib.h>
#include <X11/Xatom.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>

// reims_find_pid_window returns the first managed X11 client window whose
// _NET_WM_PID matches one of the supplied PIDs, or 0 when none exists.
static Window reims_find_pid_window(Display *d, Window root, const uint32_t *pids, int count) {
	Atom clientList = XInternAtom(d, "_NET_CLIENT_LIST", False);
	Atom wmPid = XInternAtom(d, "_NET_WM_PID", False);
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
	Window found = 0;
	for (unsigned long i = 0; i < n && !found; i++) {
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
			if (pids[j] != 0 && pids[j] == pid) {
				found = w;
				break;
			}
		}
	}
	XFree(data);
	return found;
}

// reims_window_fullscreen reports whether _NET_WM_STATE contains
// _NET_WM_STATE_FULLSCREEN for the given window.
static int reims_window_fullscreen(Display *d, Window w) {
	Atom stateAtom = XInternAtom(d, "_NET_WM_STATE", False);
	Atom fsAtom = XInternAtom(d, "_NET_WM_STATE_FULLSCREEN", False);
	Atom actual = None;
	int fmt = 0;
	unsigned long n = 0, left = 0;
	unsigned char *data = NULL;
	if (XGetWindowProperty(d, w, stateAtom, 0, 0x7fffffff, False, XA_ATOM,
		&actual, &fmt, &n, &left, &data) != Success || !data) {
		if (data) XFree(data);
		return 0;
	}
	Atom *states = (Atom *)data;
	int full = 0;
	for (unsigned long i = 0; i < n; i++) {
		if (states[i] == fsAtom) {
			full = 1;
			break;
		}
	}
	XFree(data);
	return full;
}

// reims_toggle_pid_fullscreen toggles EWMH fullscreen on the matching window.
// Returns -1 when no window matches, otherwise the new fullscreen state (0/1).
static int reims_toggle_pid_fullscreen(Display *d, Window root, const uint32_t *pids, int count) {
	Window w = reims_find_pid_window(d, root, pids, count);
	if (w == 0) {
		return -1;
	}
	int was = reims_window_fullscreen(d, w);
	Atom stateAtom = XInternAtom(d, "_NET_WM_STATE", False);
	Atom fsAtom = XInternAtom(d, "_NET_WM_STATE_FULLSCREEN", False);
	XEvent ev;
	memset(&ev, 0, sizeof(ev));
	ev.xclient.type = ClientMessage;
	ev.xclient.window = w;
	ev.xclient.message_type = stateAtom;
	ev.xclient.format = 32;
	ev.xclient.data.l[0] = was ? 0 : 1; // _NET_WM_STATE_REMOVE / _NET_WM_STATE_ADD
	ev.xclient.data.l[1] = (long)fsAtom;
	ev.xclient.data.l[2] = 0;
	ev.xclient.data.l[3] = 1; // normal application window
	ev.xclient.data.l[4] = 0;
	XSendEvent(d, root, False, SubstructureRedirectMask | SubstructureNotifyMask, &ev);
	XFlush(d);
	return was ? 0 : 1;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// IsProcessTreeWindowFullscreen reports whether the X11 window owned by one of
// the supplied PIDs currently has EWMH fullscreen state set.
func IsProcessTreeWindowFullscreen(pids []uint32) bool {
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
	w := C.reims_find_pid_window(display, root, ptr, C.int(len(pids)))
	if w == 0 {
		return false
	}
	return C.reims_window_fullscreen(display, w) != 0
}

// ToggleProcessTreeWindowFullscreen switches EWMH fullscreen on the X11 window
// owned by one of the supplied PIDs and returns the new state.
func ToggleProcessTreeWindowFullscreen(pids []uint32) (bool, error) {
	if len(pids) == 0 {
		return false, fmt.Errorf("%w: no PIDs supplied", ErrDisplayWindowNotFound)
	}
	display := C.XOpenDisplay(nil)
	if display == nil {
		return false, fmt.Errorf("could not open X display for fullscreen toggle")
	}
	defer C.XCloseDisplay(display)
	root := C.XDefaultRootWindow(display)
	ptr := (*C.uint32_t)(unsafe.Pointer(&pids[0]))
	result := C.reims_toggle_pid_fullscreen(display, root, ptr, C.int(len(pids)))
	if result < 0 {
		return false, fmt.Errorf("%w for pids %v", ErrDisplayWindowNotFound, pids)
	}
	return result != 0, nil
}
