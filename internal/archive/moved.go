package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

// Files of the backup move from one of its remotes to another (Move), from
// this computer or from elsewhere, while something reads them, and what was
// kept of them earlier (a list, where the user stopped watching) has their
// old paths. A file that isn't where it was is therefore looked for on the
// other remotes, and read on from there.

const (
	movedWait  = 20 * time.Second // the longest that a file is looked for
	movedAgain = 30 * time.Second // before it is looked for again
)

// serveError is an HTTP answer of an rclone that isn't what was asked.
type serveError struct {
	status int
	reason string // `rclone rcd` may give one
}

func (e serveError) Error() string {
	if e.reason != "" {
		return "rclone: " + cleanStderrLine(e.reason)
	}
	return fmt.Sprintf("rclone serve HTTP %d", e.status)
}

func answerError(resp *http.Response) serveError {
	e := serveError{status: resp.StatusCode}
	var said struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&said) == nil {
		e.reason = said.Error
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10) // the connection is used again
	return e
}

// isGone reports whether err says that a file isn't there.
func isGone(err error) bool {
	var st serveError
	return errors.As(err, &st) && st.status == http.StatusNotFound || isNotFound(err)
}

// movedTo returns the file that was at target, if it isn't there any more and
// another of the backup's remotes has it. size is 0 if it isn't known.
func movedTo(ctx context.Context, target string, size int64, rcloneBin string, rcloneFlags []string) (at RemoteEntry, ok bool) {
	places := onEachRemote(target)
	if len(places) < 2 {
		return at, false
	}
	ctx, cancel := context.WithTimeout(ctx, movedWait)
	defer cancel()
	dir, _ := SplitRemoteParent(target)
	// What some remote doesn't answer can't be found there: that is all.
	entries, _ := ListRemote(ctx, ListOptions{RemoteDir: dir, IncludeAll: true, Fresh: true, RcloneBin: rcloneBin, RcloneFlags: rcloneFlags})
	for _, e := range entries {
		for _, f := range append([]RemoteEntry{e}, e.Parts...) {
			switch {
			case f.IsDir:
			case f.RemotePath == target:
				return RemoteEntry{}, false // it is there: what is wrong is something else
			case !ok && slices.Contains(places, f.RemotePath) && (size <= 0 || f.Size == size):
				at, ok = f, true
			}
		}
	}
	return at, ok
}

// live is what s is read from now.
func (s *RemoteSource) live() *RemoteSource {
	for n := s.next.Load(); n != nil; n = s.next.Load() {
		s = n
	}
	return s
}

// follow has s go on from another remote if its file was moved there, after a
// read of it failed with err. Besides errors that say that it is gone, the
// second in a row makes it look: a server that still knows a file that is
// gone starts to send it.
func (s *RemoteSource) follow(ctx context.Context, err error) bool {
	failed := s.failed.Add(1)
	if s.localFile != nil || !isGone(err) && failed < 2 || len(onEachRemote(s.target)) < 2 {
		return false
	}
	s.moving.Lock()
	defer s.moving.Unlock()
	if s.next.Load() != nil { // another read found it
		return true
	}
	if s.closed || ctx.Err() != nil || time.Since(s.looked) < movedAgain {
		return false
	}
	at, ok := movedTo(ctx, s.target, s.size, s.rcloneBin, s.rcloneFlags)
	if ok {
		next, err := openRemoteSource(ctx, at.RemotePath, s.rcloneBin, s.rcloneFlags, s.size, s.mode)
		if err == nil && s.sameEnds(ctx, next) {
			s.next.Store(next)
			return true
		}
		if err == nil {
			_ = next.Close()
		}
	}
	if ctx.Err() == nil {
		s.looked = time.Now()
	}
	return false
}

// sameEnds reports whether o has what s was opened with, the start or the end
// of the file, which for a container only its copies have.
func (s *RemoteSource) sameEnds(ctx context.Context, o *RemoteSource) bool {
	s.cacheMu.RLock()
	head, tail, tailOff := s.headCache[:min(len(s.headCache), int(serveProbeBytes))], s.tailCache, s.tailOff
	s.cacheMu.RUnlock()
	has := func(want []byte, off int64) bool {
		got := make([]byte, len(want))
		n, _ := o.ReadAtContext(ctx, got, off)
		return slices.Equal(got[:n], want)
	}
	return has(head, 0) && has(tail, tailOff)
}
