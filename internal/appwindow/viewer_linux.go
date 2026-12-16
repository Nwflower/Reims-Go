//go:build linux

package appwindow

/*
#cgo pkg-config: gtk+-3.0 cairo
#include <gtk/gtk.h>
#include <cairo/cairo.h>
#include <stdint.h>
#include <stdlib.h>

extern void reimsViewerCreateGo(uintptr_t id);
extern void reimsViewerDrawGo(GtkWidget *widget, cairo_t *cr, gpointer data);
extern gboolean reimsViewerIdleDrawGo(gpointer data);
extern void reimsViewerMotionGo(GtkWidget *widget, GdkEventMotion *event, gpointer data);
extern void reimsViewerButtonGo(GtkWidget *widget, GdkEventButton *event, gpointer data, int down);
extern void reimsViewerScrollGo(GtkWidget *widget, GdkEventScroll *event, gpointer data);
extern void reimsViewerKeyGo(GtkWidget *widget, GdkEventKey *event, gpointer data, int down);
extern void reimsViewerFocusGo(GtkWidget *widget, GdkEvent *event, gpointer data, int focused);
extern void reimsViewerDestroyGo(GtkWidget *widget, gpointer data);

static void reims_button_press(GtkWidget *w, GdkEventButton *e, gpointer d) { reimsViewerButtonGo(w, e, d, 1); }
static void reims_button_release(GtkWidget *w, GdkEventButton *e, gpointer d) { reimsViewerButtonGo(w, e, d, 0); }
static void reims_key_press(GtkWidget *w, GdkEventKey *e, gpointer d) { reimsViewerKeyGo(w, e, d, 1); }
static void reims_key_release(GtkWidget *w, GdkEventKey *e, gpointer d) { reimsViewerKeyGo(w, e, d, 0); }
static void reims_focus_in(GtkWidget *w, GdkEvent *e, gpointer d) { reimsViewerFocusGo(w, e, d, 1); }
static void reims_focus_out(GtkWidget *w, GdkEvent *e, gpointer d) { reimsViewerFocusGo(w, e, d, 0); }

static void reims_connect(uintptr_t id, GtkWidget *win, GtkWidget *area) {
	gpointer d = GUINT_TO_POINTER((guint)id);
	gtk_widget_add_events(area, GDK_POINTER_MOTION_MASK | GDK_BUTTON_PRESS_MASK |
		GDK_BUTTON_RELEASE_MASK | GDK_SCROLL_MASK | GDK_KEY_PRESS_MASK | GDK_KEY_RELEASE_MASK);
	gtk_widget_set_can_focus(area, TRUE);
	gtk_widget_grab_focus(area);
	g_signal_connect(area, "draw", G_CALLBACK(reimsViewerDrawGo), d);
	g_signal_connect(area, "motion-notify-event", G_CALLBACK(reimsViewerMotionGo), d);
	g_signal_connect(area, "button-press-event", G_CALLBACK(reims_button_press), d);
	g_signal_connect(area, "button-release-event", G_CALLBACK(reims_button_release), d);
	g_signal_connect(area, "scroll-event", G_CALLBACK(reimsViewerScrollGo), d);
	g_signal_connect(area, "key-press-event", G_CALLBACK(reims_key_press), d);
	g_signal_connect(area, "key-release-event", G_CALLBACK(reims_key_release), d);
	g_signal_connect(area, "focus-in-event", G_CALLBACK(reims_focus_in), d);
	g_signal_connect(area, "focus-out-event", G_CALLBACK(reims_focus_out), d);
	g_signal_connect(win, "destroy", G_CALLBACK(reimsViewerDestroyGo), d);
}

static gboolean reims_create_idle(gpointer data) {
	reimsViewerCreateGo((uintptr_t)GPOINTER_TO_UINT(data));
	return FALSE;
}

static void reims_queue_create(uintptr_t id) {
	g_idle_add((GSourceFunc)reims_create_idle, GUINT_TO_POINTER((guint)id));
}

static void reims_queue_redraw(uintptr_t id) {
	g_idle_add((GSourceFunc)reimsViewerIdleDrawGo, GUINT_TO_POINTER((guint)id));
}

static void reims_show_window(GtkWidget *win, const char *title, int width, int height) {
	gtk_window_set_title(GTK_WINDOW(win), title);
	gtk_window_set_default_size(GTK_WINDOW(win), width, height);
	gtk_widget_show_all(win);
	gtk_window_present(GTK_WINDOW(win));
}

static void reims_destroy_window(GtkWidget *win) {
	if (win != NULL) gtk_widget_destroy(win);
}

static int reims_window_fullscreen(GtkWidget *win) {
	if (win == NULL) return 0;
	GdkWindow *w = gtk_widget_get_window(win);
	if (w == NULL) return 0;
	return (gdk_window_get_state(w) & GDK_WINDOW_STATE_FULLSCREEN) ? 1 : 0;
}

// Returns the new fullscreen state after toggling.
static int reims_toggle_window_fullscreen(GtkWidget *win) {
	if (win == NULL) return -1;
	if (reims_window_fullscreen(win)) {
		gtk_window_unfullscreen(GTK_WINDOW(win));
		return 0;
	}
	gtk_window_fullscreen(GTK_WINDOW(win));
	return 1;
}

static uintptr_t reims_ptr_id(gpointer d) { return (uintptr_t)GPOINTER_TO_UINT(d); }
static GtkContainer* reims_as_container(GtkWidget *w) { return GTK_CONTAINER(w); }

static double reims_motion_x(GdkEventMotion *e) { return e ? e->x : 0; }
static double reims_motion_y(GdkEventMotion *e) { return e ? e->y : 0; }
static double reims_button_x(GdkEventButton *e) { return e ? e->x : 0; }
static double reims_button_y(GdkEventButton *e) { return e ? e->y : 0; }
static unsigned int reims_button_number(GdkEventButton *e) { return e ? e->button : 0; }
static double reims_scroll_y(GdkEventScroll *e) { return e ? e->delta_y : 0; }
static unsigned int reims_key_val(GdkEventKey *e) { return e ? e->keyval : 0; }
static int reims_widget_width(GtkWidget *w) { return w ? gtk_widget_get_allocated_width(w) : 0; }
static int reims_widget_height(GtkWidget *w) { return w ? gtk_widget_get_allocated_height(w) : 0; }
*/
import "C"

