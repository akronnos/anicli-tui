package anitsu

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/auth"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
)

const (
	DefaultBase = "https://nuvem.twicestans.moe"
	UserAgent   = "AniCLI/1.0"
)

var (
	ErrUnauthorized = i18n.Error("session expired or not signed in")
	ErrRangeIgnored = i18n.Error("the server ignored the Range header")
)

type FileInfo struct {
	Name        string  `json:"name"`
	IsDirectory bool    `json:"is_directory"`
	Size        int64   `json:"size"`
	Modified    string  `json:"modified"`
	Extension   *string `json:"extension"`
}

type DirectoryListing struct {
	Path   string     `json:"path"`
	Parent *string    `json:"parent"`
	Files  []FileInfo `json:"files"`
}

type SearchResult struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type SearchResponse struct {
	Query   string         `json:"query"`
	Results []SearchResult `json:"results"`
}

type ProbeResult struct {
	Total   int64
	Partial bool
}

type RemoteFile struct {
	RemotePath string
	Size       int64
}

type StatusError struct {
	Status int
	Detail string
}

func (e *StatusError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Detail)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

func (e *StatusError) Is(target error) bool {
	return target == ErrUnauthorized && e.Status == http.StatusUnauthorized
}

// Client is a high-performance, concurrency-safe Anitsu Cloud client.
type Client struct {
	base         string
	worldsubBase string
	publicGDI    bool
	apiHTTP      *http.Client
	dlHTTP       *http.Client
	playHTTP     *http.Client // media players (OpenPlaybackFrom); nil: dlHTTP

	pace pace // of the listings and searches
	kept keptSongs

	mu      sync.RWMutex
	session auth.Session
	cookie  string
	persist bool
	// refresh exchanges the session's refresh token; nil means auth.Refresh.
	// Tests swap in a fake so no real auth server is contacted.
	refresh func(context.Context, auth.Session) (auth.Session, error)
}

// NewTunedTransport returns a tuned HTTP/2-enabled transport suitable for small
// metadata/API JSON calls.
func NewTunedTransport(disableCompression bool) *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       64 * 1024,
		DisableCompression:    disableCompression,
	}
}

// NewDownloadTransport forces HTTP/1.1 multi-connection parallelism for bulk
// Range transfers. Disabling HTTP/2 prevents all N parallel Range goroutines
// from being multiplexed onto a single TCP connection (which bottlenecks peak
// throughput and is prone to HTTP/2 flow-control / GOAWAY stalls after ~1-2 GiB).
func NewDownloadTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       45 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       64 * 1024,
		DisableCompression:    true,
	}
}

// NewPlaybackTransport is for a media player streaming one file, and
// speaks HTTP/2 when the server offers it. A player drops its request on
// every seek and every subtitle or audio track switch. Over HTTP/1.1 that
// closes the connection (the body was not read to its end), so the next
// request pays the TCP and TLS handshakes and TCP slow start again: 2-4 s
// to resume at a 210 ms round trip. Over HTTP/2 it only resets the stream,
// and the next request rides the warm connection: about 0.4 s. Pings check
// an idle connection, so a dead one (network change, sleep) is dropped
// instead of holding every request multiplexed on it. Bulk downloads keep
// NewDownloadTransport.
func NewPlaybackTransport() *http.Transport {
	t := NewTunedTransport(true)
	t.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: 10 * time.Second,
		PingTimeout:     5 * time.Second,
	}
	return t
}

// NewClientWithCookie creates a Client with a fixed cookie (handy for tests).
func NewClientWithCookie(base, cookie string) (*Client, error) {
	if cookie == "" || strings.ContainsAny(cookie, "\r\n") {
		return nil, i18n.Error("invalid session cookie")
	}
	if base == "" {
		base = DefaultBase
	}
	return &Client{
		base:     strings.TrimRight(base, "/"),
		apiHTTP:  &http.Client{Transport: NewTunedTransport(false), Timeout: 30 * time.Second},
		dlHTTP:   &http.Client{Transport: NewDownloadTransport()},
		playHTTP: &http.Client{Transport: NewPlaybackTransport()},
		cookie:   cookie,
	}, nil
}

