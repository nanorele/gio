//go:build (linux || freebsd) && !nowayland
// +build linux freebsd
// +build !nowayland

package app

import (
	"image"
	"os"
	"testing"
	"time"

	"github.com/nanorele/gio/io/pointer"
	"github.com/nanorele/gio/io/system"
)

// The positive path needs a real compositor, because move calls xdg_toplevel_move.
// A window without a topLvl proves the guard returned before reaching C.
func TestWaylandPerformMove(t *testing.T) {
	newWindow := func(btns pointer.Buttons, mode WindowMode) *window {
		seat := &wlSeat{}
		w := &window{disp: &wlDisplay{seat: seat}, pointerBtns: btns}
		w.config.Mode = mode
		seat.pointerFocus = w
		return w
	}
	t.Run("return without move when primary button is not pressed", func(t *testing.T) {
		w := newWindow(0, Windowed)
		w.Perform(system.ActionMove)
		if w.inCompositor {
			t.Fatal("move started without pressed primary button")
		}
	})
	t.Run("return without move when only secondary button is pressed", func(t *testing.T) {
		w := newWindow(pointer.ButtonSecondary, Windowed)
		w.Perform(system.ActionMove)
		if w.inCompositor {
			t.Fatal("move started with secondary button")
		}
	})
	t.Run("return without move when window is fullscreen", func(t *testing.T) {
		w := newWindow(pointer.ButtonPrimary, Fullscreen)
		w.Perform(system.ActionMove)
		if w.inCompositor {
			t.Fatal("move started in fullscreen mode")
		}
	})
	t.Run("return without move when action is not move", func(t *testing.T) {
		w := newWindow(pointer.ButtonPrimary, Windowed)
		w.Perform(system.ActionRaise)
		if w.inCompositor {
			t.Fatal("move started by unrelated action")
		}
	})
}

func TestWaylandSetDecorated(t *testing.T) {
	t.Run("return without set_mode when decor is nil", func(t *testing.T) {
		w := &window{}
		w.setDecorated(Config{Decorated: false}, Config{Decorated: true})
	})
}

func TestWaylandWindowedSize(t *testing.T) {
	t.Run("current size wins when the window has one", func(t *testing.T) {
		w := &window{scale: 1}
		w.config.Size = image.Pt(1100, 700)
		if got := w.windowedSize(Config{Size: image.Pt(800, 600)}); got != image.Pt(1100, 700) {
			t.Fatalf("windowedSize = %v, want the current size", got)
		}
	})
	t.Run("requested size is used before the first frame", func(t *testing.T) {
		w := &window{scale: 2}
		if got := w.windowedSize(Config{Size: image.Pt(800, 600), Decorated: true, decoHeight: 40}); got != image.Pt(800, 600) {
			t.Fatalf("windowedSize = %v, want 800x600", got)
		}
		if got := w.windowedSize(Config{Size: image.Pt(800, 600), decoHeight: 40}); got != image.Pt(800, 680) {
			t.Fatalf("windowedSize = %v, want 800x680 with fallback decorations", got)
		}
	})
	t.Run("restore keeps the size when nothing was saved", func(t *testing.T) {
		w := &window{scale: 1, size: image.Pt(1920, 1040)}
		w.restoreSize()
		if w.size != image.Pt(1920, 1040) {
			t.Fatalf("restoreSize changed the size to %v without a saved one", w.size)
		}
		w.scale = 2
		w.wsize = image.Pt(2200, 1400)
		w.restoreSize()
		if w.size != image.Pt(1100, 700) {
			t.Fatalf("restoreSize = %v, want 1100x700", w.size)
		}
	})
}

func TestWaylandReadDropPaths(t *testing.T) {
	t.Run("paths are read once the source closes its end", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		go func() {
			_, _ = w.WriteString("file:///tmp/a%20b.txt\r\nfile:///tmp/%D1%84.txt\r\n")
			_ = w.Close()
		}()
		got := readDropPaths(r, 5*time.Second)
		if len(got) != 2 || got[0] != "/tmp/a b.txt" || got[1] != "/tmp/ф.txt" {
			t.Fatalf("readDropPaths = %q", got)
		}
	})
	t.Run("a source that never finishes is given up on", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		_, _ = w.WriteString("file:///tmp/partial")
		began := time.Now()
		if got := readDropPaths(r, 150*time.Millisecond); got != nil {
			t.Fatalf("readDropPaths = %q, want nothing from an unfinished transfer", got)
		}
		if took := time.Since(began); took > 3*time.Second {
			t.Fatalf("readDropPaths took %v to give up", took)
		}
	})
}