import (
	"context"
	"image"
	"image/color"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

type gtkViewer struct {
	id       uintptr
	opts     ViewerOptions
	window   *C.GtkWidget
	area     *C.GtkWidget
	mu       sync.Mutex
	frame    ViewerFrame
	dispX    float64
	dispY    float64
	dispW    float64
	dispH    float64
	done     chan struct{}
	doneOnce sync.Once
}

var (
	gtkViewersMu sync.RWMutex
	gtkViewers   = map[uintptr]*gtkViewer{}
	gtkViewerSeq atomic.Uint64
)

func viewerByID(id uintptr) *gtkViewer {
	gtkViewersMu.RLock()
	defer gtkViewersMu.RUnlock()
	return gtkViewers[id]
}

// ToggleViewerFullscreen switches fullscreen on the GTK viewer window whose
// title matches name. When no title matches but exactly one viewer exists we
// use it, since a renamed VM window still has a single unambiguous viewer.
func ToggleViewerFullscreen(name string) (bool, bool, error) {
	gtkViewersMu.RLock()
	var target *gtkViewer
	for _, v := range gtkViewers {
		if v.opts.Title == name {
			target = v
			break
		}
	}
	if target == nil && len(gtkViewers) == 1 {
		for _, v := range gtkViewers {
			target = v
		}
	}
	gtkViewersMu.RUnlock()
	if target == nil {
		return false, false, nil
	}
	target.mu.Lock()
	win := target.window
	target.mu.Unlock()
	if win == nil {
		return false, true, nil
	}
	state := C.reims_toggle_window_fullscreen(win)
	if state < 0 {
		return false, true, nil
	}
	return state != 0, true, nil
}

func (v *gtkViewer) closeDone() {
	v.doneOnce.Do(func() { close(v.done) })
}

// RunViewer hosts an app-window session in a GTK window. All GTK calls are
// marshalled onto Wails' existing GTK main loop with g_idle_add; this function
// itself blocks until the window closes or ctx is cancelled.
func RunViewer(ctx context.Context, opts ViewerOptions) error {
	id := uintptr(gtkViewerSeq.Add(1))
	v := &gtkViewer{
		id:    id,
		opts:  opts,
		frame: opts.Initial,
		done:  make(chan struct{}),
	}
	gtkViewersMu.Lock()
	gtkViewers[id] = v
	gtkViewersMu.Unlock()
	defer func() {
		gtkViewersMu.Lock()
		delete(gtkViewers, id)
		gtkViewersMu.Unlock()
	}()

	C.reims_queue_create(C.uintptr_t(id))

	go func() {
		ticker := time.NewTicker(125 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-v.done:
				return
			case <-ticker.C:
				frame, err := opts.Frame(ctx)
				if err != nil || frame.Image == nil {
					continue
				}
				v.mu.Lock()
				v.frame = frame
				v.mu.Unlock()
				C.reims_queue_redraw(C.uintptr_t(id))
			}
		}
	}()

	go func() {
		<-ctx.Done()
		v.mu.Lock()
		win := v.window
		v.mu.Unlock()
		if win != nil {
			C.reims_destroy_window(win)
		} else {
			v.closeDone()
		}
	}()

	<-v.done
	return nil
}