// NewClientWithSession creates a Client backed by a Supabase session with
// automatic refresh and persistence.
func NewClientWithSession(base string, session auth.Session, persist bool) (*Client, error) {
	if base == "" {
		base = DefaultBase
	}
	cookie, err := auth.CookieFromSession(session)
	if err != nil {
		return nil, err
	}
	return &Client{
		base:     strings.TrimRight(base, "/"),
		apiHTTP:  &http.Client{Transport: NewTunedTransport(false), Timeout: 30 * time.Second},
		dlHTTP:   &http.Client{Transport: NewDownloadTransport()},
		playHTTP: &http.Client{Transport: NewPlaybackTransport()},
		session:  session,
		cookie:   cookie,
		persist:  persist,
	}, nil
}

// NewPublicClient creates a sessionless Client for public endpoints such as World Cloud.
func NewPublicClient(base string) *Client {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		b = DefaultWorldsubBase
	}
	wsBase := b
	publicGDI := true
	if strings.Contains(strings.ToLower(b), "twicestans") {
		wsBase = DefaultWorldsubBase
		publicGDI = false
	}
	return &Client{
		base:         b,
		worldsubBase: wsBase,
		publicGDI:    publicGDI,
		apiHTTP:      &http.Client{Transport: NewTunedTransport(false), Timeout: 30 * time.Second},
		dlHTTP:       &http.Client{Transport: NewDownloadTransport()},
		playHTTP:     &http.Client{Transport: NewPlaybackTransport()},
	}
}

// SetWorldsubBase overrides the base URL used for World Cloud requests (handy for tests).
func (c *Client) SetWorldsubBase(base string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.worldsubBase = strings.TrimRight(strings.TrimSpace(base), "/")
}

// IsPublicOnly reports whether the client has no Anitsu session/cookie configured.
func (c *Client) IsPublicOnly() bool {
	if c == nil {
		return true
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session == nil && c.cookie == ""
}

func (c *Client) Base() string { return c.base }

// CloseIdleDownloads drops idle download sockets (useful when recovering from
// a stalled connection so retries dial a fresh TCP path).
func (c *Client) CloseIdleDownloads() {
	if c != nil && c.dlHTTP != nil {
		c.dlHTTP.CloseIdleConnections()
	}
}

func (c *Client) getCookie(ctx context.Context) (string, error) {
	c.mu.RLock()
	sess := c.session
	cookie := c.cookie
	c.mu.RUnlock()

	if sess == nil {
		if cookie == "" {
			return "", ErrUnauthorized
		}
		return cookie, nil
	}
	if !auth.NeedsRefresh(sess, time.Now().Unix()) {
		return cookie, nil
	}
	return c.refreshCookie(ctx)
}

// refreshSessionWithRetry must be called with c.mu held for writing.
func (c *Client) refreshSessionWithRetry(ctx context.Context) (auth.Session, error) {
	refreshFn := c.refresh
	if refreshFn == nil {
		refreshFn = auth.Refresh
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		refreshed, err := refreshFn(ctx, c.session)
		if err == nil {
			return refreshed, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		sleepBackoff(ctx, attempt, 0)
	}
	return nil, lastErr
}

func (c *Client) refreshCookie(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		return c.cookie, nil
	}
	if !auth.NeedsRefresh(c.session, time.Now().Unix()) {
		return c.cookie, nil
	}
	refreshed, err := c.refreshSessionWithRetry(ctx)
	if err != nil {
		return "", err
	}
	cookie, err := auth.CookieFromSession(refreshed)
	if err != nil {
		return "", err
	}
	c.session = refreshed
	c.cookie = cookie
	if c.persist {
		_ = auth.SaveSession(refreshed)
	}
	return cookie, nil
}

// hasSession reports whether the client holds a refreshable session.
func (c *Client) hasSession() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session != nil
}

// forceRefresh refreshes the session after the server rejected rejectedCookie.
// When a session expires mid-transfer every parallel worker gets a 401 at
// once; the first to take the lock refreshes, and the rest find the cookie
// already replaced and reuse it instead of rotating the refresh token again
// (each extra refresh is a round trip made while all requests wait).
func (c *Client) forceRefresh(ctx context.Context, rejectedCookie string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		return "", ErrUnauthorized
	}
	if c.cookie != "" && c.cookie != rejectedCookie {
		return c.cookie, nil
	}
	refreshed, err := c.refreshSessionWithRetry(ctx)
	if err != nil {
		return "", err
	}
	cookie, err := auth.CookieFromSession(refreshed)
	if err != nil {
		return "", err
	}
	c.session = refreshed
	c.cookie = cookie
	if c.persist {
		_ = auth.SaveSession(refreshed)
	}
	return cookie, nil
}

