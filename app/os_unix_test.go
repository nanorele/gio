//go:build linux || freebsd || openbsd

package app

import (
	"errors"
	"reflect"
	"testing"
	"unsafe"
)

func TestParseURIList(t *testing.T) {
	in := "# comment\r\nfile:///tmp/a%20b.har\r\nhttp://example.com/x\r\n\r\nfile:///home/u/c.json\x00"
	want := []string{"/tmp/a b.har", "/home/u/c.json"}
	if got := parseURIList(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseURIList = %q, want %q", got, want)
	}
	if got := parseURIList(""); len(got) != 0 {
		t.Fatalf("parseURIList of empty input = %q", got)
	}
}

func TestViewEventPortalHandle(t *testing.T) {
	h, release := X11ViewEvent{Window: 0x2e00007}.PortalHandle()
	release()
	if h != "x11:2e00007" {
		t.Fatalf("X11 portal handle = %q, want x11:2e00007", h)
	}
	h, release = X11ViewEvent{}.PortalHandle()
	release()
	if h != "" {
		t.Fatalf("an invalid X11 view must give no handle, got %q", h)
	}
}

func TestPendingDestroyIsDeliveredWithoutANewWindow(t *testing.T) {
	want := errors.New("closed")
	w := new(Window)
	w.coalesced.destroy = &DestroyEvent{Err: want}
	e, ok := w.Event().(DestroyEvent)
	if !ok || e.Err != want {
		t.Fatalf("Event = %#v, want the pending DestroyEvent", e)
	}
	if w.driver != nil {
		t.Fatal("a window was created while its DestroyEvent was still pending")
	}
}

func TestStaleWaylandViewGivesNoPortalHandle(t *testing.T) {
	var display, surface int
	h, release := WaylandViewEvent{Display: unsafe.Pointer(&display), Surface: unsafe.Pointer(&surface)}.PortalHandle()
	release()
	release()
	if h != "" {
		t.Fatalf("a view of a window that does not exist gave the handle %q", h)
	}
}
