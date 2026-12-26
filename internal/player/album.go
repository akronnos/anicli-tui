package player

import (
	"context"
	"io"
	"os"
	"path"
	"strings"
	"sync"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// CloudCover is the cover that came with the album in a folder of the clouds,
// nil if there is none.
func CloudCover(ctx context.Context, client *anitsu.Client, dir string) ([]byte, error) {
	return transfer.OwnCover(ctx, transfer.SongAt{Dir: strings.Trim(dir, "/"), Cloud: true, List: cloudNear(client)})
}

// RemoteCover is that of a folder of an rclone remote.
func RemoteCover(ctx context.Context, dir string, opts ResolveOptions) ([]byte, error) {
	dir = strings.TrimRight(dir, "/")
	p := archive.PathOnRemote(dir)
	return transfer.OwnCover(ctx, transfer.SongAt{Dir: path.Clean(p), List: remoteNear(strings.TrimSuffix(dir, p), opts)})
}

// Container reads the covers of the albums in a container whose contents are
// known. It is opened once there is a picture to read, and stays so for the
// others, as that takes longer than most of them do.
type Container struct {
	idx   *archive.ArchiveIndex
	opts  ResolveOptions
	ctx   context.Context // until it is closed
	close context.CancelFunc

	mu      sync.Mutex
	opening chan struct{} // closed once it is open, or couldn't be; nil if nobody tried
	pb      *archive.Playback
	err     error
}

func NewContainer(ctx context.Context, idx *archive.ArchiveIndex, opts ResolveOptions) *Container {
	c := &Container{idx: idx, opts: opts}
	c.ctx, c.close = context.WithCancel(ctx)
	return c
}

// Close may be called while a cover is read, which ends it.
func (c *Container) Close() {
	c.close()
	c.mu.Lock()
	pb := c.pb
	c.pb, c.err = nil, os.ErrClosed
	c.mu.Unlock()
	_ = pb.Close()
}

// open waits until the container is open. To give up waiting doesn't stop that:
// the next cover needs it too.
func (c *Container) open(ctx context.Context) (*archive.Playback, error) {
	c.mu.Lock()
	if c.opening == nil {
		done := make(chan struct{})
		c.opening = done
		go func() {
			defer close(done)
			pb, err := archive.OpenPlayback(c.ctx, c.idx.Target, archive.PlaybackOptions{
				Password: c.opts.Password, Index: c.idx, KnownSize: c.idx.CipherSize, RcloneBin: c.opts.RcloneBin, RcloneFlags: c.opts.RcloneFlags,
			})
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.ctx.Err() != nil {
				_ = pb.Close()
				return
			}
			if c.pb, c.err = pb, err; err != nil {
				c.opening = nil // for who tries again
			}
		}()
	}
	done := c.opening
	c.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pb, c.err
}

// Cover is that of the album in a folder, nil if there is none.
func (c *Container) Cover(ctx context.Context, dir string) ([]byte, error) {
	files := make([]inside, 0, len(c.idx.Entries))
	for _, e := range c.idx.Entries {
		if e.IsDir {
			continue
		}
		files = append(files, inside{e.Path, e.Size, func(ctx context.Context) (io.ReadCloser, error) {
			pb, err := c.open(ctx)
			if err != nil {
				return nil, err
			}
			for _, now := range pb.Entries() { // it may have changed since
				if now.Path == e.Path && now.Size == e.Size {
					return pb.OpenEntryAt(ctx, now, 0)
				}
			}
			return nil, io.ErrUnexpectedEOF
		}})
	}
	at := transfer.SongAt{Dir: path.Clean(strings.Trim(dir, "/")), Over: overContainer(c.idx.Target), List: nearInside(files)}
	return transfer.OwnCover(ctx, at)
}
