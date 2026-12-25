package library

import (
	"context"
	"io"
	"io/fs"
	"net"
	"sync"
	"time"

	"anicli-tui/internal/library/smb"
	"anicli-tui/internal/traffic"
)

// split serves both protocols on one port: SMB clients are known by their
// first byte, a zero that no HTTP request starts with. The others go to the
// listener it returns.
func split(ctx context.Context, ln net.Listener, files *smb.Server) net.Listener {
	web := &webListener{Listener: ln, conns: make(chan net.Conn), done: make(chan struct{})}
	go func() {
		defer web.Close()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				// Browsers connect ahead of what they may ask for.
				_ = c.SetReadDeadline(time.Now().Add(time.Minute))
				stop := context.AfterFunc(ctx, func() { _ = c.Close() })
				pc := &peekedConn{Conn: c}
				if _, err := io.ReadFull(c, pc.first[:]); err != nil || !stop() {
					_ = c.Close()
					return
				}
				pc.left = pc.first[:]
				_ = c.SetReadDeadline(time.Time{})
				if pc.first[0] == 0 {
					files.ServeConn(traffic.ConnContext(ctx, pc), pc)
					return
				}
				select {
				case web.conns <- pc:
				case <-web.done:
					_ = c.Close()
				}
			}()
		}
	}()
	return web
}

type webListener struct {
	net.Listener
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *webListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *webListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

// peekedConn is a connection whose first byte was read already.
type peekedConn struct {
	net.Conn
	first [1]byte
	left  []byte
}

// NetConn returns the connection itself.
func (c *peekedConn) NetConn() net.Conn { return c.Conn }

func (c *peekedConn) Read(p []byte) (int, error) {
	if len(c.left) > 0 {
		n := copy(p, c.left)
		c.left = c.left[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// ReadFrom keeps the kernel's shortcut for files on this disk.
func (c *peekedConn) ReadFrom(r io.Reader) (int64, error) { return io.Copy(c.Conn, r) }

// files is the library as SMB sees it.
type files struct{ s *Server }

func (f files) Stat(ctx context.Context, name string) (smb.Info, error) {
	c, err := f.s.at(ctx, name)
	return f.info(c), err
}

func (f files) info(c child) smb.Info {
	i := smb.Info{Name: c.name, Mod: c.mod}
	if c.entry != nil {
		i.Size, i.Dir = c.served(), c.dir
	}
	if i.Mod.IsZero() {
		i.Mod = f.s.started
	}
	return i
}

func (f files) List(ctx context.Context, name string) ([]smb.Info, error) {
	c, err := f.s.at(ctx, name)
	if err != nil {
		return nil, f.s.note(err)
	}
	if !c.dir {
		return nil, fs.ErrNotExist
	}
	kids, err := c.children(ctx, true)
	if err != nil {
		return nil, f.s.note(err)
	}
	out := make([]smb.Info, len(kids))
	for i, k := range kids {
		out[i] = f.info(k)
	}
	return out, nil
}

func (f files) Open(ctx context.Context, name string) (io.ReadSeekCloser, error) {
	c, err := f.s.at(ctx, name)
	if err != nil {
		return nil, f.s.note(err)
	}
	it, release, err := c.open(ctx)
	if err != nil {
		return nil, f.s.note(err)
	}
	f.s.last.Store(&c.name)
	rs, err := f.s.streams.Open(ctx, c.id, c.name, it)
	if err != nil {
		release()
		return nil, f.s.note(err)
	}
	return &released{ReadSeekCloser: rs, release: release}, nil
}

// released lets go of a file's source along with the file.
type released struct {
	io.ReadSeekCloser
	release func()
}

func (r *released) Close() error {
	defer r.release()
	return r.ReadSeekCloser.Close()
}