func (c *Client) doAPI(ctx context.Context, endpoint string, q url.Values, acceptJSON bool) (*http.Response, error) {
	cookie, err := c.getCookie(ctx)
	if err != nil {
		return nil, err
	}
	u := c.base + endpoint
	if len(q) > 0 {
		u += "?" + q.Encode()
	}

	var lastErr error
	refreshedOnce := false
	for attempt, refused := 0, 0; attempt < 4; attempt++ {
		if err := c.pace.wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("User-Agent", UserAgent)
		if acceptJSON {
			req.Header.Set("Accept", "application/json")
		}
		resp, err := c.apiHTTP.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sleepBackoff(ctx, attempt, 0)
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && !refreshedOnce && c.hasSession() {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			refreshedOnce = true
			if newCookie, rerr := c.forceRefresh(ctx, cookie); rerr == nil {
				cookie = newCookie
				continue
			}
			return nil, ErrUnauthorized
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			wait := askedWait(resp.Header.Get("Retry-After"))
			lastErr = readStatusError(resp)
			if refused++; refused > maxRefusals || wait > maxPause {
				return nil, lastErr
			}
			if wait == 0 {
				wait = 250 * time.Millisecond << refused
			}
			c.pace.pause(wait)
			attempt-- // nothing went wrong
			continue
		}
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			lastErr = readStatusError(resp)
			sleepBackoff(ctx, attempt, retryAfter)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, readStatusError(resp)
		}
		return resp, nil
	}
	return nil, lastErr
}

// List lists a folder. With a once.Memory in ctx, the listing is shared with
// whoever asks for it again.
func (c *Client) List(ctx context.Context, remotePath string) (*DirectoryListing, error) {
	return once.Do(ctx, "list "+c.base+" "+remotePath, isAnswer, func() (*DirectoryListing, error) {
		return c.list(ctx, remotePath)
	})
}

// isAnswer reports whether err is what the cloud has to say about a path, which
// it would say again: such as that a file is no folder.
func isAnswer(err error) bool {
	s := (*StatusError)(nil)
	return errors.As(err, &s) && (s.Status == http.StatusBadRequest || s.Status == http.StatusNotFound)
}

func (c *Client) list(ctx context.Context, remotePath string) (*DirectoryListing, error) {
	if target, ok := c.worldsubTarget(remotePath); ok {
		return c.listWorldsub(ctx, target)
	}
	q := url.Values{}
	q.Set("path", remotePath)
	resp, err := c.doAPI(ctx, "/api/files", q, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var listing DirectoryListing
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		return nil, i18n.Errorf("decode listing: %w", err)
	}
	return &listing, nil
}

func (c *Client) Search(ctx context.Context, query string) (*SearchResponse, error) {
	return once.Do(ctx, "search "+c.base+" "+query, isAnswer, func() (*SearchResponse, error) {
		return c.search(ctx, query)
	})
}

func (c *Client) search(ctx context.Context, query string) (*SearchResponse, error) {
	if isWorldsubHost(c.base) || c.IsPublicOnly() {
		return c.searchWorldsub(ctx, query)
	}
	q := url.Values{}
	q.Set("q", query)
	resp, err := c.doAPI(ctx, "/api/search", q, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var sr SearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return nil, i18n.Errorf("decode search: %w", err)
	}
	return &sr, nil
}

// Probe fetches the file size without downloading the body via `Range: bytes=0-0`
// (HEAD is not supported on nuvem.twicestans.moe).
func (c *Client) Probe(ctx context.Context, remotePath string) (ProbeResult, error) {
	return once.Do(ctx, "probe "+c.base+" "+remotePath, isAnswer, func() (ProbeResult, error) {
		return c.probe(ctx, remotePath)
	})
}

