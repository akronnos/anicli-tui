package archive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
)

// One long-lived `rclone rcd` lists folders and serves the files that are read
// in long stretches: by a restore, by a player, by an upload that takes files
// from a container (openModeStream).
//
// An `rclone lsjson` process per folder costs a process start (~0.1 s), and
// on Drive a fresh process also resolves the folder's path one component at
// a time, an API round trip each, before it lists anything. The daemon keeps
// its remotes, with their directory caches, between listings, so a listing
// is a single API call.
//
// For a read it asks the remote for exactly the bytes wanted, in one request.
// `rclone serve http` reads in chunks, and Drive takes a second or so to
// answer each request: chunks of 8 MiB came at 8 MB/s one after another and
// at 17-19 MB/s four at once, on a link that one long request fills (55-60
// MB/s). Without chunks it would ask for all the rest of the file whenever
// something seeks, which some remotes count against a download quota.
//
// The daemon's API can change anything on the user's remotes, so it listens
// on a unix socket in a private (0700) temporary folder and also requires
// random credentials, which it gets through its environment rather than its
// command line (readable by every local user).

var rcListEnabled atomic.Bool

// EnableRemoteListDaemon lets ListRemote list folders through the daemon,
// which starts on first use and stops after rcdIdleTTL unused, on
// CloseWarmServes or when disabled. It is meant for an interactive browser:
// a one-shot command lists once and gains nothing.
func EnableRemoteListDaemon(enabled bool) {
	rcListEnabled.Store(enabled)
	if !enabled {
		CloseWarmServes()
	}
}

// RefreshRemoteListings makes the daemon, when running, forget its remotes
// and their directory caches, so the next listings see folders that were
// renamed, moved or deleted since, by this program or another. Those that
// serve a folder know its files as they were, and are replaced.
func RefreshRemoteListings(ctx context.Context) {
	for _, e := range warmPool.running(openModeStream) {
		_ = e.rc(ctx, "fscache/clear", map[string]any{}, nil)
		warmPool.release(e)
	}
	for _, mode := range []openMode{openModeStreamDir, openModePeek, openModeInspect} {
		for _, e := range warmPool.running(mode) {
			warmPool.invalidate(e)
			warmPool.release(e)
		}
	}
}

const (
	rcdIdleTTL    = 10 * time.Minute
	rcdStartWait  = 10 * time.Second
	rcdRetryAfter = time.Minute
	rcCallWait    = 2 * time.Minute
)

// listViaDaemon lists remoteDir like `rclone lsjson [--recursive]`. ok is
// false when the daemon is off or could not answer, for whatever reason:
// lsjson then lists the folder, and words any error the usual way. A folder
// that doesn't exist is an answer, errRemoteNotFound.
func listViaDaemon(ctx context.Context, bin string, flags []string, remoteDir string, recursive bool) (items []rcloneLSJSONItem, ok bool, err error) {
	if !rcListEnabled.Load() {
		return nil, false, nil
	}
	fsName, remote, ok := splitRcFs(remoteDir)
	if !ok {
		return nil, false, nil
	}
	in := map[string]any{
		"fs":     fsName,
		"remote": remote,
		"opt":    map[string]any{"recurse": recursive, "noMimeType": true},
	}
	var out struct {
		List []rcloneLSJSONItem `json:"list"`
	}
	e, ok := warmPool.acquire(ctx, "", bin, flags, openModeStream, true)
	if !ok {
		return nil, false, nil
	}
	defer warmPool.release(e)
	if err := e.rc(ctx, "operations/list", in, &out); errors.Is(err, errRemoteNotFound) {
		return nil, true, fmt.Errorf("%s: %w", remoteDir, errRemoteNotFound)
	} else if err != nil {
		return nil, false, nil
	}
	// The daemon's paths start at the remote's root, lsjson's at the folder.
	if remote != "" {
		prefix := remote + "/"
		for i := range out.List {
			out.List[i].Path = strings.TrimPrefix(out.List[i].Path, prefix)
		}
	}
	return out.List, true, nil
}

var errRemoteNotFound = i18n.Error("folder not found")

// splitRcFs splits an rclone path into its remote's root, as the daemon
// names it (one name per remote, so all its folders share the remote's
// directory cache), and the path below that root.
func splitRcFs(dir string) (fsName, remote string, ok bool) {
	prefix, rest, isRem := splitRcloneRemoteSpec(dir)
	if !isRem {
		return "", "", false
	}
	if strings.HasPrefix(rest, "/") {
		// An absolute path (sftp:/srv/x) is below "remote:/", not the
		// remote's default root.
		prefix += "/"
	}
	return prefix, strings.Trim(rest, "/"), true
}

// rcdServes reports whether the daemon serves target's remote: it refuses
// those with parameters in their name ("gdrive,shared_with_me:").
func rcdServes(target string) bool {
	fsName, _, ok := splitRcFs(target)
	return ok && !strings.Contains(fsName, ",")
}

// rcdPath is where the daemon serves target.
func rcdPath(target string) string {
	fsName, file, _ := splitRcFs(target)
	return (&url.URL{Path: "/[" + fsName + "]/" + file}).EscapedPath()
}

// rc runs a method of the API of p, an `rclone rcd`.
func (p *serveProc) rc(ctx context.Context, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rcCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.rcCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e := answerError(resp)
		if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(e.reason, "directory not found") {
			return errRemoteNotFound
		}
		return fmt.Errorf("rclone rc %s: %w", method, e)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// startRcd starts the daemon.
func startRcd(ctx context.Context, bin string, flags []string) (*serveProc, error) {
	dir, err := os.MkdirTemp("", "anicli-rc-")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "rc.sock")
	user, pass := randomHex(16), randomHex(16)
	if user == "" || pass == "" {
		_ = os.RemoveAll(dir)
		return nil, i18n.Error("no randomness for the credentials of rclone rcd")
	}
	// By default an answer is cut after an hour: a film lasts longer, and so
	// does a big container on a slow link.
	args := append([]string{"rcd", "--rc-serve", "--rc-server-write-timeout", "0", "--rc-addr", "unix://" + sock}, flags...)
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "RCLONE_RC_USER="+user, "RCLONE_RC_PASS="+pass)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := childproc.Start(cmd); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	dialer := &net.Dialer{Timeout: time.Second}
	client := func(answerWait time.Duration) *http.Client {
		return &http.Client{Transport: signedTransport{user: user, pass: pass, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sock)
			},
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       time.Minute,
			ResponseHeaderTimeout: answerWait,
			DisableCompression:    true,
		}}}
	}
	p := &serveProc{
		cmd:     cmd,
		done:    make(chan struct{}),
		baseURL: "http://rclone",
		httpCli: client(serveAnswerWait),
		rcCli:   client(0), // a long listing answers when it is done
		dir:     dir,
	}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()

	// Ready once the socket accepts connections.
	deadline := time.Now().Add(rcdStartWait)
	for {
		if conn, err := dialer.DialContext(ctx, "unix", sock); err == nil {
			_ = conn.Close()
			return p, nil
		}
		select {
		case <-p.done:
			p.stop()
			return nil, i18n.Error("rclone rcd ended as it started")
		case <-ctx.Done():
			p.stop()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			p.stop()
			return nil, i18n.Error("timeout waiting for rclone rcd")
		}
	}
}

// signedTransport sends the daemon's credentials with each request.
type signedTransport struct {
	*http.Transport
	user, pass string
}

func (t signedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(t.user, t.pass)
	return t.Transport.RoundTrip(r)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}
