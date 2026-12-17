package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/sys/unix"

	"anicli-tui/internal/termimg"
)

// openPty returns the terminal end of a new pseudo-terminal.
func openPty(t *testing.T) *os.File {
	t.Helper()
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals: %v", err)
	}
	t.Cleanup(func() { ptm.Close() })
	if err := unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlockpt: %v", err)
	}
	n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("ptsname: %v", err)
	}
	pts, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open pts: %v", err)
	}
	t.Cleanup(func() { pts.Close() })
	return pts
}

// The renderer can flush a frame at a new size before the program's Update
// (and setSize) runs: frames check placements against the terminal's own
// size, so a cover never reaches the real last row (where Sixel scrolls).
func TestGfxWriterUsesTheTerminalsCurrentSize(t *testing.T) {
	pts := openPty(t)
	if err := unix.IoctlSetWinsize(int(pts.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 10, Col: 30}); err != nil {
		t.Skipf("set size: %v", err)
	}
	store := newGfxStore(context.Background())
	id := storeGraphic(t, store, "six", func(id uint32) *termimg.Graphic {
		return fakeGraphic(termimg.ProtoSixel, id, 6, 4, 2)
	})
	var rec recOut
	gw := newGfxWriter(&rec, pts.Fd(), store)
	gw.setSize(30, 20) // stale: the keyboard just took 10 rows
	_, _ = gw.Write([]byte("\x1b[?1049h"))
	frame := func(top int) string {
		lines := make([]string, 10)
		copy(lines[top:], coverRows(id, 4, 6, "ab", ""))
		start := rec.len()
		_, _ = gw.Write([]byte("\x1b[H\r" + strings.Join(lines, "\r\n") + ansi.CursorPosition(0, len(lines))))
		_, drawn := splitFrame(t, string(bytes.Join(rec.from(start), nil)), len(lines))
		return drawn
	}
	if drawn := frame(6); drawn != "" { // rows 6..9: 9 is the real last row
		t.Fatalf("cover on the terminal's last row drawn: %q", drawn)
	}
	if drawn := frame(5); !strings.HasPrefix(drawn, cup(2, 5)) {
		t.Fatalf("cover clear of the last row not drawn: %q", drawn)
	}
}