func (c *Client) probe(ctx context.Context, remotePath string) (ProbeResult, error) {
	if target, ok := c.worldsubTarget(remotePath); ok {
		return c.probeWorldsub(ctx, target)
	}
	cookie, err := c.getCookie(ctx)
	if err != nil {
		return ProbeResult{}, err
	}
	q := url.Values{}
	q.Set("path", remotePath)
	u := c.base + "/api/download?" + q.Encode()

	var lastErr error
	refreshedOnce := false
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			if fresh, cerr := c.getCookie(ctx); cerr == nil && fresh != "" {
				cookie = fresh
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return ProbeResult{}, err
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Range", "bytes=0-0")

		resp, err := c.apiHTTP.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return ProbeResult{}, ctx.Err()
			}
			sleepBackoff(ctx, attempt, 0)
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && !refreshedOnce && c.hasSession() {
			_, _ = io.CopyN(io.Discard, resp.Body, 64)
			_ = resp.Body.Close()
			refreshedOnce = true
			if newCookie, rerr := c.forceRefresh(ctx, cookie); rerr == nil {
				cookie = newCookie
				continue
			}
			return ProbeResult{}, ErrUnauthorized
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			lastErr = readStatusError(resp)
			sleepBackoff(ctx, attempt, retryAfter)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return ProbeResult{}, readStatusError(resp)
		}
		_, _ = io.CopyN(io.Discard, resp.Body, 64)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusPartialContent {
			total, ok := ParseContentRangeTotal(resp.Header.Get("Content-Range"))
			if !ok {
				return ProbeResult{}, i18n.Error("206 response without a valid Content-Range")
			}
			return ProbeResult{Total: total, Partial: true}, nil
		}
		if resp.ContentLength >= 0 {
			return ProbeResult{Total: resp.ContentLength, Partial: false}, nil
		}
		if total, ok := ParseContentRangeTotal(resp.Header.Get("Content-Range")); ok {
			return ProbeResult{Total: total, Partial: false}, nil
		}
		return ProbeResult{}, i18n.Error("couldn't tell the size of the file")
	}
	return ProbeResult{}, lastErr
}

// OpenDownload opens an HTTP download stream for remotePath. If end >= start,
// requests `bytes=start-end`; if start > 0 && end < 0, requests `bytes=start-`;
// otherwise performs a plain full GET.
func (c *Client) OpenDownload(ctx context.Context, remotePath string, start, end int64) (*http.Response, error) {
	return c.openDownload(ctx, c.dlHTTP, remotePath, start, end)
}

func (c *Client) openDownload(ctx context.Context, hc *http.Client, remotePath string, start, end int64) (*http.Response, error) {
	if target, ok := c.worldsubTarget(remotePath); ok {
		return c.openDownloadWorldsub(ctx, hc, target, start, end)
	}
	cookie, err := c.getCookie(ctx)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("path", remotePath)
	u := c.base + "/api/download?" + q.Encode()

	var lastErr error
	refreshedOnce := false
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			if fresh, cerr := c.getCookie(ctx); cerr == nil && fresh != "" {
				cookie = fresh
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("User-Agent", UserAgent)
		if end >= start && start >= 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		} else if start > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}

		resp, err := hc.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sleepBackoff(ctx, attempt, 0)
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && !refreshedOnce && c.hasSession() {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			refreshedOnce = true
			if newCookie, rerr := c.forceRefresh(ctx, cookie); rerr == nil {
				cookie = newCookie
				continue
			}
			return nil, ErrUnauthorized
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			lastErr = readStatusError(resp)
			sleepBackoff(ctx, attempt, retryAfter)
			continue
		}
		if err := c.kept.changed(remotePath, resp); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, readStatusError(resp)
		}
		return resp, nil
	}
	return nil, lastErr
}

// maxIgnoredRangeSkip bounds how far OpenDownloadFrom reads forward when the
// server ignores the Range header and sends the file from byte 0.
const maxIgnoredRangeSkip = 8 << 20

// OpenDownloadFrom streams remotePath from byte off to its end. A ranged reply
// must start at off. When the server ignores the Range header and sends the
// whole file, up to 8 MiB are skipped to reach off; past that it fails rather
// than return bytes from the wrong position.
func (c *Client) OpenDownloadFrom(ctx context.Context, remotePath string, off int64) (io.ReadCloser, error) {
	return c.openFrom(ctx, c.dlHTTP, remotePath, off)
}

