package archive

import (
	"archive/tar"
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/crypto"
)

func TestParseContentRange(t *testing.T) {
	for _, tc := range []struct {
		in                 string
		first, last, total int64
		ok                 bool
	}{
		{"bytes 100-131/132", 100, 131, 132, true},
		{" bytes 0-9/10 ", 0, 9, 10, true},
		{"bytes 0-9/*", 0, 0, 0, false},
		{"bytes 5-4/10", 0, 0, 0, false},
		{"bytes 0-10/10", 0, 0, 0, false},
		{"items 0-9/10", 0, 0, 0, false},
		{"bytes 0-x/10", 0, 0, 0, false},
		{"", 0, 0, 0, false},
	} {
		first, last, total, ok := parseContentRange(tc.in)
		if ok != tc.ok || (ok && (first != tc.first || last != tc.last || total != tc.total)) {
			t.Errorf("parseContentRange(%q) = %d,%d,%d,%v", tc.in, first, last, total, ok)
		}
	}
}

func TestProbeRangeSuffixLearnsSizeAndTail(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := data
		if r.URL.Path == "/short" {
			body = data[:10]
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()

	body, start, total, err := probeRangeSuffix(context.Background(), srv.Client(), srv.URL+"/f", 32)
	if err != nil || total != int64(len(data)) || start != total-32 || !bytes.Equal(body, data[len(data)-32:]) {
		t.Fatalf("suffix probe: %v start=%d total=%d body=%q", err, start, total, body)
	}
	body, start, total, err = probeRangeSuffix(context.Background(), srv.Client(), srv.URL+"/short", 32)
	if err != nil || total != 10 || start != 0 || !bytes.Equal(body, data[:10]) {
		t.Fatalf("suffix probe of a short file: %v start=%d total=%d body=%q", err, start, total, body)
	}
}

// fakeRcloneLoggingCalls writes a wrapper around the fake rclone helper that
// logs each invocation's subcommand, so a test can tell whether a separate
// `rclone lsjson --stat` ran.
func fakeRcloneLoggingCalls(t *testing.T, archivePath string) (wrapper, callLog, reqLog, spawnLog string) {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	callLog = filepath.Join(dir, "calls.log")
	reqLog = filepath.Join(dir, "requests.log")
	spawnLog = filepath.Join(dir, "spawns.log")
	wrapper = filepath.Join(dir, "fake-rclone.sh")
	script := fmt.Sprintf(`#!/bin/sh
echo "$1" >> %q
export GO_WANT_RCLONE_HELPER=1
export RCLONE_TEST_ARCHIVE=%q
export RCLONE_TEST_REQ_LOG=%q
export RCLONE_TEST_SPAWN_LOG=%q
exec %q -test.run=^TestWarmServeRcloneHelperProcess$ -- "$@"
`, callLog, archivePath, reqLog, spawnLog, exe)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper, callLog, reqLog, spawnLog
}

func readLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// With the size unknown (the CLI's peek and inspect), a source learns it
// from the Content-Range of a suffix read of the tail Peek needs anyway,
// instead of running `rclone lsjson --stat` first.
func TestOpenRemoteSourceLearnsUnknownSizeWithoutStat(t *testing.T) {
	data := bytes.Repeat([]byte("ANICLI-SIZE-PROBE"), 4096)
	archivePath := filepath.Join(t.TempDir(), "Overlord.tar.enc")
	if err := os.WriteFile(archivePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	bin, callLog, _, _ := fakeRcloneLoggingCalls(t, archivePath)

	src, err := OpenRemoteSource(context.Background(), "gdrive:Animes/Letra O/Overlord.tar.enc", bin, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if src.Size() != int64(len(data)) || !src.FastServe() {
		t.Fatalf("size=%d fastServe=%v, want %d via rclone serve", src.Size(), src.FastServe(), len(data))
	}
	if calls := readLines(callLog); fmt.Sprint(calls) != "[rcd serve]" {
		t.Fatalf("rclone invocations %v, want only those that may serve it", calls)
	}
	tail := make([]byte, 32)
	if _, err := src.ReadAt(tail, src.Size()-32); err != nil || !bytes.Equal(tail, data[len(data)-32:]) {
		t.Fatalf("tail read: %v", err)
	}
}

// FetchHead fills a long head (an embedded index past the 64 KiB prefetch)
// with parallel chunk-sized reads: through a Peek daemon every 64 KiB read
// in sequence costs a round trip.
func TestFetchHeadFetchesInParallelChunkPieces(t *testing.T) {
	data := make([]byte, 600<<10)
	_, _ = cryptorand.Read(data)
	var reqs, inFlight, maxInFlight atomic.Int64
	var mu sync.Mutex
	var lengths []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		var a, b int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b); err == nil {
			mu.Lock()
			lengths = append(lengths, b-a+1)
			mu.Unlock()
		}
		time.Sleep(40 * time.Millisecond) // a round trip
		http.ServeContent(w, r, "a", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()

	src := &RemoteSource{
		target:    "gdrive:x/a.tar.enc",
		size:      int64(len(data)),
		mode:      openModePeek,
		serveURL:  srv.URL + "/a.tar.enc",
		httpCli:   srv.Client(),
		headCache: append([]byte(nil), data[:64<<10]...),
	}
	src.FetchHead(context.Background(), 600<<10)

	if !bytes.Equal(src.headCache, data) {
		t.Fatalf("head cache holds %d bytes, want the first %d", len(src.headCache), len(data))
	}
	if n := reqs.Load(); n != 9 {
		t.Fatalf("%d requests, want 9 pieces of 64 KiB", n)
	}
	for _, l := range lengths {
		if l > headFetchPieceBytes {
			t.Fatalf("a piece of %d bytes exceeds the Peek daemon's 64 KiB chunk", l)
		}
	}
	if n := maxInFlight.Load(); n < 2 || n > headFetchParallel {
		t.Fatalf("%d pieces fetched at once, want 2 to %d", n, headFetchParallel)
	}
	buf := make([]byte, 4096)
	if _, err := src.ReadAt(buf, 500<<10); err != nil || !bytes.Equal(buf, data[500<<10:500<<10+4096]) {
		t.Fatalf("read inside the fetched head: %v", err)
	}
	if n := reqs.Load(); n != 9 {
		t.Fatalf("a read inside the fetched head went to the server (%d requests)", n)
	}
}

// buildLongIndexArchive writes an encrypted archive of n empty files with
// random names, so its embedded index (gzip, then base64) runs far past the
// 64 KiB head that Peek prefetches.
func buildLongIndexArchive(t *testing.T, n int, password string) ([]byte, int64) {
	t.Helper()
	mod := time.Unix(1700000000, 0).UTC()
	meta := make([]crypto.TarEntryMeta, n)
	for i := range meta {
		var r [16]byte
		_, _ = cryptorand.Read(r[:])
		meta[i] = crypto.TarEntryMeta{Path: "Anime/" + hex.EncodeToString(r[:]) + ".mkv", ModTime: mod, DataOffset: int64(i+1) * 512}
	}
	paxHdr, paxSize, err := crypto.NewArchiveIndexPAXHeader(meta)
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	tw := tar.NewWriter(&plain)
	if err := tw.WriteHeader(paxHdr); err != nil {
		t.Fatal(err)
	}
	for _, m := range meta {
		if err := tw.WriteHeader(&tar.Header{Name: m.Path, Mode: 0o644, ModTime: mod}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var cipher bytes.Buffer
	ew, err := crypto.NewEncryptWriter(&cipher, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(plain.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
	return cipher.Bytes(), paxSize
}

// Peek fetches an embedded index longer than its 64 KiB head window in one
// parallel round of chunk-sized pieces, not in 8 KiB windows one after
// another (two round trips each through a Peek daemon).
func TestPeekFetchesLongEmbeddedIndexInParallel(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	const password = "long-password"
	cipherData, paxSize := buildLongIndexArchive(t, 8000, password)
	if paxSize < 3*peekPrefetchHeadBytes {
		t.Fatalf("index of %d bytes is too short for this test", paxSize)
	}

	var reqs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		http.ServeContent(w, r, "a.tar.enc", time.Time{}, bytes.NewReader(cipherData))
	}))
	defer srv.Close()
	src := &RemoteSource{
		target:   "gdrive:Animes/Letra A/A.tar.enc",
		name:     "A.tar.enc",
		size:     int64(len(cipherData)),
		mode:     openModePeek,
		serveURL: srv.URL + "/A.tar.enc",
		httpCli:  srv.Client(),
	}
	idx, err := peekFromSource(context.Background(), src, password, time.Now(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) != 8000 || !idx.EmbeddedIndex {
		t.Fatalf("peek listed %d entries (embedded index %v), want 8000 from the index", len(idx.Entries), idx.EmbeddedIndex)
	}
	// Head and tail, then the rest of the index in 64 KiB pieces.
	pieces := (paxSize + int64(crypto.HeaderSize) + 32 - peekPrefetchHeadBytes + headFetchPieceBytes - 1) / headFetchPieceBytes
	if n := reqs.Load(); n > 2+pieces {
		t.Fatalf("%d requests for an index of %d bytes, want at most %d (head, tail, %d pieces)", n, paxSize, 2+pieces, pieces)
	}
}

// Prewarming a folder also has its daemon list the folder, once, so the
// first peek skips that round trip; the Inspect daemon is a separate one.
func TestPrewarmServeDirListsTheFolderOnce(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "Overlord.tar.enc")
	if err := os.WriteFile(archivePath, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, _, reqLog, spawnLog := fakeRcloneLoggingCalls(t, archivePath)
	CloseWarmServes()
	EnableWarmServePool(true)
	defer EnableWarmServePool(false)

	listings := func() int {
		n := 0
		for _, l := range readLines(reqLog) {
			if strings.HasPrefix(l, "GET / ") {
				n++
			}
		}
		return n
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s; requests %v, spawns %v", what, readLines(reqLog), readLines(spawnLog))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	const dir = "gdrive:Animes/Letra O"
	PrewarmServeDir(context.Background(), dir, bin, nil)
	waitFor("the folder listing", func() bool { return listings() == 1 })
	PrewarmServeDir(context.Background(), dir, bin, nil)
	time.Sleep(200 * time.Millisecond)
	if n := listings(); n != 1 || len(readLines(spawnLog)) != 1 {
		t.Fatalf("second prewarm: %d listings, spawns %v; want the same daemon, listed once", n, readLines(spawnLog))
	}

	PrewarmInspectServeDir(context.Background(), dir, bin, nil)
	waitFor("the Inspect daemon's listing", func() bool { return listings() == 2 })
	spawns := readLines(spawnLog)
	if len(spawns) != 2 || !strings.Contains(spawns[1], "--vfs-read-chunk-size 1M") {
		t.Fatalf("spawns %v, want a second daemon with Inspect's 1M chunks", spawns)
	}
}

// Through the daemon, ListRemote lists exactly what `rclone lsjson` does;
// the daemon is reachable only through its private socket with its random
// credentials, and stops, socket folder and all, when closed.
func TestListRemoteThroughDaemonMatchesLsjson(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't installed")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	root := t.TempDir()
	for _, f := range []string{"Backups/Letra A/X.tar.enc", "Backups/Letra A/Y.tar.enc", "Backups/Letra A/Sub/Z.tar.enc", "Backups/notes.txt"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	opts := []ListOptions{
		{RemoteDir: ":local:" + root + "/Backups/Letra A"},
		{RemoteDir: ":local:" + root + "/Backups"},
		{RemoteDir: ":local:" + root + "/Backups", Recursive: true, IncludeAll: true},
	}
	EnableRemoteListDaemon(false)
	var want [][]RemoteEntry
	for _, o := range opts {
		entries, err := ListRemote(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, entries)
	}

	EnableRemoteListDaemon(true)
	defer EnableRemoteListDaemon(false)
	for i, o := range opts {
		got, err := ListRemote(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Fatalf("%+v through the daemon:\n%+v\nwith lsjson:\n%+v", o, got, want[i])
		}
	}

	running := warmPool.running(openModeStream)
	if len(running) != 1 {
		t.Fatalf("%d daemons listed, want one", len(running))
	}
	daemon := running[0].serveProc
	warmPool.release(running[0])
	if st, err := os.Stat(daemon.dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("socket folder %s: %v, want mode 0700", daemon.dir, err)
	}
	signed := daemon.httpCli.Transport.(signedTransport)
	if args := strings.Join(daemon.cmd.Args, " "); strings.Contains(args, signed.user) || strings.Contains(args, signed.pass) {
		t.Fatal("the daemon's credentials are on its command line")
	}
	for what, req := range map[string]*http.Request{
		"call": httptest.NewRequest(http.MethodPost, "http://rclone/core/version", strings.NewReader("{}")),
		"read": httptest.NewRequest(http.MethodGet, "http://rclone"+rcdPath(":local:"+root+"/Backups/notes.txt"), nil),
	} {
		req.Header.Set("Content-Type", "application/json")
		resp, err := signed.Transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a %s without the credentials got HTTP %d, want 401", what, resp.StatusCode)
		}
	}

	// A missing folder is an answer: no lsjson looks for it again.
	if _, err := ListRemote(ctx, ListOptions{RemoteDir: ":local:" + root + "/Nope"}); !errors.Is(err, errRemoteNotFound) {
		t.Fatalf("missing folder: %v", err)
	}

	CloseWarmServes()
	if !daemon.ended() {
		t.Fatal("the daemon still runs after CloseWarmServes")
	}
	if _, err := os.Stat(daemon.dir); !os.IsNotExist(err) {
		t.Fatalf("socket folder left behind: %v", err)
	}
}
