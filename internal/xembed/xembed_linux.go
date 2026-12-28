//go:build linux

// Package xembed reparents a VM's own X11 window (reims-vgpu's SDL window) into
// the app window, so the guest display is rendered live inside the app's
// preview area instead of being relayed as captured frames.
//
// The host must be an X11 (or XWayland) session: the app window is an X11
// client, and the VM's window is opened through SDL's x11 driver. The
// embedded window is a child of the app's toplevel window, so it is always
// painted above the webview; callers keep the page's own controls outside the
// embedded rectangle.
package xembed

/*
#cgo pkg-config: x11
#include <X11/Xlib.h>
#include <X11/Xatom.h>
#include <X11/Xutil.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int xembed_err_handler(Display *d, XErrorEvent *e) {
	(void)d; (void)e;
	return 0;
}

static void xembed_install_handler(void) {
	XSetErrorHandler(xembed_err_handler);
}

static int xembed_pid_of(Display *d, Window w, unsigned long *out) {
	Atom a = XInternAtom(d, "_NET_WM_PID", False);
	Atom type; int fmt; unsigned long n, after; unsigned char *data = NULL;
	int ok = 0;
	if (XGetWindowProperty(d, w, a, 0, 1, False, XA_CARDINAL, &type, &fmt, &n, &after, &data) == Success && data) {
		if (n >= 1 && fmt == 32) { *out = *(unsigned long *)data; ok = 1; }
		XFree(data);
	}
	return ok;
}

static int xembed_class_has(Display *d, Window w, const char *needle) {
	XClassHint h;
	int ok = 0;
	if (XGetClassHint(d, w, &h)) {
		if (h.res_name && strstr(h.res_name, needle)) ok = 1;
		if (h.res_class && strstr(h.res_class, needle)) ok = 1;
		if (h.res_name) XFree(h.res_name);
		if (h.res_class) XFree(h.res_class);
	}
	return ok;
}

static Window xembed_find_pid_rec(Display *d, Window w, unsigned long pid, int depth, const char *cls, int min_width) {
	unsigned long p = 0;
	if (xembed_pid_of(d, w, &p) && p == pid && (!cls || xembed_class_has(d, w, cls))) {
		if (min_width > 0) {
			XWindowAttributes wa;
			if (XGetWindowAttributes(d, w, &wa) && wa.width >= min_width && wa.map_state == IsViewable) return w;
		} else {
			return w;
		}
	}
	if (depth <= 0) return 0;
	Window root, parent, *kids = NULL; unsigned int n = 0;
	Window found = 0;
	if (XQueryTree(d, w, &root, &parent, &kids, &n)) {
		for (unsigned int i = 0; i < n && !found; i++)
			found = xembed_find_pid_rec(d, kids[i], pid, depth - 1, cls, min_width);
		if (kids) XFree(kids);
	}
	return found;
}

static Window xembed_find_pid(Display *d, unsigned long pid, const char *cls, int depth, int min_width) {
	return xembed_find_pid_rec(d, DefaultRootWindow(d), pid, depth, cls, min_width);
}

static Window xembed_create_container(Display *d, Window parent, int x, int y, int w, int h) {
	XSetWindowAttributes a;
	a.override_redirect = True;
	a.background_pixel = 0;
	return XCreateWindow(d, parent, x, y, (unsigned int)w, (unsigned int)h, 0,
		CopyFromParent, InputOutput, CopyFromParent,
		CWOverrideRedirect | CWBackPixel, &a);
}

static void xembed_set_override(Display *d, Window w, int on) {
	XSetWindowAttributes a;
	a.override_redirect = on ? True : False;
	XChangeWindowAttributes(d, w, CWOverrideRedirect, &a);
}

static void xembed_reparent(Display *d, Window child, Window parent, int x, int y) {
	XReparentWindow(d, child, parent, x, y);
}

static void xembed_move_resize(Display *d, Window w, int x, int y, int ww, int hh) {
	XMoveResizeWindow(d, w, x, y, (unsigned int)ww, (unsigned int)hh);
}

static void xembed_map(Display *d, Window w) { XMapWindow(d, w); }
static void xembed_unmap(Display *d, Window w) { XUnmapWindow(d, w); }
static void xembed_destroy(Display *d, Window w) { XDestroyWindow(d, w); }
static void xembed_flush(Display *d) { XFlush(d); }
static void xembed_sync(Display *d) { XSync(d, False); }
static void xembed_sleep_us(unsigned int us) { usleep(us); }

static void xembed_screen_pos(Display *d, Window w, int *x, int *y) {
	Window child; int rx = 0, ry = 0;
	if (!XTranslateCoordinates(d, w, DefaultRootWindow(d), 0, 0, &rx, &ry, &child)) { rx = 0; ry = 0; }
	*x = rx; *y = ry;
}

static int xembed_geometry(Display *d, Window w, unsigned int *ww, unsigned int *hh) {
	Window root; int x = 0, y = 0; unsigned int bw = 0, depth = 0;
	if (!XGetGeometry(d, w, &root, &x, &y, ww, hh, &bw, &depth)) return 0;
	return 1;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
)

var (
	mu     sync.Mutex
	dpy    *C.Display
	cont   C.Window // container child of the app window that holds the VM window
	child  C.Window // the VM's own window
	parent C.Window // the app's toplevel window
)

// Available reports whether an X11 display is reachable from this process.
func Available() bool {
	mu.Lock()
	defer mu.Unlock()
	return ensureDisplayLocked() == nil
}

func ensureDisplayLocked() error {
	if dpy != nil {
		return nil
	}
	d := C.XOpenDisplay(nil)
	if d == nil {
		return errors.New("xembed: no X11 display")
	}
	C.xembed_install_handler()
	dpy = d
	return nil
}

// FindAppWindow returns the app's own toplevel X11 window: the largest
// viewable window owned by this process.
func FindAppWindow() (uint64, error) {
	mu.Lock()
	defer mu.Unlock()
	if err := ensureDisplayLocked(); err != nil {
		return 0, err
	}
	w := C.xembed_find_pid(dpy, C.ulong(C.getpid()), nil, 3, 400)
	if w == 0 {
		return 0, errors.New("xembed: app window not found")
	}
	return uint64(w), nil
}

// FindVMWindow returns the display window of the given QEMU process, if it is
// an X11 window. macOS guests open a reims-vgpu SDL window (SDL_VIDEO_DRIVER=x11);
// Linux and Windows guests open QEMU's GTK display window (GDK_BACKEND=x11,
// WM_CLASS "qemu"). Both are reparented the same way. We match the largest
// viewable window owned by the QEMU PID (min_width 200 skips QEMU's tiny
// 10x10 helper window).
func FindVMWindow(qemuPID int) (uint64, error) {
	mu.Lock()
	defer mu.Unlock()
	if err := ensureDisplayLocked(); err != nil {
		return 0, err
	}
	w := C.xembed_find_pid(dpy, C.ulong(qemuPID), nil, 3, 200)
	if w == 0 {
		return 0, fmt.Errorf("xembed: no X11 window for pid %d", qemuPID)
	}
	return uint64(w), nil
}

// Embed reparents childXID into a container child of appXID at the given
// rectangle (in app-window pixels). A previous embedding is detached first.
func Embed(childXID, appXID uint64, x, y, w, h int) error {
	mu.Lock()
	defer mu.Unlock()
	if err := ensureDisplayLocked(); err != nil {
		return err
	}
	if child != 0 {
		detachLocked()
	}
	if w < 1 || h < 1 {
		return errors.New("xembed: empty rectangle")
	}
	container := C.xembed_create_container(dpy, C.Window(appXID), C.int(x), C.int(y), C.int(w), C.int(h))
	if container == 0 {
		return errors.New("xembed: could not create container window")
	}
	cont, parent, child = container, C.Window(appXID), C.Window(childXID)
	C.xembed_map(dpy, container)
	C.xembed_flush(dpy)

	// Take the VM window away from the window manager before reparenting, or
	// the WM re-adopts it into a frame of its own.
	C.xembed_set_override(dpy, C.Window(childXID), 1)
	C.xembed_unmap(dpy, C.Window(childXID))
	C.xembed_flush(dpy)
	C.xembed_sleep_us(150000)
	C.xembed_reparent(dpy, C.Window(childXID), container, 0, 0)
	C.xembed_move_resize(dpy, C.Window(childXID), 0, 0, C.int(w), C.int(h))
	C.xembed_map(dpy, C.Window(childXID))
	C.xembed_sync(dpy)
	return nil
}

// Move updates the embedded rectangle (container and VM window).
func Move(x, y, w, h int) error {
	mu.Lock()
	defer mu.Unlock()
	if cont == 0 || child == 0 {
		return errors.New("xembed: nothing embedded")
	}
	C.xembed_move_resize(dpy, cont, C.int(x), C.int(y), C.int(w), C.int(h))
	C.xembed_move_resize(dpy, child, 0, 0, C.int(w), C.int(h))
	C.xembed_sync(dpy)
	return nil
}

// Detach hands the VM window back to the window manager as a normal toplevel.
func Detach() error {
	mu.Lock()
	defer mu.Unlock()
	if dpy == nil {
		return nil
	}
	if child == 0 {
		return nil
	}
	detachLocked()
	return nil
}

func detachLocked() {
	// Put it back where it currently is on screen so it does not jump.
	var sx, sy C.int
	C.xembed_screen_pos(dpy, child, &sx, &sy)
	var ww, hh C.uint
	if C.xembed_geometry(dpy, child, &ww, &hh) == 0 {
		ww, hh = 960, 600
	}
	C.xembed_set_override(dpy, child, 0)
	C.xembed_unmap(dpy, child)
	C.xembed_reparent(dpy, child, C.XDefaultRootWindow(dpy), sx, sy)
	C.xembed_move_resize(dpy, child, sx, sy, C.int(ww), C.int(hh))
	C.xembed_map(dpy, child)
	C.xembed_sync(dpy)
	if cont != 0 {
		C.xembed_destroy(dpy, cont)
	}
	cont, child, parent = 0, 0, 0
}
