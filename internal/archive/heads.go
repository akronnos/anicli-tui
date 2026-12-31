package archive

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
)

// Heads reads how each of the files named names, inside the container target,
// begins: up to n bytes, and nothing after them. The container is opened once
// for all, and an error is about that. Else on is told of each file, one at a
// time.
func Heads(ctx context.Context, target string, names []string, n int64, opts PeekOptions, on func(name string, head []byte, err error)) error {
	c, err := openContainer(ctx, target, containerOptions{PeekOptions: opts})
	if err != nil {
		return err
	}
	defer c.Close()
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, aheadAtOnce)
	)
	for _, name := range names {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			head, err := c.head(ctx, name, n)
			mu.Lock()
			defer mu.Unlock()
			on(name, head, err)
		})
	}
	wg.Wait()
	return nil
}

// Matroska tells its tracks at the start of a file. Subtitles with their styles may make
// that some hundreds of KB long.
const (
	headerSize = 128 << 10
	headerMost = 4 << 20
)

// Headers reads what each of the videos named names, inside the container target,
// says of its tracks. Their beginnings tell, as Heads reads them, and are read again
// where they end too soon. Those that then aren't enough are looked into one after the
// other, which takes longer. An error is about the container, and on is told of each
// file, one at a time.
func Headers(ctx context.Context, target string, names []string, opts RemoteInspectOptions, enough func(inspect.VideoInfo) bool, on func(name string, info inspect.VideoInfo, err error)) error {
	var odd []string // they aren't Matroska, or tell their tracks further on
	for n := int64(headerSize); len(names) > 0; {
		var short []string
		need := int64(0)
		err := Heads(ctx, target, names, n, PeekOptions{Password: opts.Password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Once: true},
			func(name string, head []byte, err error) {
				if err != nil {
					on(name, inspect.VideoInfo{}, err)
					return
				}
				info, err := inspect.ParseMKVHeader(head, 0)
				all := n + info.Missing
				switch {
				case err == nil && enough(info):
					on(name, info, nil)
				case info.Missing > 0 && n == headerSize && all <= headerMost:
					short, need = append(short, name), max(need, all)
				default:
					odd = append(odd, name)
				}
			})
		if err != nil {
			return err
		}
		names, n = short, need
	}
	for _, name := range odd {
		info, idx, err := InspectRemoteEntry(ctx, target, name, opts)
		opts.Index = idx
		on(name, info, err)
	}
	return nil
}

func (c *container) head(ctx context.Context, name string, n int64) ([]byte, error) {
	i := slices.IndexFunc(c.Index.Entries, func(e crypto.TarEntryMeta) bool { return !e.IsDir && entryKey(e.Path) == entryKey(name) })
	if i < 0 {
		return nil, i18n.Errorf("no file matches %q in the container", strings.Trim(name, "/"))
	}
	e := c.Index.Entries[i]
	s, err := c.request(ctx, span{e.Part, e.DataOffset, e.DataOffset + min(n, e.Size)}, nil, nil)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return io.ReadAll(s)
}