// OpenPlaybackFrom is OpenDownloadFrom for a media player: its requests go
// over HTTP/2 when the server offers it (see NewPlaybackTransport), so a
// seek or track switch resumes in about a round trip.
func (c *Client) OpenPlaybackFrom(ctx context.Context, remotePath string, off int64) (io.ReadCloser, error) {
	hc := c.playHTTP
	if hc == nil {
		hc = c.dlHTTP
	}
	return c.openFrom(ctx, hc, remotePath, off)
}

func (c *Client) openFrom(ctx context.Context, hc *http.Client, remotePath string, off int64) (io.ReadCloser, error) {
	resp, err := c.openDownload(ctx, hc, remotePath, off, -1)
	if err != nil {
		return nil, err
	}
	if off <= 0 {
		return resp.Body, nil
	}
	if resp.StatusCode == http.StatusPartialContent {
		if start, ok := ParseContentRangeStart(resp.Header.Get("Content-Range")); ok && start != off {
			_ = resp.Body.Close()
			return nil, i18n.Errorf("unexpected Content-Range (%d, asked for %d)", start, off)
		}
		return resp.Body, nil
	}
	if off > maxIgnoredRangeSkip {
		_ = resp.Body.Close()
		return nil, i18n.Errorf("the server ignored HTTP Range (offset %d)", off)
	}
	if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// ScanFolder recursively walks a remote Anitsu directory using bounded parallel
// workers (6 concurrent API calls) for fast discovery of large anime trees.
func (c *Client) ScanFolder(ctx context.Context, root string, onSeen func(count int)) ([]RemoteFile, error) {
	return c.scan(ctx, root, nil, c.listAs, onSeen)
}

// listAs is List for scan.
func (c *Client) listAs(ctx context.Context, dir string, _ FileInfo) (*DirectoryListing, error) {
	return c.List(ctx, dir)
}

// scan is ScanFolder. top is what is in root itself, if that was listed. list
// lists the others, and is told what the folder that each is in says of it.
func (c *Client) scan(
	ctx context.Context,
	root string,
	top *DirectoryListing,
	list func(ctx context.Context, dir string, as FileInfo) (*DirectoryListing, error),
	onSeen func(count int),
) ([]RemoteFile, error) {
	if target, ok := c.worldsubTarget(root); ok {
		root = target
	} else {
		root = strings.Trim(root, "/")
	}
	var (
		mu       sync.Mutex
		files    []RemoteFile
		seen     atomic.Int64
		firstErr error
	)

	const workers = 6
	type task struct {
		dir     string
		as      FileInfo
		listing *DirectoryListing // nil until it is asked for
	}
	queue := make(chan task, 256)
	var active sync.WaitGroup

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	setErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}

	enqueue := func(dir string, as FileInfo) {
		active.Add(1)
		go func() {
			select {
			case queue <- task{dir: dir, as: as}:
			case <-ctx.Done():
				active.Done()
			}
		}()
	}

	var workerWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case t, ok := <-queue:
					if !ok {
						return
					}
					listing := t.listing
					if listing == nil {
						var err error
						if listing, err = list(ctx, t.dir, t.as); err != nil {
							setErr(err)
							active.Done()
							continue
						}
					}
					var localFiles []RemoteFile
					for _, f := range listing.Files {
						child := paths.JoinRemote(t.dir, f.Name)
						if f.IsDirectory {
							enqueue(child, f)
						} else {
							localFiles = append(localFiles, RemoteFile{
								RemotePath: child,
								Size:       f.Size,
							})
						}
						n := int(seen.Add(1))
						if onSeen != nil {
							onSeen(n)
						}
					}
					if len(localFiles) > 0 {
						mu.Lock()
						files = append(files, localFiles...)
						mu.Unlock()
					}
					active.Done()
				}
			}
		}()
	}

	active.Add(1)
	queue <- task{dir: root, listing: top}

	go func() {
		active.Wait()
		close(queue)
	}()

	workerWG.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return files, nil
}

