package transfer

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

// StartHTTPReadSeekerServer starts an ephemeral loopback HTTP server on
// 127.0.0.1 serving content returned by openRS with full HTTP Range support
// (via net/http.ServeContent) so FFmpeg/FFprobe can read remote/archive/torrent
// streams without staging duplicate raw files on disk.
func StartHTTPReadSeekerServer(
	ctx context.Context,
	filename string,
	size int64,
	openRS func(ctx context.Context) (io.ReadSeeker, error),
) (mediaURL string, closeFn func(), err error) {
	if openRS == nil {
		return "", nil, i18n.Error("nil ReadSeeker source for the loopback HTTP server")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, i18n.Errorf("start loopback HTTP listener: %w", err)
	}

	var tokBuf [12]byte
	_, _ = rand.Read(tokBuf[:])
	token := hex.EncodeToString(tokBuf[:])

	base := paths.SafeName(path.Base(strings.ReplaceAll(filename, "\\", "/")))
	if base == "" {
		base = "input.mkv"
	}
	safeExt := strings.ToLower(path.Ext(base))
	switch safeExt {
	case ".mkv", ".mp4", ".m4v", ".avi", ".webm", ".mov", ".ts", ".m2ts", ".mpg", ".mpeg", ".flv", ".wmv", ".ogm":
	default:
		safeExt = ".mkv"
	}
	routePath := "/" + token + "/media" + safeExt

	// Use a direct HandlerFunc instead of http.ServeMux so Go 1.22+ pattern
	// syntax (e.g. `{...}` in torrent/anime filenames) can never panic.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != routePath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if ctx.Err() != nil {
			http.Error(w, "cancelled", http.StatusServiceUnavailable)
			return
		}
		rs, oerr := openRS(r.Context())
		if oerr != nil {
			http.Error(w, oerr.Error(), http.StatusBadGateway)
			return
		}
		if rs == nil {
			http.Error(w, "empty stream reader", http.StatusBadGateway)
			return
		}
		if cl, ok := rs.(io.Closer); ok {
			defer cl.Close()
		}
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, base, time.Time{}, rs)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // what is read is a part of its transfer
	}

	var closeOnce sync.Once
	closed := make(chan struct{})
	cleanup := func() {
		closeOnce.Do(func() {
			close(closed)
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(sctx)
			_ = ln.Close()
		})
	}
	// Shut down with ctx, but stop waiting once closed: callers open one input
	// per video under a context that outlives them all.
	go func() {
		select {
		case <-ctx.Done():
			cleanup()
		case <-closed:
		}
	}()
	go func() {
		_ = srv.Serve(ln)
	}()

	u := fmt.Sprintf("http://%s%s", ln.Addr().String(), routePath)
	return u, cleanup, nil
}

// StartReaderAtHTTPInput exposes a thread-safe io.ReaderAt of exact known size
// over a loopback HTTP Range server (e.g., decrypted .tar.enc slices).
// When ra implements inspect.ContextReaderAt, incoming HTTP request cancellations
// propagate immediately into range fetches.
func StartReaderAtHTTPInput(ctx context.Context, filename string, ra io.ReaderAt, size int64) (string, func(), error) {
	if ra == nil {
		return "", nil, i18n.Error("nil ReaderAt for the HTTP server")
	}
	cra, isCtxRA := ra.(inspect.ContextReaderAt)
	return StartHTTPReadSeekerServer(ctx, filename, size, func(reqCtx context.Context) (io.ReadSeeker, error) {
		if isCtxRA {
			return io.NewSectionReader(&readerAtCtxAdapter{ctx: reqCtx, ra: cra}, 0, size), nil
		}
		return io.NewSectionReader(ra, 0, size), nil
	})
}

type readerAtCtxAdapter struct {
	ctx context.Context
	ra  inspect.ContextReaderAt
}

func (a *readerAtCtxAdapter) ReadAt(p []byte, off int64) (int, error) {
	return a.ra.ReadAtContext(a.ctx, p, off)
}

// StartStreamHTTPInput exposes any offset-seekable sequential stream over an
// ephemeral loopback HTTP Range server backed by a 512 KiB buffered reader
// with automatic forward drain and stream repositioning on seeks.
func StartStreamHTTPInput(
	ctx context.Context,
	filename string,
	totalSize int64,
	openAt func(reqCtx context.Context, offset int64) (io.ReadCloser, error),
) (string, func(), error) {
	if openAt == nil {
		return "", nil, i18n.Error("nil openAt function for the HTTP input")
	}
	return StartHTTPReadSeekerServer(ctx, filename, totalSize, func(reqCtx context.Context) (io.ReadSeeker, error) {
		return NewSeekableStreamReader(reqCtx, totalSize, 512*1024, openAt), nil
	})
}

