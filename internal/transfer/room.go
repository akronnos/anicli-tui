package transfer

import (
	"context"
	"errors"
	"io"
	"sync"
	"syscall"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// Room is what still fits on a disk.
type Room struct {
	Bytes int64 // -1 when that is unknown
	// Under WSL, the Windows drive ("C:") that says how much fits, as the
	// disk is a file on it, and what that drive has free.
	Host     string
	HostFree int64
}

// RoomAt tells what still fits on the disk of path, or of its nearest parent
// that exists. Tests replace it.
var RoomAt = func(path string) Room {
	r, _ := diskRoom(path)
	return r
}

// Fits reports whether need bytes fit. A disk that doesn't tell is trusted.
func (r Room) Fits(need int64) bool { return r.Bytes < 0 || need <= r.Bytes }

// Scarce reports whether too little is left for a file to go on growing when
// it isn't known how large it gets. Only a Windows drive has to be spared: a
// disk of Linux's own that is full just ends the writing.
func (r Room) Scarce() bool { return r.Host != "" && r.Bytes < 512<<20 }

// String says what fits, to go after what is needed: "there are 3.0 GiB free".
func (r Room) String() string {
	switch {
	case r.Bytes < 0:
		return i18n.T("the free space is unknown")
	case r.Host != "":
		return i18n.F("only %s fit (Linux's disk is on Windows' %s, with %s free, minus a reserve)", FormatBytes(r.Bytes), r.Host, FormatBytes(r.HostFree))
	}
	return i18n.F("there are %s free", FormatBytes(r.Bytes))
}

// NoRoomError is that of a transfer that doesn't fit where it goes.
type NoRoomError struct {
	What  string // the file, if it is a single one
	Dir   string
	Need  int64 // what it takes, or what is left of it once it began
	Room  Room
	Begun bool // some of it is there, whole
}

func (e *NoRoomError) Error() string {
	if e.Begun {
		return i18n.F("it doesn't fit in %s any more: %s are missing, and %s. What is complete already stays", e.Dir, FormatBytes(e.Need), e.Room)
	}
	if e.What != "" {
		return i18n.F("%s doesn't fit in %s: it takes %s, and %s", e.What, e.Dir, FormatBytes(e.Need), e.Room)
	}
	return i18n.F("it doesn't fit in %s: it takes %s, and %s", e.Dir, FormatBytes(e.Need), e.Room)
}

// Is has it pass for a full disk, which it is about to be.
func (e *NoRoomError) Is(target error) bool { return target == syscall.ENOSPC }

// Adds reports whether err is only that something else doesn't fit either,
// which e then tells of too.
func (e *NoRoomError) Adds(err error) bool {
	var o *NoRoomError
	if !errors.As(err, &o) {
		return false
	}
	e.Dir, e.Room, e.Need = o.Dir, o.Room, e.Need+o.Need
	e.Begun = e.Begun || o.Begun
	return true
}

// CheckRoom refuses need bytes that don't fit in dir.
func CheckRoom(dir string, need int64) error {
	if need <= 0 {
		return nil
	}
	if r := RoomAt(dir); !r.Fits(need) {
		return &NoRoomError{Dir: dir, Need: need, Room: r}
	}
	return nil
}

// Writing is what it takes to write a file.
type Writing struct {
	Part  string // where it grows, maybe from what an earlier try left there
	Size  int64  // that it grows to: 0 if there is nothing to write, or if it isn't known
	Freed int64  // gone once the file is whole
}

// WritingOf tells what it takes to have a file of size bytes at dest, by the
// rules that all downloads and restores follow. How large a re-encoded video
// gets is only guessed once others are there: until then, just the original has
// to fit meanwhile.
func WritingOf(dest string, size int64, force bool, re ReencodeOptions) Writing {
	if size <= 0 || !force && LocalCopyExists(dest, size, re) {
		return Writing{}
	}
	if !re.Enabled || !IsVideoFile(dest) {
		return Writing{Part: dest + ".part", Size: size, Freed: OnDisk(dest)}
	}
	raw, out := ReencodeOutputLocalPath(dest)+".src", re.Shrink.Least(size)
	if re.HTTPInput || sameSizeFile(raw, size) {
		return Writing{Size: out} // read from where it is
	}
	return Writing{Part: raw + ".part", Size: size + out, Freed: size}
}

// Left is what is still to be written.
func (w Writing) Left() int64 {
	if w.Size == 0 {
		return 0
	}
	return max(0, w.Size-OnDisk(w.Part))
}

// Needs adds up what files that are written one after the other take.
type Needs struct{ now, most int64 }

func (n *Needs) Add(w Writing) {
	left := w.Left()
	n.most = max(n.most, n.now+left)
	n.now += left - w.Freed
}

// Bytes is the most that they take at any time.
func (n *Needs) Bytes() int64 { return n.most }

// WhatFits returns those of files that fit in room, taken in their order, and
// what the others take.
func WhatFits[T any](files []T, room Room, writing func(T) Writing) (fit []T, leftOut int64) {
	var n Needs
	for _, f := range files {
		w := writing(f)
		with := n
		if with.Add(w); !room.Fits(with.Bytes()) {
			leftOut += w.Left()
			continue
		}
		n = with
		fit = append(fit, f)
	}
	return fit, leftOut
}

// Needs is what plan still takes in opts.DestDir.
func (opts LocalDownloadOptions) Needs(plan paths.Plan) int64 {
	var n Needs
	for _, it := range plan.Items {
		n.Add(opts.writing(it))
	}
	return n.Bytes()
}

func (opts LocalDownloadOptions) writing(it paths.PlannedItem) Writing {
	if it.IsDir || it.IsCover {
		return Writing{}
	}
	dest := paths.LocalPath(opts.DestDir, it.RelPath)
	re := opts.Reencode
	if it.LocalPath != "" {
		if pathsAreSameFile(it.LocalPath, dest) {
			return Writing{}
		}
		re.HTTPInput = true // it is read from where it is
	}
	return WritingOf(dest, it.Size, opts.Force, re)
}

// roomGate lets an item write a file only if it fits beside those that others
// are writing: a full disk would cut all of them short.
type roomGate struct {
	dir string

	mu    sync.Mutex
	open  map[string]Writing // by item
	ended chan struct{}      // closed when one of them ends, if anyone waits for that
}

// enter waits until there is room for w, which item is about to write. It is
// kept until item leaves, as the file may still be needed for a while. Others
// under way may make room, by replacing files: only when there are none is it
// certain that w doesn't fit.
func (g *roomGate) enter(ctx context.Context, item string, w Writing) error {
	if w.Size <= 0 {
		return nil
	}
	for {
		ended, err := g.try(item, w)
		if err != nil || ended == nil {
			return err
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// try is enter without the waiting: it returns what to wait for, if anything.
func (g *roomGate) try(item string, w Writing) (ended <-chan struct{}, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.open, item)
	need := w.Left()
	for _, o := range g.open {
		need += o.Left()
	}
	switch r := RoomAt(g.dir); {
	case r.Fits(need):
		if g.open == nil {
			g.open = make(map[string]Writing)
		}
		g.open[item] = w
		return nil, nil
	case len(g.open) == 0:
		return nil, &NoRoomError{Dir: g.dir, Need: need, Room: r}
	}
	if g.ended == nil {
		g.ended = make(chan struct{})
	}
	return g.ended, nil
}

func (g *roomGate) leave(item string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.open, item)
	if g.ended != nil {
		close(g.ended)
		g.ended = nil
	}
}

// noRoomFor makes err, if it is that of one file that didn't fit, tell of all
// that is left of the transfer, which may be videos that s knows of.
func noRoomFor(err error, t *Tracker, s *Shrink) error {
	var full *NoRoomError
	if errors.As(err, &full) {
		all, left := *full, t.totalBytes.Load()-t.doneBytes.Load()
		if n := s.Expect(left); n > 0 {
			left = n
		}
		all.Need = max(all.Need, left)
		all.Begun = t.doneFiles.Load() > 0
		return &all
	}
	return err
}

// RoomReader reads r, size bytes that are unpacked into dir, and fails once
// what is left no longer fits there, because something else fills the disk.
func RoomReader(r io.Reader, dir string, size int64) io.Reader {
	step := RoomStep(size)
	return &roomReader{Reader: r, dir: dir, left: size, step: step, next: step}
}

// RoomStep is how much of size bytes to write between two looks at the disk.
func RoomStep(size int64) int64 { return min(256<<20, size/8) }

type roomReader struct {
	io.Reader
	dir              string
	left, step, next int64
}

func (r *roomReader) Read(p []byte) (int, error) {
	if r.next <= 0 {
		r.next = r.step
		if room := RoomAt(r.dir); !room.Fits(r.left - r.left/64) { // the files take a little more or less than the stream
			return 0, &NoRoomError{Dir: r.dir, Need: r.left, Room: room, Begun: true}
		}
	}
	n, err := r.Reader.Read(p)
	r.left -= int64(n)
	r.next -= int64(n)
	return n, err
}

// fsSpaceInfo reports the bytes that still fit on the disk of path, and
// whether it is kept in memory.
func fsSpaceInfo(path string) (avail uint64, isTmpfs, ok bool) {
	r, isTmpfs := diskRoom(path)
	return uint64(max(0, r.Bytes)), isTmpfs, r.Bytes >= 0
}