// ResolveTargets resolves a mixed slice of remote file and directory paths into
// a deduplicated list of concrete RemoteFiles with known sizes.
func (c *Client) ResolveTargets(ctx context.Context, targets []string, onSeen func(count int)) ([]RemoteFile, error) {
	seenSet := make(map[string]struct{})
	var out []RemoteFile
	totalSeen := 0

	addFile := func(rf RemoteFile) {
		if _, dup := seenSet[rf.RemotePath]; dup {
			return
		}
		seenSet[rf.RemotePath] = struct{}{}
		out = append(out, rf)
	}

	for _, raw := range targets {
		target := strings.Trim(raw, "/")
		if norm, ok := c.worldsubTarget(raw); ok {
			target = norm
		}
		if target == "" {
			continue
		}
		// Try listing as directory first; if that fails or returns non-dir, fall back to Probe as a file.
		listing, err := c.List(ctx, target)
		if err == nil && listing != nil {
			scanned, serr := c.scan(ctx, target, listing, c.listAs, func(n int) {
				if onSeen != nil {
					onSeen(totalSeen + n)
				}
			})
			if serr != nil {
				return nil, i18n.Errorf("map folder %q: %w", target, serr)
			}
			totalSeen += len(scanned)
			for _, f := range scanned {
				addFile(f)
			}
			continue
		}

		// Not a directory (or server returned 400/404 for /api/files on a file path) -> probe as file.
		probe, perr := c.Probe(ctx, target)
		if perr != nil {
			if err != nil {
				return nil, i18n.Errorf("resolve %q: folder=%v | file=%w", target, err, perr)
			}
			return nil, i18n.Errorf("resolve file %q: %w", target, perr)
		}
		totalSeen++
		if onSeen != nil {
			onSeen(totalSeen)
		}
		addFile(RemoteFile{RemotePath: target, Size: probe.Total})
	}

	c.probeSizes(ctx, out)
	return out, nil
}

// probeSizes asks for the sizes that files don't have, so that those in a tar
// are exact.
func (c *Client) probeSizes(ctx context.Context, files []RemoteFile) {
	for i := range files {
		if files[i].Size <= 0 {
			if pr, err := c.Probe(ctx, files[i].RemotePath); err == nil {
				files[i].Size = pr.Total
			}
		}
	}
}

func ParseContentRangeTotal(val string) (int64, bool) {
	idx := strings.LastIndexByte(val, '/')
	if idx < 0 {
		return 0, false
	}
	totStr := strings.TrimSpace(val[idx+1:])
	if totStr == "" || totStr == "*" {
		return 0, false
	}
	n, err := strconv.ParseInt(totStr, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func ParseContentRangeStart(val string) (int64, bool) {
	if !strings.HasPrefix(val, "bytes ") {
		return 0, false
	}
	rest := strings.TrimPrefix(val, "bytes ")
	startStr, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func readStatusError(resp *http.Response) error {
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	detail := strings.TrimSpace(string(raw))
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) == nil {
		if d, ok := parsed["detail"]; ok {
			switch v := d.(type) {
			case string:
				detail = v
			case []any:
				if len(v) > 0 {
					if m, ok := v[0].(map[string]any); ok {
						if msg, ok := m["msg"].(string); ok {
							detail = msg
						}
					}
				}
			}
		}
	}
	if len(detail) > 200 {
		detail = detail[:200]
	}
	return &StatusError{Status: resp.StatusCode, Detail: detail}
}

// parseRetryAfter is askedWait for who asks again anyway, before it is over.
func parseRetryAfter(val string) time.Duration { return min(askedWait(val), 30*time.Second) }

// askedWait is how long a server wants to be left alone, or 0 if it doesn't
// say.
func askedWait(val string) time.Duration {
	val = strings.TrimSpace(val)
	if secs, err := strconv.Atoi(val); err == nil {
		return time.Duration(max(secs, 0)) * time.Second
	}
	if t, err := http.ParseTime(val); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

func sleepBackoff(ctx context.Context, attempt int, retryAfter time.Duration) {
	var d time.Duration
	if retryAfter > 0 {
		d = retryAfter
	} else {
		shift := attempt
		if shift > 6 {
			shift = 6
		}
		d = time.Duration(300*(1<<shift)) * time.Millisecond
		if d > 15*time.Second {
			d = 15 * time.Second
		}
		// Add small jitter (0-250ms) so parallel Range workers don't thundering-herd.
		d += time.Duration(rand.IntN(250)) * time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
