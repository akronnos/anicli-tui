package releases

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
)

// header is what a file of the backup says of its own picture.
type header struct {
	Height int    `json:"height"`
	Codec  string `json:"codec"`
}

// headers are those read so far, by headerKey.
type headers map[string]header

// headerKey tells a file by its path and size, so that it is still known once
// its container was moved, joined or copied.
func headerKey(f backup.File) string { return strconv.FormatInt(f.Size, 10) + "|" + f.Path }

func headersPath() string { return filepath.Join(config.CacheDir(), "headers.json") }

func loadHeaders() headers {
	out := make(headers)
	if raw, err := os.ReadFile(headersPath()); err != nil || json.Unmarshal(raw, &out) != nil {
		return make(headers)
	}
	return out
}

// made tells how a version was made: by its header if it was read, or else by
// its names.
func (h headers) made(s *backup.Share) Made {
	m := howMade(s.Files())
	if k, ok := h[headerKey(middle(s.Files()))]; ok {
		m.Height, m.Codec = k.Height, k.Codec
	}
	return m
}

// inside is a file of a container.
type inside struct {
	container string
	file      backup.File
}

// doubt is a file to read for the verdict about a season.
type doubt struct {
	mal int64
	inside
}

const (
	headSize   = 128 << 10 // where Matroska tells its tracks
	lookAtOnce = 3         // containers: each may be an rclone
)

// worst is m if all that it doesn't tell were for the worse: a small picture,
// in a codec that needs the most bits.
func (m Made) worst() Made {
	m.Height, m.Codec = cmp.Or(m.Height, 480), cmp.Or(m.Codec, "MPEG-2")
	return m
}

// LookOptions says how to open the containers of the backup.
type LookOptions struct {
	Password    string
	RcloneBin   string
	RcloneFlags []string
	FFmpegBin   string
	// On is told how many files were read, of how many.
	On func(done, total int)

	only map[int64]bool // seasons, by MAL number; nil is all
}

// Unsure is how many seasons could be better than what their names tell, or
// worse, so that a release for them may be missing or be there for nothing.
func (u *Upgrades) Unsure() int { return len(u.unsure) }

// LookInside reads the headers of the files of r that u, which FindUpgrades
// found, is unsure about, and returns what comes of it. Each is only read
// once: what they say is kept. Those that couldn't be read go by their names,
// and the error is about them.
func LookInside(ctx context.Context, r *backup.Report, u *Upgrades, opts LookOptions) (*Upgrades, error) {
	var (
		mu          sync.Mutex
		tried       = make(map[inside]bool)
		done, total int
		failed      int
		first       error
	)
	tell := func(in inside, h header, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			keepHeader(in.file, h)
		} else if ctx.Err() == nil {
			if failed++; first == nil {
				first = err
			}
		}
		if done++; opts.On != nil {
			opts.On(done, total)
		}
	}
	for ctx.Err() == nil {
		// Of a season in several versions, the next best may be unsure too.
		todo := make(map[string][]backup.File)
		for _, d := range u.unsure {
			if in := d.inside; !tried[in] && (opts.only == nil || opts.only[d.mal]) {
				tried[in] = true
				total++
				todo[in.container] = append(todo[in.container], in.file)
			}
		}
		if len(todo) == 0 {
			break
		}
		var wg sync.WaitGroup
		slots := make(chan struct{}, lookAtOnce)
		for container, files := range todo {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				lookInto(ctx, container, files, opts, tell)
			})
		}
		wg.Wait()
		if now, _ := FindUpgrades(ctx, r, false); now != nil {
			u = now
		}
	}
	if failed > 0 {
		return u, fmt.Errorf("%s: %w", i18n.N(failed, "file couldn't be read, and goes by its name", "files couldn't be read, and go by their names"), inOneLine{first})
	}
	return u, ctx.Err()
}

// inOneLine is an error without the many lines that rclone and ffprobe may say
// of it.
type inOneLine struct{ error }

func (e inOneLine) Unwrap() error { return e.error }

func (e inOneLine) Error() string {
	const long = 160
	s := []rune(strings.Join(strings.Fields(e.error.Error()), " "))
	if len(s) > long {
		return string(s[:long]) + "…"
	}
	return string(s)
}

// lookInto reads the headers of files, which are in container.
func lookInto(ctx context.Context, container string, files []backup.File, opts LookOptions, tell func(inside, header, error)) {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Path
	}
	var odd []backup.File
	err := archive.Heads(ctx, container, names, headSize, archive.PeekOptions{Password: opts.Password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Once: true},
		func(name string, head []byte, err error) {
			f := files[slices.Index(names, name)]
			if err != nil {
				tell(inside{container, f}, header{}, err)
				return
			}
			info, _ := inspect.ParseMKVHeader(head, f.Size)
			if h, ok := headerOf(info); ok {
				tell(inside{container, f}, h, nil)
			} else { // it isn't Matroska, or tells its tracks further on
				odd = append(odd, f)
			}
		})
	if err != nil {
		for _, f := range files {
			tell(inside{container, f}, header{}, err)
		}
		return
	}
	var idx *archive.ArchiveIndex
	for _, f := range odd {
		info, now, err := archive.InspectRemoteEntry(ctx, container, f.Path, archive.RemoteInspectOptions{Password: opts.Password, Index: idx, FFprobeBin: opts.FFmpegBin, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
		idx = now
		h, ok := headerOf(info)
		if err == nil && !ok {
			err = i18n.Errorf("%q doesn't say how its picture is", f.Path)
		}
		tell(inside{container, f}, h, err)
	}
}

func headerOf(info inspect.VideoInfo) (header, bool) {
	if len(info.Video) == 0 {
		return header{}, false
	}
	v := info.Video[0]
	if strings.Contains(v.Codec, "VFW") { // an AVI's way, which only ffprobe sees through
		return header{}, false
	}
	h := header{v.Height, cmp.Or(inspect.NormalizeVideoCodec(v.Codec), v.Codec)}
	if h.Codec == "H.264" {
		h.Codec = "AVC" // as the names of releases have it
	}
	return h, h.Height > 0 && h.Codec != ""
}

func keepHeader(f backup.File, h header) {
	upgradesMu.Lock()
	defer upgradesMu.Unlock()
	known := loadHeaders()
	known[headerKey(f)] = h
	if raw, err := json.Marshal(known); err == nil {
		_ = config.WriteFileSecure(headersPath(), raw)
	}
}
