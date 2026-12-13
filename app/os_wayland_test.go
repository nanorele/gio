//go:build (linux || freebsd) && !nowayland
// +build linux freebsd
// +build !nowayland

package app

import (
	"bytes"
	"errors"
	"image"
	"io"
	"os"
	"syscall"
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

func selectionPipe(t *testing.T) (*os.File, int) {
	t.Helper()
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetNonblock(p[0], false); err != nil {
		t.Fatal(err)
	}
	r := os.NewFile(uintptr(p[0]), "selection reader")
	t.Cleanup(func() { r.Close() })
	return r, p[1]
}

func selectionContent(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i>>8 + i>>16)
	}
	return b
}

func TestWaylandSendSelection(t *testing.T) {
	t.Run("content larger than the pipe buffer arrives whole", func(t *testing.T) {
		for _, size := range []int{0, 1, 65536, 65537, 1 << 20, 5<<20 + 3} {
			r, fd := selectionPipe(t)
			content := selectionContent(size)
			sent := make(chan error, 1)
			go func() { sent <- sendSelection(fd, content, 5*time.Second) }()
			time.Sleep(20 * time.Millisecond)
			got, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("size %d: read: %v", size, err)
			}
			if err := <-sent; err != nil {
				t.Fatalf("size %d: send: %v", size, err)
			}
			if !bytes.Equal(got, content) {
				t.Fatalf("size %d: reader got %d bytes, equal = false", size, len(got))
			}
		}
	})
	t.Run("a slow reader still gets everything", func(t *testing.T) {
		r, fd := selectionPipe(t)
		content := selectionContent(300 << 10)
		sent := make(chan error, 1)
		go func() { sent <- sendSelection(fd, content, 2*time.Second) }()
		var got []byte
		buf := make([]byte, 16<<10)
		for {
			time.Sleep(5 * time.Millisecond)
			n, err := r.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				break
			}
		}
		if err := <-sent; err != nil {
			t.Fatalf("send: %v", err)
		}
		if !bytes.Equal(got, content) {
			t.Fatalf("reader got %d of %d bytes", len(got), len(content))
		}
	})
	t.Run("a reader that stalls is given up on and sees the end", func(t *testing.T) {
		r, fd := selectionPipe(t)
		content := selectionContent(1 << 20)
		began := time.Now()
		err := sendSelection(fd, content, 150*time.Millisecond)
		if err == nil {
			t.Fatal("send to a reader that never reads reported success")
		}
		if took := time.Since(began); took > 3*time.Second {
			t.Fatalf("send took %v to give up", took)
		}
		done := make(chan int, 1)
		go func() {
			got, _ := io.ReadAll(r)
			done <- len(got)
		}()
		select {
		case n := <-done:
			if n == 0 || n >= len(content) {
				t.Fatalf("reader drained %d bytes of a transfer that was cut short", n)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the pipe stayed open after the transfer was abandoned")
		}
	})
	t.Run("a reader that went away ends the transfer at once", func(t *testing.T) {
		r, fd := selectionPipe(t)
		r.Close()
		began := time.Now()
		err := sendSelection(fd, selectionContent(1<<20), 5*time.Second)
		if !errors.Is(err, syscall.EPIPE) {
			t.Fatalf("send = %v, want EPIPE", err)
		}
		if took := time.Since(began); took > time.Second {
			t.Fatalf("send took %v", took)
		}
	})
	t.Run("a blocking descriptor is handled the same way", func(t *testing.T) {
		r, fd := selectionPipe(t)
		if err := syscall.SetNonblock(fd, false); err != nil {
			t.Fatal(err)
		}
		content := selectionContent(1 << 20)
		sent := make(chan error, 1)
		go func() { sent <- sendSelection(fd, content, 5*time.Second) }()
		got, _ := io.ReadAll(r)
		if err := <-sent; err != nil {
			t.Fatalf("send: %v", err)
		}
		if !bytes.Equal(got, content) {
			t.Fatalf("reader got %d of %d bytes", len(got), len(content))
		}
	})
}
