// Package backup tells what is in the user's backup: which anime, which
// seasons and episodes of them, what is there twice, and what is on the
// user's MyAnimeList but not there. Containers are named freely ("TNK",
// "COTE"), so it goes by what is inside them. That is read once and kept.
package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// File is a video inside a container.
type File struct {
	Path string `json:"p"`
	Size int64  `json:"s"`
	Was  string `json:"w,omitempty"` // where it was before it was moved inside the container
}

// Container is a .tar.enc of the backup.
type Container struct {
	Target string `json:"target"`
	Name   string `json:"name"`
	Size   int64  `json:"size"` // with its parts
	Files  []File `json:"files,omitempty"`
	Read   bool   `json:"read"`
	Err    string `json:"error,omitempty"` // why it couldn't be read
	// Away says its remote did not answer: this is from the last time.
	Away bool `json:"away,omitempty"`
	// Found counts the files found so far in one that is slow to read: made
	// by an early version, it has no index.
	Found int `json:"-"`

	sign  string
	first int64 // the size of its first file
}

// Options says where the backup is and how to open it.
type Options struct {
	Remote      string // its default remote; the others come along
	Password    string
	RcloneBin   string
	RcloneFlags []string
	Refresh     bool // read every container again
	// OnRead is called with the containers so far, from the listing on, as
	// each is read and, now and then, while one takes long. Calls don't
	// overlap, and the slice is the callee's.
	OnRead func(done, total int, sofar []Container)
}

const parallelReads = 3

// tellSlow is how often a container that is slow to read says how it goes.
const tellSlow = 5 * time.Second

// kept is what is known of a container between runs.
type kept struct {
	Sign  string `json:"sign"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Files []File `json:"files"`
}

var cacheMu sync.Mutex

func cachePath() string { return filepath.Join(config.CacheDir(), "backup.json") }

func load() map[string]kept {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	out := make(map[string]kept)
	if raw, err := os.ReadFile(cachePath()); err == nil && json.Unmarshal(raw, &out) != nil {
		return make(map[string]kept)
	}
	return out
}

// save keeps the containers that were read. Those that weren't stay as they
// were, except the ones that are gone.
func save(cs []Container, before map[string]kept) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	out := make(map[string]kept, len(cs))
	for _, c := range cs {
		if c.Read && !c.Away {
			out[c.Target] = kept{Sign: c.sign, Name: c.Name, Size: c.Size, Files: c.Files}
		} else if k, ok := before[c.Target]; ok {
			out[c.Target] = k
		}
	}
	if raw, err := json.Marshal(out); err == nil {
		_ = config.WriteFileSecure(cachePath(), raw)
	}
}

// Forget drops containers that were deleted from what is kept between runs.
func Forget(targets []string) {
	known := load()
	n := len(known)
	for _, t := range targets {
		delete(known, t)
	}
	if len(known) == n {
		return
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if raw, err := json.Marshal(known); err == nil {
		_ = config.WriteFileSecure(cachePath(), raw)
	}
}

// Known is the backup as it was when last read, without asking anyone.
func Known() []Container {
	var out []Container
	for t, k := range load() {
		out = append(out, Container{Target: t, Name: k.Name, Size: k.Size, Files: k.Files, Read: true, sign: k.Sign})
	}
	slices.SortFunc(out, func(a, b Container) int { return cmp.Compare(a.Target, b.Target) })
	return out
}

// KnownAt is when the backup was last read, or zero.
func KnownAt() time.Time {
	if fi, err := os.Stat(cachePath()); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// signature changes whenever a container does.
func signature(e archive.RemoteEntry) string {
	var b strings.Builder
	for _, f := range append([]archive.RemoteEntry{e}, e.Parts...) {
		fmt.Fprintf(&b, "%s|%d|%d|", f.RemotePath, f.ModTime.Unix(), f.Size)
	}
	return b.String()
}

// Scan lists the backup and reads the containers that are new or changed. A
// container that can't be read has an Err. The warning is about remotes that
// didn't answer.
func Scan(ctx context.Context, opts Options) (cs []Container, warning string, err error) {
	entries, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: opts.Remote, Recursive: true, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
	var partial *archive.PartialError
	errors.As(err, &partial)
	if warning, err = archive.Partial(err); err != nil {
		return nil, "", err
	}
	before := load()
	var todo []int
	listed := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		c := Container{Target: e.RemotePath, Name: e.Name, Size: e.Size, first: e.Size, sign: signature(e)}
		for _, p := range e.Parts {
			c.Size += p.Size
		}
		listed[c.Target] = true
		if k, ok := before[c.Target]; ok && k.Sign == c.sign && !opts.Refresh {
			c.Files, c.Read = k.Files, true
		} else {
			todo = append(todo, len(cs))
		}
		cs = append(cs, c)
	}
	if partial != nil {
		for _, c := range Known() {
			away := slices.ContainsFunc(partial.Remotes, func(r string) bool { return strings.HasPrefix(c.Target, r) })
			if away && !listed[c.Target] {
				c.Away = true
				cs = append(cs, c)
			}
		}
	}

	var mu sync.Mutex
	done := 0
	tell := func() {
		if opts.OnRead != nil {
			opts.OnRead(done, len(todo), slices.Clone(cs))
		}
	}
	tell()
	slots := make(chan struct{}, parallelReads)
	var wg sync.WaitGroup
	for _, i := range todo {
		target, size := cs[i].Target, cs[i].first
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			last := time.Now()
			files, err := read(ctx, target, size, false, opts, func(found int) {
				if time.Since(last) < tellSlow {
					return
				}
				last = time.Now()
				mu.Lock()
				defer mu.Unlock()
				cs[i].Found = found
				tell()
			})
			if ctx.Err() != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			cs[i].Found = 0
			if done++; err != nil {
				cs[i].Err = err.Error()
			} else {
				cs[i].Files, cs[i].Read = files, true
				save(cs, before) // a slow one must not cost the others
			}
			tell()
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return cs, warning, err
	}
	save(cs, before)
	return cs, warning, nil
}

// read lists the videos inside a container, or alone in just that file of it.
func read(ctx context.Context, target string, size int64, alone bool, opts Options, onFound func(files int)) ([]File, error) {
	if opts.Password == "" {
		return nil, i18n.Error("the password is missing")
	}
	idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: opts.Password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, KnownSize: size, Once: true, Alone: alone,
		OnEntry: func(n int, _ crypto.TarEntryMeta) { onFound(n) }})
	switch {
	case errors.Is(err, crypto.ErrInvalidPadding), errors.Is(err, crypto.ErrInvalidHeader):
		return nil, i18n.Error("another password, or the file is incomplete")
	case err != nil:
		return nil, err
	}
	files := []File{}
	for _, e := range idx.Entries {
		if !e.IsDir && transfer.IsVideoFile(e.Path) {
			files = append(files, File{Path: strings.Trim(strings.ReplaceAll(e.Path, "\\", "/"), "/"), Size: e.Size, Was: e.Was})
		}
	}
	return files, nil
}
