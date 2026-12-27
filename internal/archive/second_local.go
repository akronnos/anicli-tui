package archive

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// What goes to a disk grows under a name of its own, so that a copy which was
// stopped goes on with it, even after days: containers have many GiB. It is read
// back from the disk as it is written, as cables and old disks do get it wrong.

const partPrefix, partSuffix = ".anicli-", ".part"

// syncEvery is how much is written until the disk is told to really have it.
// After a power cut, that much of what is there, and one more piece, may not be
// what was written, so it is fetched again. Tests change it.
var syncEvery int64 = 64 << 20

const pieceSize = 1 << 20 // of what is written at once

var (
	errOther    = i18n.Error("the disk gave back something else than what was written")
	errTooLarge = i18n.Error(TooLarge)
)

// Tests have other disks.
var (
	takesFilesOf = transfer.TakesFilesOf
	fromDisk     = func(name string) (backFile, error) { return os.Open(name) }
)

type backFile interface {
	io.ReaderAt
	io.Closer
}

// partOf is where g grows. Another version of it grows somewhere else.
func (s *seconder) partOf(g *going) string {
	sum := sha256.Sum256([]byte(signOf(g.RemoteEntry)))
	return filepath.Join(filepath.Dir(s.at(g.rel)), partPrefix+hex.EncodeToString(sum[:8])+partSuffix)
}

// write copies g to a folder of this device.
func (s *seconder) write(ctx context.Context, g *going) (err error) {
	if err := os.MkdirAll(filepath.Dir(g.to), 0o755); err != nil {
		return err
	}
	if !g.old {
		if err := s.named(s.at(g.rel)); err != nil {
			return err
		}
	}
	out, err := os.OpenFile(g.to, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		st, serr := out.Stat()
		_ = out.Close()
		if err != nil && serr == nil && st.Size() <= syncEvery+pieceSize { // nothing to go on with
			_ = os.Remove(g.to)
		}
	}()
	st, err := out.Stat()
	if err != nil {
		return err
	}
	have := max(0, min(st.Size(), g.Size)-syncEvery-pieceSize)
	if have == 0 && !takesFilesOf(out, g.Size) {
		_ = out.Close()
		_ = os.Remove(g.to)
		return errTooLarge
	}
	if err := out.Truncate(have); err != nil {
		return err
	}

	in, back := lookInto(s.Password), md5.New()
	defer func() { g.found = in.finish() }()
	row := s.row(g.RemoteEntry)
	if have > 0 {
		reading := i18n.T("Reading what had come already…")
		s.Tracker.SetActivity(reading)
		_, err := copyUntil(ctx, io.MultiWriter(in, back), io.NewSectionReader(out, 0, have))
		s.Tracker.ClearActivity(reading)
		if err != nil {
			return i18n.Errorf("read what was already in %s: %w", s.To, err)
		}
		s.Tracker.AddPresent(have)
		s.Tracker.UpdateFile(row, have, g.Size, "running", "")
	}
	src, err := OpenRemoteStreamSource(ctx, g.RemotePath, s.RcloneBin, s.RcloneFlags, g.Size)
	if err != nil {
		return err
	}
	defer src.Close()
	stream, err := src.OpenRangeStream(ctx, have, g.Size-have, s.Tracker)
	if err != nil {
		return err
	}
	defer stream.Close()

	echo := readBack(ctx, g.to, back, have)
	defer echo.stop()
	lost := func(err error) error {
		if !errors.Is(err, errOther) {
			return i18n.Errorf("read again what was written to %s: %w", s.To, err)
		}
		_ = out.Close()
		_ = os.Remove(g.to)
		return i18n.Errorf("the disk of %s gave back something else than what was written: it, or its cable, must be faulty", s.To)
	}
	buf := make([]byte, pieceSize)
	aside := false
	for at, synced := have, have; at < g.Size; {
		n, err := io.ReadFull(stream, buf[:min(int64(len(buf)), g.Size-at)])
		if n > 0 {
			if _, werr := out.WriteAt(buf[:n], at); werr != nil {
				// Windows calls a file that is too large for FAT32 a full disk.
				if errors.Is(werr, syscall.EFBIG) || errors.Is(werr, syscall.ENOSPC) && at+int64(n) >= 4<<30 && transfer.RoomAt(s.To).Bytes > 1<<30 {
					return errTooLarge
				}
				return i18n.Errorf("write to %s: %w", s.To, werr)
			}
			_, _ = in.Write(buf[:n])
			at += int64(n)
			s.Tracker.SetFileBytes(row, at, g.Size)
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && at < g.Size:
			return err
		case at < g.Size && at-synced < syncEvery:
			continue
		}
		if err := out.Sync(); err != nil {
			return i18n.Errorf("write to %s: %w", s.To, err)
		}
		synced = at
		if err := echo.reads(at, in.sum.Sum(nil)); err != nil {
			return lost(err)
		}
		if at < g.Size && s.Aside != nil && s.Aside() {
			aside = true
			break
		}
	}
	reading := i18n.T("Reading it back from the disk…")
	s.Tracker.SetActivity(reading)
	err = echo.end()
	s.Tracker.ClearActivity(reading)
	if err != nil {
		return lost(err)
	}
	if aside {
		return ErrAside
	}
	return nil
}