//export reimsViewerCreateGo
func reimsViewerCreateGo(id C.uintptr_t) {
	if id == 0 {
		return
	}
	v := viewerByID(uintptr(id))
	if v == nil {
		return
	}
	v.mu.Lock()
	if v.window != nil {
		v.mu.Unlock()
		return
	}
	title := C.CString(v.opts.Title)
	defer C.free(unsafe.Pointer(title))
	win := C.gtk_window_new(C.GTK_WINDOW_TOPLEVEL)
	area := C.gtk_drawing_area_new()
	C.gtk_container_add(C.reims_as_container(win), area)
	C.reims_connect(C.uintptr_t(v.id), win, area)
	v.window, v.area = win, area
	v.mu.Unlock()
	C.reims_show_window(win, title, 960, 640)
}

//export reimsViewerDestroyGo
func reimsViewerDestroyGo(widget *C.GtkWidget, data C.gpointer) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	v.mu.Lock()
	v.window = nil
	v.area = nil
	v.mu.Unlock()
	emitInput(v, ViewerClose, 0, 0, 0, 0, 0, false)
	v.closeDone()
}

//export reimsViewerIdleDrawGo
func reimsViewerIdleDrawGo(data C.gpointer) C.gboolean {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil || v.area == nil {
		return C.FALSE
	}
	C.gtk_widget_queue_draw(v.area)
	return C.FALSE
}

//export reimsViewerDrawGo
func reimsViewerDrawGo(widget *C.GtkWidget, cr *C.cairo_t, data C.gpointer) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	v.mu.Lock()
	img := v.frame.Image
	v.mu.Unlock()
	if img == nil {
		return
	}
	bounds := img.Bounds()
	iw, ih := bounds.Dx(), bounds.Dy()
	if iw <= 0 || ih <= 0 {
		return
	}
	ww := C.reims_widget_width(widget)
	wh := C.reims_widget_height(widget)
	if ww <= 0 || wh <= 0 {
		return
	}
	surface := C.cairo_image_surface_create(C.CAIRO_FORMAT_ARGB32, C.int(iw), C.int(ih))
	defer C.cairo_surface_destroy(surface)
	ptr := C.cairo_image_surface_get_data(surface)
	if ptr == nil {
		return
	}
	dataBytes := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), iw*ih*4)
	if rgba, ok := img.(*image.RGBA); ok {
		for y := 0; y < ih; y++ {
			src := rgba.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			dst := y * iw * 4
			for x := 0; x < iw; x++ {
				s := src + x*4
				d := dst + x*4
				dataBytes[d] = rgba.Pix[s+2]
				dataBytes[d+1] = rgba.Pix[s+1]
				dataBytes[d+2] = rgba.Pix[s]
				dataBytes[d+3] = rgba.Pix[s+3]
			}
		}
	} else {
		for y := 0; y < ih; y++ {
			for x := 0; x < iw; x++ {
				r, g, b, a := color.RGBAModel.Convert(img.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.RGBA).RGBA()
				d := (y*iw + x) * 4
				dataBytes[d] = byte(b >> 8)
				dataBytes[d+1] = byte(g >> 8)
				dataBytes[d+2] = byte(r >> 8)
				dataBytes[d+3] = byte(a >> 8)
			}
		}
	}
	C.cairo_surface_mark_dirty(surface)

	scale := float64(ww) / float64(iw)
	if sh := float64(wh) / float64(ih); sh < scale {
		scale = sh
	}
	dw, dh := float64(iw)*scale, float64(ih)*scale
	dx, dy := (float64(ww)-dw)/2, (float64(wh)-dh)/2
	v.mu.Lock()
	v.dispX, v.dispY, v.dispW, v.dispH = dx, dy, dw, dh
	v.mu.Unlock()

	C.cairo_set_source_rgb(cr, 0, 0, 0)
	C.cairo_paint(cr)
	C.cairo_save(cr)
	C.cairo_translate(cr, C.double(dx), C.double(dy))
	C.cairo_scale(cr, C.double(scale), C.double(scale))
	C.cairo_set_source_surface(cr, surface, 0, 0)
	C.cairo_paint(cr)
	C.cairo_restore(cr)
}

