//go:build (linux || freebsd || openbsd) && !nox11
// +build linux freebsd openbsd
// +build !nox11

package app

/*
#cgo freebsd openbsd CFLAGS: -I/usr/X11R6/include -I/usr/local/include
#cgo freebsd openbsd LDFLAGS: -L/usr/X11R6/lib -L/usr/local/lib
#cgo freebsd openbsd LDFLAGS: -lX11 -lxkbcommon -lxkbcommon-x11 -lX11-xcb -lXcursor -lXfixes
#cgo linux pkg-config: x11 xkbcommon xkbcommon-x11 x11-xcb xcursor xfixes

#include <stdlib.h>
#include <locale.h>
#include <X11/Xlib.h>
#include <X11/Xatom.h>
#include <X11/Xutil.h>
#include <X11/Xproto.h>
#include <X11/Xresource.h>
#include <X11/XKBlib.h>
#include <X11/Xlib-xcb.h>
#include <X11/extensions/Xfixes.h>
#include <X11/Xcursor/Xcursor.h>
#include <xkbcommon/xkbcommon-x11.h>

static XErrorHandler gio_x11_prev_error_handler;

static int gio_x11_on_error(Display *dpy, XErrorEvent *err) {
	if (err->error_code == BadMatch && err->request_code == X_SetInputFocus) {
		return 0;
	}
	if (gio_x11_prev_error_handler != NULL) {
		return gio_x11_prev_error_handler(dpy, err);
	}
	return 0;
}

static void gio_x11_install_error_handler(void) {
	gio_x11_prev_error_handler = XSetErrorHandler(gio_x11_on_error);
}

*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nanorele/gio/f32"
	"github.com/nanorele/gio/io/event"
	"github.com/nanorele/gio/io/key"
	"github.com/nanorele/gio/io/pointer"
	"github.com/nanorele/gio/io/system"
	"github.com/nanorele/gio/io/transfer"
	"github.com/nanorele/gio/op"
	"github.com/nanorele/gio/unit"

	syscall "golang.org/x/sys/unix"

	"github.com/nanorele/gio/app/internal/xkb"
)

const (
	_NET_WM_STATE_REMOVE = 0
	_NET_WM_STATE_ADD    = 1
)

type x11Window struct {
	w            *callbacks
	x            *C.Display
	xkb          *xkb.Context
	xkbEventBase C.int
	xw           C.Window
	xfocus       C.Window

	atoms struct {
		utf8string C.Atom

		plaintext C.Atom

		targets C.Atom

		clipboard C.Atom

		primary C.Atom

		clipboardContent C.Atom

		evDelWindow C.Atom

		atom C.Atom

		gtk_text_buffer_contents C.Atom

		wmName C.Atom

		wmState C.Atom

		wmStateFullscreen C.Atom

		wmActiveWindow C.Atom

		wmStateMaximizedHorz C.Atom

		wmStateMaximizedVert C.Atom

		wmStateHidden C.Atom

		wmMoveResize C.Atom

		motifHints C.Atom

		incr C.Atom

		uriList C.Atom

		xdndAware      C.Atom
		xdndEnter      C.Atom
		xdndPosition   C.Atom
		xdndStatus     C.Atom
		xdndLeave      C.Atom
		xdndDrop       C.Atom
		xdndFinished   C.Atom
		xdndSelection  C.Atom
		xdndTypeList   C.Atom
		xdndActionCopy C.Atom
		xdndData       C.Atom
	}

	edge       int
	edgeCursor bool

	incr struct {
		active bool
		data   []byte
	}

	dnd struct {
		source  C.Window
		version C.long
		files   bool
		pos     f32.Point
	}
	metric unit.Metric
	notify struct {
		read, write int
	}

	animating bool

	pointerBtns pointer.Buttons

	clipboard struct {
		content []byte
		reading time.Time
	}
	cursor pointer.Cursor
	config Config

	wakeups chan struct{}
	handler x11EventHandler
	buf     [100]byte
}

var (
	newX11EGLContext    func(w *x11Window) (context, error)
	newX11VulkanContext func(w *x11Window) (context, error)
)

const vulkanBuggy = true

func (w *x11Window) NewContext() (context, error) {
	var firstErr error
	if f := newX11VulkanContext; f != nil && !vulkanBuggy {
		c, err := f(w)
		if err == nil {
			return c, nil
		}
		firstErr = err
	}
	if f := newX11EGLContext; f != nil {
		c, err := f(w)
		if err == nil {
			return c, nil
		}
		firstErr = err
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, errors.New("x11: no available GPU backends")
}

func (w *x11Window) SetAnimating(anim bool) {
	w.animating = anim
}

const clipboardReadTimeout = 2 * time.Second

func (w *x11Window) ReadClipboard() {
	if r := w.clipboard.reading; !r.IsZero() && time.Since(r) < clipboardReadTimeout {
		return
	}
	w.clipboard.reading = time.Now()
	C.XDeleteProperty(w.x, w.xw, w.atoms.clipboardContent)
	C.XConvertSelection(w.x, w.atoms.clipboard, w.atoms.utf8string, w.atoms.clipboardContent, w.xw, C.CurrentTime)
}

func (w *x11Window) WriteClipboard(mime string, s []byte) {
	w.clipboard.content = s
	C.XSetSelectionOwner(w.x, w.atoms.clipboard, w.xw, C.CurrentTime)
	C.XSetSelectionOwner(w.x, w.atoms.primary, w.xw, C.CurrentTime)
}

func (w *x11Window) Configure(options []Option) {
	var shints C.XSizeHints
	prev := w.config
	cnf := w.config
	cnf.apply(w.metric, options)

	switch cnf.Mode {
	case Fullscreen:
		switch prev.Mode {
		case Fullscreen:
		case Minimized:
			w.raise()
			fallthrough
		default:
			w.config.Mode = Fullscreen
			w.sendWMStateEvent(_NET_WM_STATE_ADD, w.atoms.wmStateFullscreen, 0)
		}
	case Minimized:
		switch prev.Mode {
		case Minimized, Fullscreen:
		default:
			w.config.Mode = Minimized
			screen := C.XDefaultScreen(w.x)
			C.XIconifyWindow(w.x, w.xw, screen)
		}
	case Maximized:
		switch prev.Mode {
		case Fullscreen:
		case Minimized:
			w.raise()
			fallthrough
		default:
			w.config.Mode = Maximized
			w.sendWMStateEvent(_NET_WM_STATE_ADD, w.atoms.wmStateMaximizedHorz, w.atoms.wmStateMaximizedVert)
			w.setTitle(prev, cnf)
		}
	case Windowed:
		switch prev.Mode {
		case Fullscreen:
			w.config.Mode = Windowed
			w.sendWMStateEvent(_NET_WM_STATE_REMOVE, w.atoms.wmStateFullscreen, 0)
			C.XResizeWindow(w.x, w.xw, C.uint(cnf.Size.X), C.uint(cnf.Size.Y))
		case Minimized:
			w.config.Mode = Windowed
			w.raise()
		case Maximized:
			w.config.Mode = Windowed
			w.sendWMStateEvent(_NET_WM_STATE_REMOVE, w.atoms.wmStateMaximizedHorz, w.atoms.wmStateMaximizedVert)
		}
		w.setTitle(prev, cnf)
		if prev.Size != cnf.Size {
			w.config.Size = cnf.Size
			C.XResizeWindow(w.x, w.xw, C.uint(cnf.Size.X), C.uint(cnf.Size.Y))
		}
	}
	if prev.MinSize != cnf.MinSize || prev.MaxSize != cnf.MaxSize {
		w.config.MinSize = cnf.MinSize
		w.config.MaxSize = cnf.MaxSize
		if cnf.MinSize != (image.Point{}) {
			shints.min_width = C.int(cnf.MinSize.X)
			shints.min_height = C.int(cnf.MinSize.Y)
			shints.flags |= C.PMinSize
		}
		if cnf.MaxSize != (image.Point{}) {
			shints.max_width = C.int(cnf.MaxSize.X)
			shints.max_height = C.int(cnf.MaxSize.Y)
			shints.flags |= C.PMaxSize
		}
		C.XSetWMNormalHints(w.x, w.xw, &shints)
	}
	if cnf.Decorated != prev.Decorated {
		w.config.Decorated = cnf.Decorated
		w.setDecorated(cnf.Decorated)
	}
	w.ProcessEvent(ConfigEvent{Config: w.config})
}

func (w *x11Window) setTitle(prev, cnf Config) {
	if prev.Title != cnf.Title {
		title := cnf.Title
		ctitle := C.CString(title)
		defer C.free(unsafe.Pointer(ctitle))
		C.XStoreName(w.x, w.xw, ctitle)

		C.XSetTextProperty(w.x, w.xw,
			&C.XTextProperty{
				value:    (*C.uchar)(unsafe.Pointer(ctitle)),
				encoding: w.atoms.utf8string,
				format:   8,
				nitems:   C.ulong(len(title)),
			},
			w.atoms.wmName)
	}
}

func (w *x11Window) setDecorated(decorated bool) {
	var hints [5]C.long
	hints[0] = 2
	if decorated {
		hints[2] = 1
	}
	C.XChangeProperty(w.x, w.xw, w.atoms.motifHints, w.atoms.motifHints,
		32, C.PropModeReplace,
		(*C.uchar)(unsafe.Pointer(&hints)), C.int(len(hints)),
	)
}

func (w *x11Window) Perform(acts system.Action) {
	walkActions(acts, func(a system.Action) {
		switch a {
		case system.ActionCenter:
			w.center()
		case system.ActionRaise:
			w.raise()
		case system.ActionMove:
			if w.pointerBtns&pointer.ButtonPrimary == 0 || w.config.Mode == Fullscreen {
				return
			}
			var root, child C.Window
			var rx, ry, wx, wy C.int
			var mask C.uint
			if C.XQueryPointer(w.x, w.xw, &root, &child, &rx, &ry, &wx, &wy, &mask) == C.False {
				return
			}
			w.moveResize(rx, ry, x11MoveResizeMove)
		}
	})
	if acts&system.ActionClose != 0 {
		w.close()
	}
}

const (
	x11MoveResizeTopLeft     = 0
	x11MoveResizeTop         = 1
	x11MoveResizeTopRight    = 2
	x11MoveResizeRight       = 3
	x11MoveResizeBottomRight = 4
	x11MoveResizeBottom      = 5
	x11MoveResizeBottomLeft  = 6
	x11MoveResizeLeft        = 7
	x11MoveResizeMove        = 8
)

func (w *x11Window) moveResize(rootX, rootY C.int, direction int) {
	C.XUngrabPointer(w.x, C.CurrentTime)
	var xev C.XEvent
	ev := (*C.XClientMessageEvent)(unsafe.Pointer(&xev))
	*ev = C.XClientMessageEvent{
		_type:        C.ClientMessage,
		display:      w.x,
		window:       w.xw,
		message_type: w.atoms.wmMoveResize,
		format:       32,
	}
	data := (*[5]C.long)(unsafe.Pointer(&ev.data))
	data[0] = C.long(rootX)
	data[1] = C.long(rootY)
	data[2] = C.long(direction)
	data[3] = 1
	data[4] = 1
	C.XSendEvent(
		w.x,
		C.XDefaultRootWindow(w.x),
		C.False,
		C.SubstructureNotifyMask|C.SubstructureRedirectMask,
		&xev,
	)
	C.XFlush(w.x)
	w.pointerBtns = 0
	w.ProcessEvent(pointer.Event{Kind: pointer.Cancel})
}

func (w *x11Window) resizeEdge(x, y int) (int, pointer.Cursor) {
	if w.config.Mode != Windowed || w.config.Decorated {
		return -1, pointer.CursorDefault
	}
	if max := w.config.MaxSize; max != (image.Point{}) && max == w.config.MinSize {
		return -1, pointer.CursorDefault
	}
	border := w.metric.Dp(4)
	if border < 3 {
		border = 3
	}
	size := w.config.Size
	north := y < border
	south := y >= size.Y-border
	west := x < border
	east := x >= size.X-border
	switch {
	case north && west:
		return x11MoveResizeTopLeft, pointer.CursorNorthWestResize
	case north && east:
		return x11MoveResizeTopRight, pointer.CursorNorthEastResize
	case south && west:
		return x11MoveResizeBottomLeft, pointer.CursorSouthWestResize
	case south && east:
		return x11MoveResizeBottomRight, pointer.CursorSouthEastResize
	case north:
		return x11MoveResizeTop, pointer.CursorNorthResize
	case south:
		return x11MoveResizeBottom, pointer.CursorSouthResize
	case west:
		return x11MoveResizeLeft, pointer.CursorWestResize
	case east:
		return x11MoveResizeRight, pointer.CursorEastResize
	}
	return -1, pointer.CursorDefault
}

func (w *x11Window) updateEdgeCursor(x, y int) {
	edge, cursor := w.resizeEdge(x, y)
	if w.pointerBtns != 0 {
		edge = -1
	}
	if edge < 0 {
		if w.edgeCursor {
			w.edgeCursor = false
			w.SetCursor(w.cursor)
		}
		return
	}
	if w.edgeCursor && w.edge == edge {
		return
	}
	w.edge = edge
	w.edgeCursor = true
	cname := C.CString(xCursor[cursor])
	defer C.free(unsafe.Pointer(cname))
	if c := C.XcursorLibraryLoadCursor(w.x, cname); c != 0 {
		C.XDefineCursor(w.x, w.xw, c)
	}
}

func (w *x11Window) readWMState() {
	var (
		actualType   C.Atom
		actualFormat C.int
		nitems       C.ulong
		bytesAfter   C.ulong
		prop         *C.uchar
	)
	if C.XGetWindowProperty(w.x, w.xw, w.atoms.wmState, 0, 1024, C.False, w.atoms.atom,
		&actualType, &actualFormat, &nitems, &bytesAfter, &prop) != C.Success {
		return
	}
	var horz, vert, full, hidden bool
	if prop != nil {
		if actualFormat == 32 {
			for _, a := range unsafe.Slice((*C.Atom)(unsafe.Pointer(prop)), int(nitems)) {
				switch a {
				case w.atoms.wmStateMaximizedHorz:
					horz = true
				case w.atoms.wmStateMaximizedVert:
					vert = true
				case w.atoms.wmStateFullscreen:
					full = true
				case w.atoms.wmStateHidden:
					hidden = true
				}
			}
		}
		C.XFree(unsafe.Pointer(prop))
	}
	mode := Windowed
	switch {
	case hidden:
		mode = Minimized
	case full:
		mode = Fullscreen
	case horz && vert:
		mode = Maximized
	}
	if mode != w.config.Mode {
		w.config.Mode = mode
		w.ProcessEvent(ConfigEvent{Config: w.config})
	}
}

func (w *x11Window) sendXdnd(target C.Window, msg C.Atom, d1, d2, d3, d4 C.long) {
	var xev C.XEvent
	ev := (*C.XClientMessageEvent)(unsafe.Pointer(&xev))
	*ev = C.XClientMessageEvent{
		_type:        C.ClientMessage,
		display:      w.x,
		window:       target,
		message_type: msg,
		format:       32,
	}
	data := (*[5]C.long)(unsafe.Pointer(&ev.data))
	data[0] = C.long(w.xw)
	data[1] = d1
	data[2] = d2
	data[3] = d3
	data[4] = d4
	C.XSendEvent(w.x, target, C.False, C.NoEventMask, &xev)
	C.XFlush(w.x)
}

func (w *x11Window) xdndHasFiles(source C.Window, data *[5]C.long) bool {
	if data[1]&1 == 0 {
		for _, t := range data[2:5] {
			if C.Atom(t) == w.atoms.uriList {
				return true
			}
		}
		return false
	}
	var (
		actualType   C.Atom
		actualFormat C.int
		nitems       C.ulong
		bytesAfter   C.ulong
		prop         *C.uchar
	)
	if C.XGetWindowProperty(w.x, source, w.atoms.xdndTypeList, 0, 1024, C.False, w.atoms.atom,
		&actualType, &actualFormat, &nitems, &bytesAfter, &prop) != C.Success || prop == nil {
		return false
	}
	defer C.XFree(unsafe.Pointer(prop))
	if actualFormat != 32 {
		return false
	}
	for _, a := range unsafe.Slice((*C.Atom)(unsafe.Pointer(prop)), int(nitems)) {
		if a == w.atoms.uriList {
			return true
		}
	}
	return false
}

func (w *x11Window) handleXdnd(cevt *C.XClientMessageEvent) bool {
	data := (*[5]C.long)(unsafe.Pointer(&cevt.data))
	switch cevt.message_type {
	case w.atoms.xdndEnter:
		w.dnd.source = C.Window(data[0])
		w.dnd.version = (data[1] >> 24) & 0xff
		w.dnd.files = w.xdndHasFiles(w.dnd.source, data)
	case w.atoms.xdndPosition:
		source := C.Window(data[0])
		rootX, rootY := C.int((data[2]>>16)&0xffff), C.int(data[2]&0xffff)
		var child C.Window
		var x, y C.int
		C.XTranslateCoordinates(w.x, C.XDefaultRootWindow(w.x), w.xw, rootX, rootY, &x, &y, &child)
		w.dnd.pos = f32.Point{X: float32(x), Y: float32(y)}
		var accept, action C.long
		if w.dnd.files {
			accept = 1 | 2
			action = C.long(w.atoms.xdndActionCopy)
			w.ProcessEvent(DragFilesEvent{Position: w.dnd.pos, Active: true})
		}
		w.sendXdnd(source, w.atoms.xdndStatus, accept, 0, 0, action)
	case w.atoms.xdndLeave:
		if w.dnd.files {
			w.ProcessEvent(DragFilesEvent{Active: false})
		}
		w.dnd.source = 0
		w.dnd.files = false
	case w.atoms.xdndDrop:
		source := C.Window(data[0])
		if !w.dnd.files {
			w.sendXdnd(source, w.atoms.xdndFinished, 0, 0, 0, 0)
			break
		}
		w.dnd.source = source
		t := C.Time(C.CurrentTime)
		if w.dnd.version >= 1 {
			t = C.Time(data[2])
		}
		C.XDeleteProperty(w.x, w.xw, w.atoms.xdndData)
		C.XConvertSelection(w.x, w.atoms.xdndSelection, w.atoms.uriList, w.atoms.xdndData, w.xw, t)
	default:
		return false
	}
	return true
}

func (w *x11Window) finishXdnd(cevt *C.XSelectionEvent) {
	source := w.dnd.source
	pos := w.dnd.pos
	w.dnd.source = 0
	w.dnd.files = false
	var paths []string
	if cevt.property != C.None {
		if raw, _, ok := w.readProperty(w.atoms.xdndData); ok {
			paths = parseURIList(string(raw))
		}
	}
	var ok, action C.long
	if len(paths) > 0 {
		ok = 1
		action = C.long(w.atoms.xdndActionCopy)
	}
	if source != 0 {
		w.sendXdnd(source, w.atoms.xdndFinished, ok, action, 0, 0)
	}
	w.ProcessEvent(DragFilesEvent{Active: false})
	if len(paths) > 0 {
		w.ProcessEvent(DropFilesEvent{Paths: paths, Position: pos})
	}
}

func (w *x11Window) readProperty(prop C.Atom) ([]byte, C.Atom, bool) {
	var (
		actualType   C.Atom
		actualFormat C.int
		nitems       C.ulong
		bytesAfter   C.ulong
		value        *C.uchar
	)
	if C.XGetWindowProperty(w.x, w.xw, prop, 0, 1<<28, C.True, C.AnyPropertyType,
		&actualType, &actualFormat, &nitems, &bytesAfter, &value) != C.Success {
		return nil, 0, false
	}
	if value == nil {
		return nil, actualType, actualType != C.None
	}
	defer C.XFree(unsafe.Pointer(value))
	if actualFormat != 8 {
		return nil, actualType, true
	}
	return C.GoBytes(unsafe.Pointer(value), C.int(nitems)), actualType, true
}

func (w *x11Window) deliverClipboard(content []byte) {
	str := string(content)
	w.ProcessEvent(transfer.DataEvent{
		Type: "application/text",
		Open: func() io.ReadCloser {
			return io.NopCloser(strings.NewReader(str))
		},
	})
}

func (w *x11Window) center() {
	screen := C.XDefaultScreen(w.x)
	width := C.XDisplayWidth(w.x, screen)
	height := C.XDisplayHeight(w.x, screen)

	var attrs C.XWindowAttributes
	C.XGetWindowAttributes(w.x, w.xw, &attrs)
	width -= attrs.border_width
	height -= attrs.border_width

	sz := w.config.Size
	x := (int(width) - sz.X) / 2
	y := (int(height) - sz.Y) / 2

	C.XMoveResizeWindow(w.x, w.xw, C.int(x), C.int(y), C.uint(sz.X), C.uint(sz.Y))
}

func (w *x11Window) raise() {
	var xev C.XEvent
	ev := (*C.XClientMessageEvent)(unsafe.Pointer(&xev))
	*ev = C.XClientMessageEvent{
		_type:        C.ClientMessage,
		display:      w.x,
		window:       w.xw,
		message_type: w.atoms.wmActiveWindow,
		format:       32,
	}
	C.XSendEvent(
		w.x,
		C.XDefaultRootWindow(w.x),
		C.False,
		C.SubstructureNotifyMask|C.SubstructureRedirectMask,
		&xev,
	)
	C.XMapRaised(w.display(), w.xw)
}

func (w *x11Window) SetCursor(cursor pointer.Cursor) {
	if w.edgeCursor {
		w.cursor = cursor
		return
	}
	if cursor == pointer.CursorNone {
		w.cursor = cursor
		C.XFixesHideCursor(w.x, w.xw)
		return
	}

	xcursor := xCursor[cursor]
	cname := C.CString(xcursor)
	defer C.free(unsafe.Pointer(cname))
	c := C.XcursorLibraryLoadCursor(w.x, cname)
	if c == 0 {
		cursor = pointer.CursorDefault
	}
	w.cursor = cursor

	C.XDefineCursor(w.x, w.xw, c)
}

func (w *x11Window) ShowTextInput(show bool) {}

func (w *x11Window) SetInputHint(_ key.InputHint) {}

func (w *x11Window) EditorStateChanged(old, new editorState) {}

func (w *x11Window) close() {
	var xev C.XEvent
	ev := (*C.XClientMessageEvent)(unsafe.Pointer(&xev))
	*ev = C.XClientMessageEvent{
		_type:        C.ClientMessage,
		display:      w.x,
		window:       w.xw,
		message_type: w.atom("WM_PROTOCOLS", true),
		format:       32,
	}
	arr := (*[5]C.long)(unsafe.Pointer(&ev.data))
	arr[0] = C.long(w.atoms.evDelWindow)
	arr[1] = C.CurrentTime
	C.XSendEvent(w.x, w.xw, C.False, C.NoEventMask, &xev)
}

func (w *x11Window) sendWMStateEvent(action C.long, atom1, atom2 C.ulong) {
	var xev C.XEvent
	ev := (*C.XClientMessageEvent)(unsafe.Pointer(&xev))
	*ev = C.XClientMessageEvent{
		_type:        C.ClientMessage,
		display:      w.x,
		window:       w.xw,
		message_type: w.atoms.wmState,
		format:       32,
	}
	data := (*[5]C.long)(unsafe.Pointer(&ev.data))
	data[0] = C.long(action)
	data[1] = C.long(atom1)
	data[2] = C.long(atom2)
	data[3] = 1

	C.XSendEvent(
		w.x,
		C.XDefaultRootWindow(w.x),
		C.False,
		C.SubstructureNotifyMask|C.SubstructureRedirectMask,
		&xev,
	)
}

var x11OneByte = make([]byte, 1)

func (w *x11Window) ProcessEvent(e event.Event) {
	w.w.ProcessEvent(e)
}

func (w *x11Window) shutdown(err error) {
	w.ProcessEvent(X11ViewEvent{})
	w.ProcessEvent(DestroyEvent{Err: err})
	w.destroy()
}

func (w *x11Window) Event() event.Event {
	for {
		evt, ok := w.w.nextEvent()
		if !ok {
			w.dispatch()
			continue
		}
		return evt
	}
}

func (w *x11Window) Run(f func()) {
	f()
}

func (w *x11Window) Frame(frame *op.Ops) {
	w.w.ProcessFrame(frame, nil)
}

func (w *x11Window) Invalidate() {
	select {
	case w.wakeups <- struct{}{}:
	default:
	}
	if _, err := syscall.Write(w.notify.write, x11OneByte); err != nil && err != syscall.EAGAIN {
		panic(fmt.Errorf("failed to write to pipe: %v", err))
	}
}

func (w *x11Window) display() *C.Display {
	return w.x
}

func (w *x11Window) window() (C.Window, int, int) {
	return w.xw, w.config.Size.X, w.config.Size.Y
}

func (w *x11Window) dispatch() {
	if w.x == nil {

		<-w.wakeups
		w.w.Invalidate()
		return
	}

	select {
	case <-w.wakeups:
		w.w.Invalidate()
	default:
	}

	xfd := C.XConnectionNumber(w.x)

	pollfds := []syscall.PollFd{
		{Fd: int32(xfd), Events: syscall.POLLIN | syscall.POLLERR},
		{Fd: int32(w.notify.read), Events: syscall.POLLIN | syscall.POLLERR},
	}
	xEvents := &pollfds[0].Revents

	var syn, anim bool

	syn = w.handler.handleEvents()
	if w.x == nil {

		return
	}
	if !syn {
		anim = w.animating
		if !anim {

			*xEvents = 0

			if _, err := syscall.Poll(pollfds, -1); err != nil && err != syscall.EINTR {
				panic(fmt.Errorf("x11 loop: poll failed: %w", err))
			}
			switch {
			case *xEvents&syscall.POLLIN != 0:
				syn = w.handler.handleEvents()
				if w.x == nil {
					return
				}
			case *xEvents&(syscall.POLLERR|syscall.POLLHUP) != 0:
			}
		}
	}

	for {
		_, err := syscall.Read(w.notify.read, w.buf[:])
		if err == syscall.EAGAIN {
			break
		}
		if err != nil {
			panic(fmt.Errorf("x11 loop: read from notify pipe failed: %w", err))
		}
	}
	if (anim || syn) && w.config.Size.X != 0 && w.config.Size.Y != 0 {
		w.ProcessEvent(frameEvent{
			FrameEvent: FrameEvent{
				Now:    time.Now(),
				Size:   w.config.Size,
				Metric: w.metric,
			},
			Sync: syn,
		})
	}
}

func (w *x11Window) focusChange(e *C.XFocusChangeEvent) (focused, ok bool) {
	in := e._type == C.FocusIn
	if e.window == w.xfocus {
		return in, true
	}
	switch e.detail {
	case C.NotifyAncestor, C.NotifyNonlinear:
	case C.NotifyInferior:
		if !in {
			return false, false
		}
	default:
		return false, false
	}
	if in && w.xfocus != 0 {
		C.XSetInputFocus(w.x, w.xfocus, C.RevertToParent, C.CurrentTime)
	}
	return in, true
}

func (w *x11Window) reclaimFocus() {
	if w.xfocus == 0 {
		return
	}
	var focus C.Window
	var revert C.int
	C.XGetInputFocus(w.x, &focus, &revert)
	if focus != w.xfocus {
		C.XSetInputFocus(w.x, w.xfocus, C.RevertToParent, C.CurrentTime)
	}
}

func (w *x11Window) destroy() {
	if w.notify.write != 0 {
		syscall.Close(w.notify.write)
		w.notify.write = 0
	}
	if w.notify.read != 0 {
		syscall.Close(w.notify.read)
		w.notify.read = 0
	}
	if w.xkb != nil {
		w.xkb.Destroy()
		w.xkb = nil
	}
	C.XDestroyWindow(w.x, w.xw)
	C.XCloseDisplay(w.x)
	w.x = nil
}

func (w *x11Window) atom(name string, onlyIfExists bool) C.Atom {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	flag := C.Bool(C.False)
	if onlyIfExists {
		flag = C.True
	}
	return C.XInternAtom(w.x, cname, flag)
}

type x11EventHandler struct {
	w    *x11Window
	text []byte
	xev  *C.XEvent
}

func (h *x11EventHandler) handleEvents() bool {
	w := h.w
	xev := h.xev
	redraw := false
	for C.XPending(w.x) != 0 {
		C.XNextEvent(w.x, xev)
		if C.XFilterEvent(xev, C.None) == C.True {
			continue
		}
		switch _type := (*C.XAnyEvent)(unsafe.Pointer(xev))._type; _type {
		case h.w.xkbEventBase:
			xkbEvent := (*C.XkbAnyEvent)(unsafe.Pointer(xev))
			switch xkbEvent.xkb_type {
			case C.XkbNewKeyboardNotify, C.XkbMapNotify:
				if err := h.w.updateXkbKeymap(); err != nil {
					panic(err)
				}
			case C.XkbStateNotify:
				state := (*C.XkbStateNotifyEvent)(unsafe.Pointer(xev))
				h.w.xkb.UpdateMask(uint32(state.base_mods), uint32(state.latched_mods), uint32(state.locked_mods),
					uint32(state.base_group), uint32(state.latched_group), uint32(state.locked_group))
			}
		case C.KeyPress, C.KeyRelease:
			ks := key.Press
			if _type == C.KeyRelease {
				ks = key.Release
			}
			kevt := (*C.XKeyPressedEvent)(unsafe.Pointer(xev))
			for _, e := range h.w.xkb.DispatchKey(uint32(kevt.keycode), ks) {
				if ee, ok := e.(key.EditEvent); ok {

					w.w.EditorInsert(ee.Text)
				} else {
					w.ProcessEvent(e)
				}
			}
		case C.ButtonPress, C.ButtonRelease:
			bevt := (*C.XButtonEvent)(unsafe.Pointer(xev))
			ev := pointer.Event{
				Kind:   pointer.Press,
				Source: pointer.Mouse,
				Position: f32.Point{
					X: float32(bevt.x),
					Y: float32(bevt.y),
				},
				Time:      time.Duration(bevt.time) * time.Millisecond,
				Modifiers: w.xkb.Modifiers(),
			}
			if bevt._type == C.ButtonRelease {
				ev.Kind = pointer.Release
			}
			var btn pointer.Buttons
			const scrollScale = 120
			if bevt.button >= C.Button4 && bevt.button <= 7 && _type == C.ButtonRelease {
				continue
			}
			if _type == C.ButtonPress && bevt.button <= C.Button3 {
				w.reclaimFocus()
			}
			switch bevt.button {
			case C.Button1:
				btn = pointer.ButtonPrimary
				if _type == C.ButtonPress {
					if edge, _ := w.resizeEdge(int(bevt.x), int(bevt.y)); edge >= 0 {
						w.moveResize(bevt.x_root, bevt.y_root, edge)
						continue
					}
				}
			case C.Button2:
				btn = pointer.ButtonTertiary
			case C.Button3:
				btn = pointer.ButtonSecondary
			case C.Button4:
				ev.Kind = pointer.Scroll

				if ev.Modifiers == key.ModShift {
					ev.Scroll.X = -scrollScale
				} else {
					ev.Scroll.Y = -scrollScale
				}
			case C.Button5:

				ev.Kind = pointer.Scroll
				if ev.Modifiers == key.ModShift {
					ev.Scroll.X = +scrollScale
				} else {
					ev.Scroll.Y = +scrollScale
				}
			case 6:

				ev.Kind = pointer.Scroll
				ev.Scroll.X = -scrollScale
			case 7:

				ev.Kind = pointer.Scroll
				ev.Scroll.X = +scrollScale
			default:
				continue
			}
			switch _type {
			case C.ButtonPress:
				w.pointerBtns |= btn
			case C.ButtonRelease:
				w.pointerBtns &^= btn
			}
			ev.Buttons = w.pointerBtns
			w.ProcessEvent(ev)
		case C.MotionNotify:
			mevt := (*C.XMotionEvent)(unsafe.Pointer(xev))
			w.updateEdgeCursor(int(mevt.x), int(mevt.y))
			w.ProcessEvent(pointer.Event{
				Kind:    pointer.Move,
				Source:  pointer.Mouse,
				Buttons: w.pointerBtns,
				Position: f32.Point{
					X: float32(mevt.x),
					Y: float32(mevt.y),
				},
				Time:      time.Duration(mevt.time) * time.Millisecond,
				Modifiers: w.xkb.Modifiers(),
			})
		case C.LeaveNotify:
			if w.edgeCursor {
				w.edgeCursor = false
				w.SetCursor(w.cursor)
			}
			if w.pointerBtns == 0 {
				w.ProcessEvent(pointer.Event{Kind: pointer.Cancel})
			}
		case C.Expose:

			redraw = (*C.XExposeEvent)(unsafe.Pointer(xev)).count == 0
		case C.FocusIn, C.FocusOut:
			fevt := (*C.XFocusChangeEvent)(unsafe.Pointer(xev))
			if focused, ok := w.focusChange(fevt); ok && focused != w.config.Focused {
				w.config.Focused = focused
				w.ProcessEvent(ConfigEvent{Config: w.config})
			}
		case C.ConfigureNotify:
			cevt := (*C.XConfigureEvent)(unsafe.Pointer(xev))
			if sz := image.Pt(int(cevt.width), int(cevt.height)); sz != w.config.Size {
				w.config.Size = sz
				w.ProcessEvent(ConfigEvent{Config: w.config})
			}

		case C.PropertyNotify:
			pevt := (*C.XPropertyEvent)(unsafe.Pointer(xev))
			switch {
			case pevt.atom == w.atoms.wmState:
				w.readWMState()
			case pevt.atom == w.atoms.clipboardContent && pevt.state == C.PropertyNewValue && w.incr.active:
				chunk, _, ok := w.readProperty(w.atoms.clipboardContent)
				w.clipboard.reading = time.Now()
				if !ok || len(chunk) == 0 {
					content := w.incr.data
					w.incr.active = false
					w.incr.data = nil
					w.clipboard.reading = time.Time{}
					if ok {
						w.deliverClipboard(content)
					}
					break
				}
				w.incr.data = append(w.incr.data, chunk...)
			}
		case C.SelectionNotify:
			cevt := (*C.XSelectionEvent)(unsafe.Pointer(xev))
			if cevt.selection == w.atoms.xdndSelection {
				w.finishXdnd(cevt)
				break
			}
			prop := w.atoms.clipboardContent
			if cevt.selection != w.atoms.clipboard {
				break
			}
			if cevt.property != prop {
				w.clipboard.reading = time.Time{}
				break
			}
			w.incr.active = false
			w.incr.data = nil
			content, typ, ok := w.readProperty(prop)
			if ok && typ == w.atoms.incr {
				w.incr.active = true
				w.clipboard.reading = time.Now()
				break
			}
			w.clipboard.reading = time.Time{}
			if !ok {
				break
			}
			if typ != w.atoms.utf8string && typ != w.atoms.plaintext && typ != C.XA_STRING {
				break
			}
			w.deliverClipboard(content)
		case C.SelectionRequest:
			cevt := (*C.XSelectionRequestEvent)(unsafe.Pointer(xev))
			if (cevt.selection != w.atoms.clipboard && cevt.selection != w.atoms.primary) || cevt.property == C.None {

				break
			}
			notify := func() {
				var xev C.XEvent
				ev := (*C.XSelectionEvent)(unsafe.Pointer(&xev))
				*ev = C.XSelectionEvent{
					_type:     C.SelectionNotify,
					display:   cevt.display,
					requestor: cevt.requestor,
					selection: cevt.selection,
					target:    cevt.target,
					property:  cevt.property,
					time:      cevt.time,
				}
				C.XSendEvent(w.x, cevt.requestor, 0, 0, &xev)
			}
			switch cevt.target {
			case w.atoms.targets:

				formats := [...]C.long{
					C.long(w.atoms.targets),
					C.long(w.atoms.utf8string),
					C.long(w.atoms.plaintext),

					C.long(w.atoms.gtk_text_buffer_contents),
				}
				C.XChangeProperty(w.x, cevt.requestor, cevt.property, w.atoms.atom,
					32, C.PropModeReplace,
					(*C.uchar)(unsafe.Pointer(&formats)), C.int(len(formats)),
				)

				notify()
			case w.atoms.plaintext, w.atoms.utf8string, w.atoms.gtk_text_buffer_contents:
				content := w.clipboard.content
				var ptr *C.uchar
				if len(content) > 0 {
					ptr = (*C.uchar)(unsafe.Pointer(&content[0]))
				}
				C.XChangeProperty(w.x, cevt.requestor, cevt.property, cevt.target,
					8, C.PropModeReplace,
					ptr, C.int(len(content)),
				)
				notify()
			}
		case C.ClientMessage:
			cevt := (*C.XClientMessageEvent)(unsafe.Pointer(xev))
			if w.handleXdnd(cevt) {
				break
			}
			switch *(*C.long)(unsafe.Pointer(&cevt.data)) {
			case C.long(w.atoms.evDelWindow):
				w.shutdown(nil)
				return false
			}
		}
	}
	return redraw
}

var x11Threads sync.Once

func init() {
	x11Driver = newX11Window
}

func newX11Window(gioWin *callbacks, options []Option) error {
	var err error

	pipe := make([]int, 2)
	if err := syscall.Pipe2(pipe, syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		return fmt.Errorf("NewX11Window: failed to create pipe: %w", err)
	}

	x11Threads.Do(func() {
		if C.XInitThreads() == 0 {
			err = errors.New("x11: threads init failed")
		}
		C.gio_x11_install_error_handler()
		C.XrmInitialize()
	})
	if err != nil {
		return err
	}
	dpy := C.XOpenDisplay(nil)
	if dpy == nil {
		return errors.New("x11: cannot connect to the X server")
	}
	var major, minor C.int = C.XkbMajorVersion, C.XkbMinorVersion
	var xkbEventBase C.int
	if C.XkbQueryExtension(dpy, nil, &xkbEventBase, nil, &major, &minor) != C.True {
		C.XCloseDisplay(dpy)
		return errors.New("x11: XkbQueryExtension failed")
	}
	const bits = C.uint(C.XkbNewKeyboardNotifyMask | C.XkbMapNotifyMask | C.XkbStateNotifyMask)
	if C.XkbSelectEvents(dpy, C.XkbUseCoreKbd, bits, bits) != C.True {
		C.XCloseDisplay(dpy)
		return errors.New("x11: XkbSelectEvents failed")
	}
	xkb, err := xkb.New()
	if err != nil {
		C.XCloseDisplay(dpy)
		return fmt.Errorf("x11: %v", err)
	}

	ppsp := x11DetectUIScale(dpy)
	cfg := unit.Metric{PxPerDp: ppsp, PxPerSp: ppsp}

	var cnf Config
	cnf.apply(cfg, options)

	swa := C.XSetWindowAttributes{
		event_mask: C.ExposureMask | C.FocusChangeMask |
			C.KeyPressMask | C.KeyReleaseMask |
			C.ButtonPressMask | C.ButtonReleaseMask |
			C.PointerMotionMask | C.LeaveWindowMask |
			C.StructureNotifyMask | C.PropertyChangeMask,
		background_pixmap: C.None,
		override_redirect: C.False,
	}
	win := C.XCreateWindow(dpy, C.XDefaultRootWindow(dpy),
		0, 0, C.uint(cnf.Size.X), C.uint(cnf.Size.Y),
		0, C.CopyFromParent, C.InputOutput, nil,
		C.CWEventMask|C.CWBackPixmap|C.CWOverrideRedirect, &swa)

	fswa := C.XSetWindowAttributes{
		event_mask: C.KeyPressMask | C.KeyReleaseMask | C.FocusChangeMask,
	}
	focusWin := C.XCreateWindow(dpy, win, -10, -10, 1, 1, 0, 0, C.InputOnly, nil, C.CWEventMask, &fswa)
	C.XMapWindow(dpy, focusWin)

	w := &x11Window{
		w: gioWin, x: dpy, xw: win, xfocus: focusWin,
		metric:       cfg,
		xkb:          xkb,
		xkbEventBase: xkbEventBase,
		wakeups:      make(chan struct{}, 1),
		config:       Config{Size: cnf.Size, Decorated: true},
		edge:         -1,
	}
	w.handler = x11EventHandler{w: w, xev: new(C.XEvent), text: make([]byte, 4)}
	w.notify.read = pipe[0]
	w.notify.write = pipe[1]
	w.w.SetDriver(w)

	if err := w.updateXkbKeymap(); err != nil {
		w.destroy()
		return err
	}

	var hints C.XWMHints
	hints.input = C.True
	hints.flags = C.InputHint
	C.XSetWMHints(dpy, win, &hints)

	name := C.CString(ID)
	defer C.free(unsafe.Pointer(name))
	wmhints := C.XClassHint{name, name}
	C.XSetClassHint(dpy, win, &wmhints)

	w.atoms.utf8string = w.atom("UTF8_STRING", false)
	w.atoms.plaintext = w.atom("text/plain;charset=utf-8", false)
	w.atoms.gtk_text_buffer_contents = w.atom("GTK_TEXT_BUFFER_CONTENTS", false)
	w.atoms.evDelWindow = w.atom("WM_DELETE_WINDOW", false)
	w.atoms.clipboard = w.atom("CLIPBOARD", false)
	w.atoms.primary = w.atom("PRIMARY", false)
	w.atoms.clipboardContent = w.atom("CLIPBOARD_CONTENT", false)
	w.atoms.atom = w.atom("ATOM", false)
	w.atoms.targets = w.atom("TARGETS", false)
	w.atoms.wmName = w.atom("_NET_WM_NAME", false)
	w.atoms.wmState = w.atom("_NET_WM_STATE", false)
	w.atoms.wmStateFullscreen = w.atom("_NET_WM_STATE_FULLSCREEN", false)
	w.atoms.wmActiveWindow = w.atom("_NET_ACTIVE_WINDOW", false)
	w.atoms.wmStateMaximizedHorz = w.atom("_NET_WM_STATE_MAXIMIZED_HORZ", false)
	w.atoms.wmStateMaximizedVert = w.atom("_NET_WM_STATE_MAXIMIZED_VERT", false)

	w.atoms.wmStateHidden = w.atom("_NET_WM_STATE_HIDDEN", false)
	w.atoms.wmMoveResize = w.atom("_NET_WM_MOVERESIZE", false)
	w.atoms.motifHints = w.atom("_MOTIF_WM_HINTS", false)
	w.atoms.incr = w.atom("INCR", false)
	w.atoms.uriList = w.atom("text/uri-list", false)
	w.atoms.xdndAware = w.atom("XdndAware", false)
	w.atoms.xdndEnter = w.atom("XdndEnter", false)
	w.atoms.xdndPosition = w.atom("XdndPosition", false)
	w.atoms.xdndStatus = w.atom("XdndStatus", false)
	w.atoms.xdndLeave = w.atom("XdndLeave", false)
	w.atoms.xdndDrop = w.atom("XdndDrop", false)
	w.atoms.xdndFinished = w.atom("XdndFinished", false)
	w.atoms.xdndSelection = w.atom("XdndSelection", false)
	w.atoms.xdndTypeList = w.atom("XdndTypeList", false)
	w.atoms.xdndActionCopy = w.atom("XdndActionCopy", false)
	w.atoms.xdndData = w.atom("GIO_XDND_DATA", false)

	C.XSetWMProtocols(dpy, win, &w.atoms.evDelWindow, 1)

	xdndVersion := C.long(5)
	C.XChangeProperty(dpy, win, w.atoms.xdndAware, w.atoms.atom,
		32, C.PropModeReplace,
		(*C.uchar)(unsafe.Pointer(&xdndVersion)), 1,
	)

	pid := C.long(os.Getpid())
	C.XChangeProperty(dpy, win, w.atom("_NET_WM_PID", false), C.XA_CARDINAL,
		32, C.PropModeReplace,
		(*C.uchar)(unsafe.Pointer(&pid)), 1,
	)

	C.XMapWindow(dpy, win)
	w.Configure(options)
	w.ProcessEvent(X11ViewEvent{Display: unsafe.Pointer(dpy), Window: uintptr(win)})
	return nil
}

func x11DetectUIScale(dpy *C.Display) float32 {

	const defaultDesktopDPI = 96
	var scale float32 = 1.0

	rms := C.XResourceManagerString(dpy)
	if rms != nil {
		db := C.XrmGetStringDatabase(rms)
		if db != nil {
			var (
				t *C.char
				v C.XrmValue
			)
			if C.XrmGetResource(db, (*C.char)(unsafe.Pointer(&[]byte("Xft.dpi\x00")[0])),
				(*C.char)(unsafe.Pointer(&[]byte("Xft.Dpi\x00")[0])), &t, &v) != C.False {
				if t != nil && C.GoString(t) == "String" {
					f, err := strconv.ParseFloat(C.GoString(v.addr), 32)
					if err == nil {
						scale = float32(f) / defaultDesktopDPI
					}
				}
			}
			C.XrmDestroyDatabase(db)
		}
	}

	return scale
}

func (w *x11Window) updateXkbKeymap() error {
	w.xkb.DestroyKeymapState()
	ctx := (*C.struct_xkb_context)(unsafe.Pointer(w.xkb.Ctx))
	xcb := C.XGetXCBConnection(w.x)
	if xcb == nil {
		return errors.New("x11: XGetXCBConnection failed")
	}
	xkbDevID := C.xkb_x11_get_core_keyboard_device_id(xcb)
	if xkbDevID == -1 {
		return errors.New("x11: xkb_x11_get_core_keyboard_device_id failed")
	}
	keymap := C.xkb_x11_keymap_new_from_device(ctx, xcb, xkbDevID, C.XKB_KEYMAP_COMPILE_NO_FLAGS)
	if keymap == nil {
		return errors.New("x11: xkb_x11_keymap_new_from_device failed")
	}
	state := C.xkb_x11_state_new_from_device(keymap, xcb, xkbDevID)
	if state == nil {
		C.xkb_keymap_unref(keymap)
		return errors.New("x11: xkb_x11_keymap_new_from_device failed")
	}
	w.xkb.SetKeymap(unsafe.Pointer(keymap), unsafe.Pointer(state))
	return nil
}
