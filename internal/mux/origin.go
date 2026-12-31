package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// How long the check waits for a source. A torrent takes a while to find peers,
// and a slow one longer still for the fonts of an episode, so what counts is
// whether something comes. Tests change these.
var (
	readIdle = 3 * time.Minute  // with nothing coming
	readMost = 15 * time.Minute // in all, each time that something is read
)

// origin is what files are read from: a folder, a container or a torrent.
type origin struct {
	sess   *player.Session
	came   atomic.Int64          // how much was read of all its files
	there  []func() int64        // of a torrent, how much is there of each
	silent atomic.Pointer[error] // why the check gave up on it, if nothing came at all
}

// count has what is read of it counted.
func (o *origin) count(it *player.Item, came *atomic.Int64) {
	add := func(n int) {
		came.Add(int64(n))
		o.came.Add(int64(n))
	}
	if it.OnDisk != nil {
		o.there = append(o.there, it.OnDisk)
	}
	if open := it.OpenAt; open != nil {
		it.OpenAt = func(ctx context.Context, off int64) (io.ReadCloser, error) {
			r, err := open(ctx, off)
			if err != nil {
				return nil, err
			}
			return countedReader{r, add}, nil
		}
	}
	if open := it.OpenSeeker; open != nil {
		it.OpenSeeker = func(ctx context.Context) (io.ReadSeekCloser, error) {
			r, err := open(ctx)
			if err != nil {
				return nil, err
			}
			return countedSeeker{countedReader{r, add}, r}, nil
		}
	}
}

type countedReader struct {
	io.ReadCloser
	add func(int)
}

func (r countedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.add(n)
	return n, err
}

type countedSeeker struct {
	countedReader
	io.Seeker
}

// gave reports whether anything came of it. A torrent has it before it can be
// read, which takes a whole piece.
func (o *origin) gave() bool {
	return o.came.Load() > 0 || slices.ContainsFunc(o.there, func(there func() int64) bool { return there() > 0 })
}

// gaveUp is why nothing of it is waited for any more in this check, or nil: with
// a torrent that nobody has, each episode would take as long to find that out.
func (o *origin) gaveUp() error {
	if err := o.silent.Load(); err != nil && !o.gave() {
		return *err
	}
	return nil
}

// explain adds to err, for which something couldn't be read, what the source
// says of itself, and gives it up if nothing came.
func (o *origin) explain(err error) error {
	late := errors.Is(err, context.DeadlineExceeded)
	st := o.sess.Stats()
	if st.Trouble != "" {
		err = fmt.Errorf("%w: %s", err, st.Trouble)
	} else if late && st.Source != "" {
		err = fmt.Errorf("%w (%s)", err, st.Source)
	}
	if late && !o.gave() {
		o.silent.Store(&err)
	}
	return err
}

// within returns a context for reading f in the check, which ends when that
// takes too long. A local file is there or isn't.
func (f *file) within(ctx context.Context) (context.Context, context.CancelFunc) {
	if f.item.Source == player.SourceLocal {
		return transfer.NoLongerThan(ctx, readIdle)
	}
	return transfer.WhileItComes(ctx, f.progress, readIdle, readMost)
}

// progress changes for as long as something comes of f: what is read of it, and
// what is there of a piece that can't be read yet.
func (f *file) progress() int64 {
	n := f.came.Load()
	if f.item.OnDisk != nil {
		n += f.item.OnDisk()
	}
	return n
}

// Missed reports whether something of the job couldn't be read, which ReadAgain
// may do: a source, or the audio that tells how to put it in step.
func (j *Job) Missed() bool {
	if j.lost != nil {
		return true
	}
	for _, m := range j.synced {
		if passing(m.err) {
			return true
		}
	}
	return false
}

// mayPass reports whether that is likely to go away by itself.
func (j *Job) mayPass() bool { return j.Missed() && (j.lost == nil || passing(j.read)) }

// passing reports whether err is for lack of time or of memory.
func passing(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || childproc.Killed(err)
}
