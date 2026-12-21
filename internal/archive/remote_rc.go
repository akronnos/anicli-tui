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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
)

// Folder listings through one long-lived `rclone rcd` daemon.
//
// An `rclone lsjson` process per folder costs a process start (~0.1 s), and
// on Drive a fresh process also resolves the folder's path one component at
// a time, an API round trip each, before it lists anything. The daemon keeps
// its remotes, with their directory caches, between listings, so a listing
// is a single API call.
//
// The daemon's API can change anything on the user's remotes, so it listens
// on a unix socket in a private (0700) temporary folder and also requires
// random credentials, which it gets through its environment rather than its
// command line (readable by every local user).

var (
	rcListEnabled atomic.Bool
	rcList        = &rcLister{}
)

// EnableRemoteListDaemon lets ListRemote list folders through the daemon,
// which starts on first use and stops after rcListIdleTTL unused, on
// CloseWarmServes or when disabled. It is meant for an interactive browser:
// a one-shot command lists once and gains nothing.
func EnableRemoteListDaemon(enabled bool) {
	rcListEnabled.Store(enabled)
	if !enabled {
		rcList.close()
	}
}

// RefreshRemoteListings makes the daemon, when running, forget its remotes
// and their directory caches, so the next listings see folders that were
// renamed, moved or deleted since, by this program or another.
func RefreshRemoteListings(ctx context.Context) {
	_ = rcList.callIfRunning(ctx, "fscache/clear", map[string]any{}, nil)
}

const (
	rcListIdleTTL    = 10 * time.Minute
	rcListStartWait  = 10 * time.Second
	rcListRetryAfter = time.Minute
	rcListCallWait   = 2 * time.Minute
)

type rcLister struct {
	mu         sync.Mutex
	key        string // binary and flags of the daemon, or of the start that last failed
	cmd        *exec.Cmd
	waitDone   chan struct{}
	dir        string // private folder holding the socket
	user, pass string
	cli        *http.Client
	users      int
	idle       *time.Timer
	failedAt   time.Time
}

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
	if err := rcList.call(ctx, bin, flags, "operations/list", in, &out); errors.Is(err, errRemoteNotFound) {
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

var errRemoteNotFound = errors.New("pasta não encontrada")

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

// call runs an rc method on the daemon, starting it when needed.
func (l *rcLister) call(ctx context.Context, bin string, flags []string, method string, in, out any) error {
	cli, user, pass, err := l.acquire(ctx, bin, flags)
	if err != nil {
		return err
	}
	defer l.release()
	return l.post(ctx, cli, user, pass, method, in, out)
}

// callIfRunning runs an rc method only on a daemon already running.
func (l *rcLister) callIfRunning(ctx context.Context, method string, in, out any) error {
	l.mu.Lock()
	if l.cmd == nil || l.exited() {
		l.mu.Unlock()
		return errors.New("rclone rcd não está em execução")
	}
	cli, user, pass := l.cli, l.user, l.pass
	l.users++
	l.stopIdleLocked()
	l.mu.Unlock()
	defer l.release()
	return l.post(ctx, cli, user, pass, method, in, out)
}

func (l *rcLister) post(ctx context.Context, cli *http.Client, user, pass, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rcListCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://rclone/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(user, pass)
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var rcErr struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rcErr)
		if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(rcErr.Error, "directory not found") {
			return errRemoteNotFound
		}
		return fmt.Errorf("rclone rc %s: HTTP %d: %s", method, resp.StatusCode, rcErr.Error)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// acquire returns a client for the running daemon, starting it when none
// runs with bin and flags. Every successful acquire needs a release.
func (l *rcLister) acquire(ctx context.Context, bin string, flags []string) (*http.Client, string, string, error) {
	key := bin + "\x00" + strings.Join(flags, "\x01")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cmd != nil && (l.key != key || l.exited()) {
		l.stopLocked()
	}
	if l.cmd == nil {
		if l.key == key && !l.failedAt.IsZero() && time.Since(l.failedAt) < rcListRetryAfter {
			return nil, "", "", errors.New("rclone rcd falhou ao iniciar há pouco")
		}
		l.key = key
		if err := l.startLocked(ctx, bin, flags); err != nil {
			l.failedAt = time.Now()
			return nil, "", "", err
		}
		l.failedAt = time.Time{}
	}
	l.users++
	l.stopIdleLocked()
	return l.cli, l.user, l.pass, nil
}

func (l *rcLister) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.users > 0 {
		l.users--
	}
	if l.users == 0 && l.cmd != nil {
		cmd := l.cmd
		l.idle = time.AfterFunc(rcListIdleTTL, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.cmd == cmd && l.users == 0 {
				l.stopLocked()
			}
		})
	}
}

func (l *rcLister) stopIdleLocked() {
	if l.idle != nil {
		l.idle.Stop()
		l.idle = nil
	}
}

func (l *rcLister) exited() bool {
	select {
	case <-l.waitDone:
		return true
	default:
		return false
	}
}

func (l *rcLister) startLocked(ctx context.Context, bin string, flags []string) error {
	dir, err := os.MkdirTemp("", "anicli-rc-")
	if err != nil {
		return err
	}
	sock := filepath.Join(dir, "rc.sock")
	user, pass := randomHex(16), randomHex(16)
	if user == "" || pass == "" {
		_ = os.RemoveAll(dir)
		return errors.New("sem aleatoriedade para as credenciais do rclone rcd")
	}
	args := append([]string{"rcd", "--rc-addr", "unix://" + sock}, flags...)
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "RCLONE_RC_USER="+user, "RCLONE_RC_PASS="+pass)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := childproc.Start(cmd); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()
	fail := func(err error) error {
		_ = cmd.Process.Kill()
		<-waitDone
		_ = os.RemoveAll(dir)
		return err
	}

	// Ready once the socket accepts connections.
	dialer := &net.Dialer{Timeout: time.Second}
	deadline := time.Now().Add(rcListStartWait)
	for {
		if conn, err := dialer.DialContext(ctx, "unix", sock); err == nil {
			_ = conn.Close()
			break
		}
		select {
		case <-waitDone:
			_ = os.RemoveAll(dir)
			return errors.New("rclone rcd encerrou ao iniciar")
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fail(errors.New("timeout aguardando rclone rcd"))
		}
	}

	l.cmd, l.waitDone, l.dir, l.user, l.pass = cmd, waitDone, dir, user, pass
	l.cli = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sock)
		},
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     time.Minute,
		DisableCompression:  true,
	}}
	return nil
}

// stopLocked stops the daemon and removes its folder.
func (l *rcLister) stopLocked() {
	l.stopIdleLocked()
	if l.cli != nil {
		l.cli.CloseIdleConnections()
	}
	if l.cmd != nil && l.cmd.Process != nil {
		_ = l.cmd.Process.Kill()
		<-l.waitDone
	}
	if l.dir != "" {
		_ = os.RemoveAll(l.dir)
	}
	l.cmd, l.waitDone, l.dir, l.user, l.pass, l.cli = nil, nil, "", "", "", nil
}

func (l *rcLister) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopLocked()
	l.failedAt = time.Time{}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}