// StartRemoteHTTPInput exposes an Anitsu Cloud remote file over an ephemeral
// loopback HTTP Range server backed by a buffered sequential stream reader
// with automatic Range repositioning on seeks.
func StartRemoteHTTPInput(ctx context.Context, client *anitsu.Client, remotePath string, totalSize int64) (string, func(), error) {
	if client == nil {
		return "", nil, i18n.Error("nil Anitsu client for the HTTP input")
	}
	if totalSize <= 0 {
		pr, err := client.Probe(ctx, remotePath)
		if err != nil {
			return "", nil, i18n.Errorf("probe HTTP input %s: %w", remotePath, err)
		}
		totalSize = pr.Total
	}
	return StartStreamHTTPInput(ctx, remotePath, totalSize, func(reqCtx context.Context, off int64) (io.ReadCloser, error) {
		return OpenWithIdleTimeout(reqCtx, func(bodyCtx context.Context) (io.ReadCloser, error) {
			return client.OpenDownloadFrom(bodyCtx, remotePath, off)
		})
	})
}

// idleTimeoutBody fails a Read that gets no bytes for GetReadIdleTimeout with
// ErrReadIdleTimeout, as every other remote download path does. Without it a
// server that stops sending keeps ffmpeg waiting forever: ffmpeg's HTTP input
// has no read timeout. With it the loopback reply breaks off and ffmpeg asks
// again from that offset.
type idleTimeoutBody struct {
	ctx    context.Context // the loopback request's: cancelled when ffmpeg goes away
	body   io.ReadCloser
	cancel context.CancelFunc // cancels the upstream request alone
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	return ReadOnceWithIdleTimeout(b.ctx, b.body, b.cancel, p, GetReadIdleTimeout())
}

func (b *idleTimeoutBody) Close() error {
	b.cancel()
	return b.body.Close()
}

// NewSeekableStreamReader wraps a sequential offset-openable stream with
// buffering, small-gap forward draining (<=256 KiB), and lazy Range repositioning
// on seeks, implementing io.ReadSeekCloser.
func NewSeekableStreamReader(
	ctx context.Context,
	totalSize int64,
	bufSize int,
	openAt func(ctx context.Context, offset int64) (io.ReadCloser, error),
) io.ReadSeekCloser {
	if bufSize <= 0 {
		bufSize = 256 * 1024
	}
	return &remoteRangeReadSeeker{
		ctx:     ctx,
		openAt:  openAt,
		size:    totalSize,
		bufSize: bufSize,
	}
}

type remoteRangeReadSeeker struct {
	ctx       context.Context
	openAt    func(ctx context.Context, offset int64) (io.ReadCloser, error)
	size      int64
	bufSize   int
	pos       int64
	streamPos int64
	rc        io.ReadCloser
	br        *bufio.Reader
}

func (r *remoteRangeReadSeeker) closeStream() {
	if r.rc != nil {
		_ = r.rc.Close()
		r.rc = nil
	}
	r.br = nil
}

func (r *remoteRangeReadSeeker) Close() error {
	r.closeStream()
	return nil
}

func (r *remoteRangeReadSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.pos + offset
	case io.SeekEnd:
		if r.size < 0 {
			return 0, i18n.Error("unknown size for SeekEnd")
		}
		next = r.size + offset
	default:
		return 0, i18n.Error("invalid whence")
	}
	if next < 0 {
		return 0, i18n.Error("negative offset in remoteRangeReadSeeker")
	}
	r.pos = next
	return r.pos, nil
}

func (r *remoteRangeReadSeeker) Read(p []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, r.ctx.Err()
	}
	if r.size >= 0 && r.pos >= r.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	const maxForwardDrain = 256 * 1024
	if r.br != nil && r.pos != r.streamPos {
		delta := r.pos - r.streamPos
		if delta > 0 && delta <= maxForwardDrain {
			n, err := io.CopyN(io.Discard, r.br, delta)
			r.streamPos += n
			if err != nil {
				r.closeStream()
			}
		} else {
			r.closeStream()
		}
	}

	if r.br == nil {
		rc, err := r.openAt(r.ctx, r.pos)
		if err != nil {
			return 0, err
		}
		r.rc = rc
		r.br = bufio.NewReaderSize(rc, r.bufSize)
		r.streamPos = r.pos
	}

	readBuf := p
	if r.size >= 0 {
		if rem := r.size - r.pos; int64(len(readBuf)) > rem {
			readBuf = p[:int(rem)]
		}
	}
	n, err := r.br.Read(readBuf)
	r.pos += int64(n)
	r.streamPos += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		r.closeStream()
	}
	return n, err
}
