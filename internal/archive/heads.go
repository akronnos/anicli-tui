package archive

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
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