// named makes sure that nothing is in the way of a file that will be called
// dest, before it comes: to disks of Windows "a" is "A", and they don't take
// some characters.
func (s *seconder) named(dest string) error {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	switch {
	case errors.Is(err, os.ErrExist):
		return i18n.Errorf("there already is another file in %s", dest)
	case errors.Is(err, syscall.EINVAL):
		return i18n.Errorf("the disk of %s doesn't take the name %s", s.To, filepath.Base(dest))
	case err != nil:
		return err
	}
	_ = f.Close()
	return os.Remove(dest)
}

// copyUntil is io.Copy that ends with ctx.
func copyUntil(ctx context.Context, w io.Writer, r io.Reader) (n int64, err error) {
	buf := make([]byte, 1<<20)
	for {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		k, err := r.Read(buf)
		if k > 0 {
			if _, werr := w.Write(buf[:k]); werr != nil {
				return n, werr
			}
			n += int64(k)
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// echo reads a file back while it is written, never beyond what the disk has.
type echo struct {
	upTo   chan<- written // nil once nothing more is written
	cancel context.CancelFunc
	done   chan struct{}
	err    error // once done
}

// written is how far a file was, and the MD5 of all that is before.
type written struct {
	to  int64
	sum []byte
}

// readBack adds what file has from at on to sum, as reads tells how far.
func readBack(ctx context.Context, file string, sum hash.Hash, at int64) *echo {
	ctx, cancel := context.WithCancel(ctx)
	upTo := make(chan written, 1<<10) // all may be written before a slow disk has opened the file
	e := &echo{upTo: upTo, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(e.done)
		f, err := fromDisk(file)
		if err != nil {
			e.err = err
			return
		}
		defer f.Close()
		for w := range upTo {
			if f, ok := f.(*os.File); ok {
				transfer.DropCache(f, at, w.to-at) // or it would come from memory
			}
			if _, e.err = copyUntil(ctx, sum, io.NewSectionReader(f, at, w.to-at)); e.err != nil {
				return
			}
			if at = w.to; !bytes.Equal(sum.Sum(nil), w.sum) {
				e.err = errOther
				return
			}
		}
	}()
	return e
}

// reads has all that is before at read back, soon. That has to have sum.
func (e *echo) reads(at int64, sum []byte) error {
	select {
	case e.upTo <- written{at, sum}:
		return nil
	case <-e.done:
		return e.err
	}
}

// end waits until all of it was.
func (e *echo) end() error {
	close(e.upTo)
	e.upTo = nil
	<-e.done
	return e.err
}

// stop ends it early, unless it ended.
func (e *echo) stop() {
	e.cancel()
	if e.upTo != nil {
		close(e.upTo)
		<-e.done
	}
}