func viewerPoint(v *gtkViewer, x, y float64) (int, int, int, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.dispW <= 0 || v.dispH <= 0 || v.frame.Image == nil {
		return 0, 0, 0, 0
	}
	b := v.frame.Image.Bounds()
	ix := int((x - v.dispX) * float64(b.Dx()) / v.dispW)
	iy := int((y - v.dispY) * float64(b.Dy()) / v.dispH)
	if ix < 0 {
		ix = 0
	}
	if iy < 0 {
		iy = 0
	}
	if ix >= b.Dx() {
		ix = b.Dx() - 1
	}
	if iy >= b.Dy() {
		iy = b.Dy() - 1
	}
	return ix, iy, b.Dx(), b.Dy()
}

func emitInput(v *gtkViewer, kind ViewerEventKind, x, y, button, delta int, vk uint32, down bool) {
	v.mu.Lock()
	tag := v.frame.Tag
	v.mu.Unlock()
	if v.opts.Input == nil {
		return
	}
	v.opts.Input(ViewerEvent{
		Kind: kind, FrameTag: tag, X: x, Y: y,
		Button: button, Delta: delta, VirtualKey: vk, Down: down,
	})
}

//export reimsViewerMotionGo
func reimsViewerMotionGo(widget *C.GtkWidget, event *C.GdkEventMotion, data C.gpointer) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	x, y, w, h := viewerPoint(v, float64(C.reims_motion_x(event)), float64(C.reims_motion_y(event)))
	emitInput(v, ViewerMouseMove, x, y, 0, 0, 0, false)
	_ = w
	_ = h
}

//export reimsViewerButtonGo
func reimsViewerButtonGo(widget *C.GtkWidget, event *C.GdkEventButton, data C.gpointer, down C.int) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	x, y, _, _ := viewerPoint(v, float64(C.reims_button_x(event)), float64(C.reims_button_y(event)))
	button := int(C.reims_button_number(event)) - 1
	if button < 0 || button > 2 {
		button = 0
	}
	emitInput(v, ViewerMouseButton, x, y, button, 0, 0, down != 0)
}

//export reimsViewerScrollGo
func reimsViewerScrollGo(widget *C.GtkWidget, event *C.GdkEventScroll, data C.gpointer) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	delta := int(C.reims_scroll_y(event) * 120)
	if delta == 0 {
		return
	}
	emitInput(v, ViewerMouseWheel, 0, 0, 0, delta, 0, true)
}

//export reimsViewerFocusGo
func reimsViewerFocusGo(widget *C.GtkWidget, event *C.GdkEvent, data C.gpointer, focused C.int) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	kind := ViewerFocus
	if focused == 0 {
		// Closing is handled by the destroy signal; focus loss only releases input.
		kind = ViewerFocus
	}
	emitInput(v, kind, 0, 0, 0, 0, 0, focused != 0)
}

//export reimsViewerKeyGo
func reimsViewerKeyGo(widget *C.GtkWidget, event *C.GdkEventKey, data C.gpointer, down C.int) {
	v := viewerByID(uintptr(C.reims_ptr_id(data)))
	if v == nil {
		return
	}
	vk := gdkKeyToVK(uint32(C.reims_key_val(event)))
	if vk == 0 {
		return
	}
	emitInput(v, ViewerKey, 0, 0, 0, 0, vk, down != 0)
}

func gdkKeyToVK(key uint32) uint32 {
	switch {
	case key >= 'a' && key <= 'z':
		return key - 'a' + 0x41
	case key >= 'A' && key <= 'Z':
		return key
	case key >= '0' && key <= '9':
		return key
	}
	switch key {
	case 0x20:
		return 0x20
	case 0xff08:
		return 0x08
	case 0xff09:
		return 0x09
	case 0xff0d:
		return 0x0d
	case 0xff1b:
		return 0x1b
	case 0xffff:
		return 0x2e
	case 0xff50:
		return 0x24
	case 0xff51:
		return 0x25
	case 0xff52:
		return 0x26
	case 0xff53:
		return 0x27
	case 0xff54:
		return 0x28
	case 0xff55:
		return 0x21
	case 0xff56:
		return 0x22
	case 0xff57:
		return 0x23
	case 0xffe1, 0xffe2:
		return 0x10
	case 0xffe3, 0xffe4:
		return 0x11
	case 0xffe9, 0xffea:
		return 0x12
	case 0xffeb, 0xffec:
		return 0x5b
	}
	if key >= 0xffbe && key <= 0xffc9 {
		return 0x70 + key - 0xffbe
	}
	return 0
}

