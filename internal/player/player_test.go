package player

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/transfer"
)

func init() { nyaa.NoSwarms = true } // nobody on the network is asked for what tests make up

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*37 + int(seed)) % 251)
	}
	return b
}

type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

// waitServed polls the served counter: the client can read the last bytes
// a moment before the server goroutine records them.
func waitServed(t *testing.T, sess *Session, want int64) Stats {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := sess.Stats()
		if st.BytesServed == want && st.Active == 0 {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("served = %d (active %d), want %d", st.BytesServed, st.Active, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func get(t *testing.T, method, u, rng string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, body
}

func TestServerRangeHeadPlaylistIndexStatsAndClose(t *testing.T) {
	ep1 := pattern(800_000, 1)
	ep2 := pattern(50_000, 2)
	var opens atomic.Int32
	var served atomic.Int64
	closed := make(chan struct{})
	lib := &Library{Items: []Item{
		{
			Name: "[Grp] Show - 01 {1080p}.mkv", Title: "Season 1/ep01 <b>", Size: int64(len(ep1)), Badge: "[Anitsu]", Origin: "a/1",
			OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
				opens.Add(1)
				return io.NopCloser(bytes.NewReader(ep1[off:])), nil
			},
		},
		{
			Name: "ep02.mp4", Title: "Season 1/ep02", Size: int64(len(ep2)), Badge: "[Local]", Origin: "a/2",
			OpenSeeker: func(context.Context) (io.ReadSeekCloser, error) {
				return nopSeekCloser{bytes.NewReader(ep2)}, nil
			},
		},
	}}
	lib.AddCloser(func() { close(closed) })
	lib.AddStatus(func() string { return "swarm: 3 seeders" })

	sess, err := Serve(context.Background(), lib, ServeOptions{OnBytes: func(n int64) { served.Add(n) }})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if sess.Shared() {
		t.Fatalf("default bind must be local-only")
	}

	u1 := sess.ItemURL(0)
	if !strings.HasPrefix(u1, "http://127.0.0.1:") || !strings.HasSuffix(u1, "/1/%5BGrp%5D%20Show%20-%2001%20%7B1080p%7D.mkv") {
		t.Fatalf("unexpected item URL %q", u1)
	}
	resp, body := get(t, http.MethodGet, u1, "bytes=1000-1999")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep1[1000:2000]) {
		t.Fatalf("range GET = %d len=%d", resp.StatusCode, len(body))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/x-matroska" {
		t.Fatalf("Content-Type = %q", ct)
	}
	// A seek far ahead (past what the first read fetched) opens the source
	// again exactly at the requested offset.
	resp, body = get(t, http.MethodGet, u1, "bytes=650000-")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep1[650000:]) {
		t.Fatalf("open-ended range GET = %d len=%d", resp.StatusCode, len(body))
	}
	if n := opens.Load(); n != 2 {
		t.Fatalf("expected 2 upstream opens, got %d", n)
	}
	// Reading again what was served comes from the session cache.
	resp, body = get(t, http.MethodGet, u1, "bytes=700000-700999")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep1[700000:701000]) || opens.Load() != 2 {
		t.Fatalf("cached range GET = %d len=%d opens=%d", resp.StatusCode, len(body), opens.Load())
	}
	// HEAD answers size probes without touching the source.
	resp, _ = get(t, http.MethodHead, u1, "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Length") != strconv.Itoa(len(ep1)) || opens.Load() != 2 {
		t.Fatalf("HEAD = %d len=%q opens=%d", resp.StatusCode, resp.Header.Get("Content-Length"), opens.Load())
	}
	resp, body = get(t, http.MethodGet, sess.ItemURL(1), "")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, ep2) || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("full GET item 2 = %d len=%d ct=%q", resp.StatusCode, len(body), resp.Header.Get("Content-Type"))
	}

	// Token is required; the bare token redirects to the index.
	bad := strings.Replace(u1, sess.token, strings.Repeat("0", len(sess.token)), 1)
	if resp, _ = get(t, http.MethodGet, bad, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong token = %d, want 404", resp.StatusCode)
	}
	if resp, _ = get(t, http.MethodPost, u1, ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405", resp.StatusCode)
	}
	if resp, _ = get(t, http.MethodGet, "http://"+sess.localHost+"/"+sess.token, ""); resp.StatusCode != http.StatusFound {
		t.Fatalf("bare token = %d, want redirect", resp.StatusCode)
	}

	resp, body = get(t, http.MethodGet, sess.PlaylistURL(0), "")
	pl := string(body)
	if !strings.HasPrefix(pl, "#EXTM3U\n") || !strings.Contains(pl, "#EXTINF:-1,Season 1/ep01 <b>\n"+u1+"\n") || !strings.Contains(pl, sess.ItemURL(1)) {
		t.Fatalf("unexpected playlist:\n%s", pl)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "audio/x-mpegurl") {
		t.Fatalf("playlist Content-Type = %q", resp.Header.Get("Content-Type"))
	}
	_, body = get(t, http.MethodGet, sess.PlaylistURL(1), "")
	if strings.Contains(string(body), u1) || !strings.Contains(string(body), sess.ItemURL(1)) {
		t.Fatalf("playlist from item 2 should skip item 1:\n%s", body)
	}
	_, body = get(t, http.MethodGet, sess.IndexURL(), "")
	if !strings.Contains(string(body), "Season 1/ep01 &lt;b&gt;") || !strings.Contains(string(body), "playlist.m3u") {
		t.Fatalf("index page missing escaped titles or playlist link:\n%s", body)
	}

	if u, mime := sess.LaunchURL(0, true); u != sess.PlaylistURL(0) || mime != "audio/x-mpegurl" {
		t.Fatalf("LaunchURL(0) = %q %q, want playlist", u, mime)
	}
	if u, mime := sess.LaunchURL(1, true); u != sess.ItemURL(1) || mime != "video/mp4" {
		t.Fatalf("LaunchURL(last) = %q %q, want the item itself", u, mime)
	}
	if u, mime := sess.LaunchURL(0, false); u != u1 || mime != "video/x-matroska" {
		t.Fatalf("LaunchURL without playlist support = %q %q, want the item", u, mime)
	}

	want := int64(1000 + len(ep1) - 650000 + 1000 + len(ep2))
	st := waitServed(t, sess, want)
	if served.Load() != want {
		t.Fatalf("OnBytes callback got %d, want %d", served.Load(), want)
	}
	if st.LastItem != 1 || st.Requests != 5 || st.Active != 0 || st.Source != "swarm: 3 seeders" {
		t.Fatalf("unexpected stats %+v", st)
	}

	sess.Close()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatalf("library closers did not run")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatalf("Done not closed after Close")
	}
	if _, err := http.Get(u1); err == nil {
		t.Fatalf("server still answering after Close")
	}
}

func TestServeClosesWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	lib := &Library{Items: []Item{{Name: "a.mkv", Size: 1, OpenAt: func(context.Context, int64) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("x")), nil
	}}}}
	sess, err := Serve(ctx, lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("session did not stop with its context")
	}
	if _, err := Serve(context.Background(), &Library{}, ServeOptions{}); err == nil {
		t.Fatalf("expected an error for an empty library")
	}
}

func TestParseBindRelTitlesAndPickMedia(t *testing.T) {
	for in, want := range map[string][3]any{
		"":            {"127.0.0.1", false, false},
		"localhost":   {"127.0.0.1", false, false},
		"lan":         {"0.0.0.0", true, false},
		"0.0.0.0":     {"0.0.0.0", true, false},
		"192.168.0.7": {"192.168.0.7", false, true},
		"[::1]":       {"::1", false, false},
	} {
		h, wc, ex := parseBind(in)
		if h != want[0] || wc != want[1] || ex != want[2] {
			t.Errorf("parseBind(%q) = %q %v %v, want %v", in, h, wc, ex, want)
		}
	}
	got := relTitles([]string{"Animes/X/Season 1/ep01.mkv", "Animes/X/Season 2/ep01.mkv"})
	if got[0] != "Season 1/ep01.mkv" || got[1] != "Season 2/ep01.mkv" {
		t.Fatalf("relTitles = %q", got)
	}
	if got := relTitles([]string{"Animes/X/ep01.mkv"}); got[0] != "ep01.mkv" {
		t.Fatalf("relTitles single = %q", got)
	}
	if idx := pickMedia([]string{"a.txt", "b.flac", "c.mkv"}); len(idx) != 1 || idx[0] != 2 {
		t.Fatalf("videos must win over audio: %v", idx)
	}
	if idx := pickMedia([]string{"a.txt", "b.flac", "c.mp3"}); len(idx) != 2 {
		t.Fatalf("audio fallback expected: %v", idx)
	}
}

func writeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveLocalFolderNaturalOrderAudioFallbackAndSeek(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Show")
	ep2 := pattern(4096, 5)
	writeFile(t, filepath.Join(show, "Season 2", "ep10.mkv"), pattern(10, 1))
	writeFile(t, filepath.Join(show, "Season 1", "ep10.mkv"), pattern(10, 2))
	writeFile(t, filepath.Join(show, "Season 1", "ep2.mkv"), ep2)
	writeFile(t, filepath.Join(show, "notes.txt"), []byte("x"))
	writeFile(t, filepath.Join(show, ".trash", "old.mkv"), []byte("x"))
	ost := filepath.Join(root, "OST")
	writeFile(t, filepath.Join(ost, "02.flac"), []byte("b"))
	writeFile(t, filepath.Join(ost, "01.flac"), []byte("a"))

	lib, err := Resolve(context.Background(), []string{"local:" + show, ost, "local:" + show}, ResolveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, it := range lib.Items {
		titles = append(titles, it.Title)
	}
	want := []string{"Season 1/ep2.mkv", "Season 1/ep10.mkv", "Season 2/ep10.mkv", "01.flac", "02.flac"}
	if strings.Join(titles, "|") != strings.Join(want, "|") {
		t.Fatalf("titles = %q, want %q", titles, want)
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	resp, body := get(t, http.MethodGet, sess.ItemURL(0), "bytes=100-")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep2[100:]) {
		t.Fatalf("local range GET = %d len=%d", resp.StatusCode, len(body))
	}
	waitServed(t, sess, int64(len(ep2)-100)) // sendfile path must still count bytes

	if _, err := Resolve(context.Background(), []string{filepath.Join(show, "notes.txt")}, ResolveOptions{}); err == nil {
		t.Fatalf("expected an error for a non-media file")
	}
}

func TestResolveAnitsuFolderStreamsWithRangeRequests(t *testing.T) {
	ep1 := pattern(300_000, 7)
	ep2 := pattern(1000, 8)
	files := map[string][]byte{
		"Animes/Letra S/Show/ep01.mkv": ep1,
		"Animes/Letra S/Show/ep02.mkv": ep2,
		"Animes/Letra S/Show/info.txt": []byte("x"),
	}
	var mu sync.Mutex
	var ranges []string
	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if p != "Animes/Letra S/Show" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var list []anitsu.FileInfo
			for _, n := range []string{"ep02.mkv", "info.txt", "ep01.mkv"} {
				list = append(list, anitsu.FileInfo{Name: n, Size: int64(len(files[p+"/"+n]))})
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: list})
		case "/api/download":
			data, ok := files[r.URL.Query().Get("path")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			mu.Unlock()
			http.ServeContent(w, r, "f.mkv", time.Time{}, bytes.NewReader(data))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Resolve(context.Background(), []string{"Animes/Letra S/Show"}, ResolveOptions{}); err == nil {
		t.Fatalf("expected an error without an Anitsu client")
	}
	var statuses []string
	lib, err := Resolve(context.Background(), []string{"Animes/Letra S/Show"}, ResolveOptions{
		Client:   client,
		OnStatus: func(s string) { statuses = append(statuses, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.Items) != 2 || lib.Items[0].Name != "ep01.mkv" || lib.Items[1].Name != "ep02.mkv" || lib.Items[0].Badge != "[Anitsu]" {
		t.Fatalf("unexpected items %+v", lib.Items)
	}
	if len(statuses) == 0 {
		t.Fatalf("expected status updates while mapping")
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	mu.Lock()
	before := len(ranges)
	mu.Unlock()
	if resp, _ := get(t, http.MethodHead, sess.ItemURL(0), ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD = %d", resp.StatusCode)
	}
	resp, body := get(t, http.MethodGet, sess.ItemURL(0), "bytes=250000-")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep1[250000:]) {
		t.Fatalf("proxied range = %d len=%d", resp.StatusCode, len(body))
	}
	mu.Lock()
	got := append([]string(nil), ranges[before:]...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "bytes=250000-" {
		t.Fatalf("expected one upstream request starting at the seek offset, got %q", got)
	}

	// Files the caller already listed (TUI siblings) resolve without any
	// request, in the given order.
	reqBefore := reqs.Load()
	lib2, err := Resolve(context.Background(), []string{"/Animes/Letra S/Show/ep02.mkv", "Animes/Letra S/Show/ep01.mkv"}, ResolveOptions{
		Client: client,
		KnownSizes: map[string]int64{
			"/Animes/Letra S/Show/ep02.mkv": int64(len(ep2)),
			"Animes/Letra S/Show/ep01.mkv":  int64(len(ep1)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lib2.Close()
	if n := reqs.Load() - reqBefore; n != 0 {
		t.Fatalf("known files must not be probed, got %d request(s)", n)
	}
	if len(lib2.Items) != 2 || lib2.Items[0].Name != "ep02.mkv" || lib2.Items[1].Size != int64(len(ep1)) {
		t.Fatalf("unexpected known-size items %+v", lib2.Items)
	}
}

func buildArchive(t *testing.T, dest, password string, names []string, data map[string][]byte) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ew, err := crypto.NewEncryptWriter(f, password)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(data[n])), ModTime: time.Now(), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data[n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestResolveEncryptedArchiveEntriesAndSeek(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	arch := filepath.Join(t.TempDir(), "Show.tar.enc")
	names := []string{"Show/Season 1/ep01.mkv", "Show/Season 1/ep02.mkv", "Show/Season 2/ep01.mkv", "Show/cover.jpg"}
	data := map[string][]byte{}
	for i, n := range names {
		data[n] = pattern(70_000+i*1111, byte(i+1))
	}
	buildArchive(t, arch, "pw", names, data)

	target := "remote:" + arch + "|Show/Season 1"
	if _, err := Resolve(context.Background(), []string{target}, ResolveOptions{}); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("expected a password error, got %v", err)
	}
	var indexed *archive.ArchiveIndex
	lib, err := Resolve(context.Background(), []string{target}, ResolveOptions{
		Password: "pw",
		OnIndex:  func(_ string, idx *archive.ArchiveIndex) { indexed = idx },
	})
	if err != nil {
		t.Fatal(err)
	}
	if indexed == nil {
		t.Fatalf("expected the peeked index to be reported for caching")
	}
	if len(lib.Items) != 2 || lib.Items[0].Title != "ep01.mkv" || lib.Items[1].Title != "ep02.mkv" || lib.Items[0].Badge != "[Rem]" {
		t.Fatalf("unexpected items %+v", lib.Items)
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	want := data["Show/Season 1/ep02.mkv"]
	resp, body := get(t, http.MethodGet, sess.ItemURL(1), "bytes=33-40000")
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, want[33:40001]) {
		t.Fatalf("decrypted range = %d len=%d", resp.StatusCode, len(body))
	}

	// A plain path ending in .tar.enc plays the whole container (videos only).
	lib2, err := Resolve(context.Background(), []string{arch}, ResolveOptions{Password: "pw", IndexCache: map[string]*archive.ArchiveIndex{arch: indexed}})
	if err != nil {
		t.Fatal(err)
	}
	defer lib2.Close()
	if len(lib2.Items) != 3 {
		t.Fatalf("expected the 3 videos of the container, got %d", len(lib2.Items))
	}
}

// seedRelease shares a release from this device, and returns what to resolve
// for it, and how.
func seedRelease(t *testing.T, files map[string][]byte) (target string, opts ResolveOptions) {
	t.Helper()
	seedBase := t.TempDir()
	rel := "[Grp] Show (1080p)"
	for name, data := range files {
		writeFile(t, filepath.Join(seedBase, rel, name), data)
	}
	var info metainfo.Info
	info.PieceLength = 16 * 1024
	if err := info.BuildFromFilePath(filepath.Join(seedBase, rel)); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var mi metainfo.MetaInfo
	mi.InfoBytes = infoBytes
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	torrentBytes := buf.Bytes()
	hashDir := filepath.Join(seedBase, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(seedBase, rel), filepath.Join(hashDir, rel)); err != nil {
		t.Fatal(err)
	}
	seeder, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	st, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download/777.torrent" {
			_, _ = w.Write(torrentBytes)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return "nyaa:" + srv.URL + "/download/777.torrent", ResolveOptions{
		NyaaBaseURL:       srv.URL,
		TempDir:           t.TempDir(),
		TorrentPeers:      seeder.PeerInfo(),
		DisableTorrentNet: true,
	}
}

func TestResolveNyaaTorrentStreamsFromLocalSwarm(t *testing.T) {
	ep1 := pattern(200_000, 3)
	ep2 := pattern(90_000, 4)
	target, opts := seedRelease(t, map[string][]byte{"Show - 02.mkv": ep2, "Show - 01.mkv": ep1, "readme.txt": []byte("hello")})
	stageParent := opts.TempDir
	lib, err := Resolve(context.Background(), []string{target}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.Items) != 2 || lib.Items[0].Name != "Show - 01.mkv" || lib.Items[1].Name != "Show - 02.mkv" || lib.Items[0].Badge != "[Nyaa]" {
		t.Fatalf("unexpected torrent items %+v", lib.Items)
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	fetch := func(u, rng string) []byte {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", u, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", u, err)
		}
		return b
	}
	if got := fetch(sess.ItemURL(1), "bytes=70000-"); !bytes.Equal(got, ep2[70000:]) {
		t.Fatalf("torrent range mismatch: len=%d", len(got))
	}
	if got := fetch(sess.ItemURL(0), ""); !bytes.Equal(got, ep1) {
		t.Fatalf("torrent full read mismatch: len=%d", len(got))
	}
	if s := sess.Stats().Source; !strings.Contains(s, "swarm:") {
		t.Fatalf("expected swarm status, got %q", s)
	}
	sess.Close()
	left, _ := filepath.Glob(filepath.Join(stageParent, "anicli-nyaa-play-*"))
	if len(left) != 0 {
		t.Fatalf("torrent stage dir not removed on Close: %v", left)
	}
}

// Without joining the swarm, a torrent's files are listed just as they are
// played.
func TestListTorrent(t *testing.T) {
	target, opts := seedRelease(t, map[string][]byte{"Show - 02.mkv": pattern(9_000, 4), "Show - 01.mkv": pattern(9_000, 3), "OVA/Show - OVA.mkv": pattern(9_000, 5), "a.txt": []byte("a")})
	for _, targets := range [][]string{{target}, {target + "|OVA"}, {target + "|Show - 02.mkv", target + "|OVA/Show - OVA.mkv"}} {
		played, err := Resolve(t.Context(), targets, opts)
		if err != nil {
			t.Fatal(err)
		}
		played.Close()
		list := ResolveOptions{NyaaBaseURL: opts.NyaaBaseURL, TempDir: filepath.Join(t.TempDir(), "stage"), ListOnly: true}
		listed, err := Resolve(t.Context(), targets, list)
		if err != nil {
			t.Fatal(err)
		}
		listed.Close()
		if _, err := os.Stat(list.TempDir); err == nil {
			t.Error("it made room for the torrent")
		}
		names := func(l *Library, row bool) (out []string) {
			for _, it := range l.Items {
				if row {
					it = TorrentFile(strings.TrimPrefix(target, "nyaa:"), it.Release, it.Path, it.Size)
					it.Badge, it.Rel = "[Nyaa]", strings.TrimPrefix(it.Path, it.Release+"/")
				}
				out = append(out, fmt.Sprint(it.Name, it.Size, it.Badge, it.Origin, it.Source, it.Path, it.Rel, it.Release))
			}
			return out
		}
		if a, b, c := names(played, false), names(listed, false), names(played, true); len(a) == 0 || !slices.Equal(a, b) || !slices.Equal(a, c) {
			t.Errorf("%q: played %q\nlisted %q\non a list %q", targets, a, b, c)
		}
	}
}

// Playing says at once which episodes of a torrent don't fit on the disk, and
// tells a player that asks for one of them. Who merges sees to that alone.
func TestResolveTorrentOnASmallDisk(t *testing.T) {
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	var room atomic.Int64
	transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: room.Load()} }
	ep1 := pattern(200_000, 3)
	files := map[string][]byte{"Show - 01.mkv": ep1, "Show - 02.mkv": pattern(400_000, 4), "extras.zip": pattern(900_000, 5)}

	target, opts := seedRelease(t, files)
	room.Store(100_000)
	var full *transfer.NoRoomError
	if _, err := Resolve(t.Context(), []string{target}, opts); !errors.As(err, &full) || full.Need != 200_000 || full.Dir != opts.TempDir {
		t.Fatalf("with room for no episode: %v", err)
	}
	if left, _ := os.ReadDir(opts.TempDir); len(left) != 0 {
		t.Errorf("%d folders are left of what isn't played", len(left))
	}
	for _, change := range []func(*ResolveOptions){
		func(o *ResolveOptions) { o.Pick = EveryFile },
		func(o *ResolveOptions) { o.HeadersOnly = true },
	} {
		other := opts
		change(&other)
		lib, err := Resolve(t.Context(), []string{target}, other)
		if err != nil {
			t.Fatal(err)
		}
		if len(lib.Warnings) != 0 {
			t.Errorf("warnings: %q", lib.Warnings)
		}
		lib.Close()
	}

	room.Store(300_000)
	target, opts = seedRelease(t, files) // a seeder that nobody hung up on
	lib, err := Resolve(t.Context(), []string{target}, opts)
	if err != nil {
		t.Fatal(err)
	}
	why := "Show - 02.mkv doesn't fit in " + opts.TempDir + ": it takes 390.6 KiB, and there are 293.0 KiB free"
	if len(lib.Warnings) != 1 || lib.Warnings[0] != why {
		t.Errorf("warnings: %q, want %q", lib.Warnings, why)
	}
	sess, err := Serve(t.Context(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if resp, _ := get(t, http.MethodHead, sess.ItemURL(1), ""); resp.StatusCode != http.StatusOK || sess.Stats().Trouble != "" {
		t.Errorf("HEAD = %d, trouble: %q", resp.StatusCode, sess.Stats().Trouble)
	}
	resp, body := get(t, http.MethodGet, sess.ItemURL(1), "")
	if resp.StatusCode != http.StatusInsufficientStorage || strings.TrimSpace(string(body)) != why || sess.Stats().Trouble != why {
		t.Errorf("GET of one that doesn't fit = %d %q, trouble: %q", resp.StatusCode, body, sess.Stats().Trouble)
	}
	if resp, body = get(t, http.MethodGet, sess.ItemURL(0), ""); resp.StatusCode != http.StatusOK || !bytes.Equal(body, ep1) {
		t.Errorf("GET of one that fits = %d, %d bytes", resp.StatusCode, len(body))
	}
}

func fakeExecutable(t *testing.T, sh, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!"+sh+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLauncherDetectionCommandsAndLaunch(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	dir := t.TempDir()
	fakeExecutable(t, sh, dir, "vlc", "exit 0")
	t.Setenv("PATH", dir)
	t.Setenv("TERMUX__USER_ID", "")

	if l := detectLauncher("linux", false); l.Name != "vlc" || l.Detach || !l.Playlists || l.ItemType {
		t.Fatalf("expected vlc, got %+v", l)
	}
	fakeExecutable(t, sh, dir, "mpv", "exit 0")
	if l := detectLauncher("linux", false); l.Name != "mpv" {
		t.Fatalf("mpv must be preferred, got %+v", l)
	}
	fakeExecutable(t, sh, dir, "am", "exit 0")
	l := detectLauncher("linux", true)
	if l.Name != "android" || !l.Detach || !l.Playlists || !l.ItemType {
		t.Fatalf("Termux must hand the playlist to an Android intent typed as the video, got %+v", l)
	}
	args := strings.Join(l.ExpandArgs("http://x/1/a.mkv", "video/x-matroska", "a"), " ")
	if args != "start --user 0 -a android.intent.action.VIEW -d http://x/1/a.mkv -t video/x-matroska" {
		t.Fatalf("unexpected intent args %q", args)
	}

	if l, err := ResolveLauncher("none"); err != nil || l.Enabled() {
		t.Fatalf("none must disable launching: %+v %v", l, err)
	}
	l, err = ResolveLauncher(`mpv --fs "--title=My Anime"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.ExpandArgs("U", "M", "T"); strings.Join(got, "|") != "--fs|--title=My Anime|U" {
		t.Fatalf("args = %q", got)
	}
	l, err = ResolveLauncher("vlc --meta-title={title} {url} --play-and-exit")
	if err != nil {
		t.Fatal(err)
	}
	if got := l.ExpandArgs("U", "M", "T"); strings.Join(got, "|") != "--meta-title=T|U|--play-and-exit" {
		t.Fatalf("template args = %q", got)
	}
	if _, err := ResolveLauncher("no-such-player"); err == nil {
		t.Fatalf("expected an error for a missing player")
	}
	if _, err := splitCommand(`mpv "open`); err == nil {
		t.Fatalf("expected an error for an unclosed quote")
	}

	// Launching passes the URL and reports a quick exit as a hand-off.
	out := filepath.Join(dir, "args.txt")
	fakeExecutable(t, sh, dir, "fakeplayer", fmt.Sprintf(`printf '%%s\n' "$@" > %q`, out))
	l, err = ResolveLauncher("fakeplayer --flag")
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.Launch("http://127.0.0.1:1/tok/1/a.mkv", "video/x-matroska", "a", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("fake player did not exit")
	}
	if p.Err() != nil || !p.HandedOff() {
		t.Fatalf("err=%v handedOff=%v", p.Err(), p.HandedOff())
	}
	got, _ := os.ReadFile(out)
	if string(got) != "--flag\nhttp://127.0.0.1:1/tok/1/a.mkv\n" {
		t.Fatalf("player got args %q", got)
	}
}

func TestNeedsForAndClassify(t *testing.T) {
	dir := t.TempDir()
	vid := filepath.Join(dir, "ep.mkv")
	writeFile(t, vid, []byte("x"))
	n := NeedsFor([]string{
		"Animes/Letra S/Show",
		"worldsub:/0:/Animes/X",
		vid,
		"local:" + dir,
		"gdrive:Backup/Show.tar.enc",
		"gdrive:Videos/ep.mkv",
		"nyaa:123456",
		"# comment",
		"",
	})
	if len(n.Anitsu) != 2 || !n.Password || !n.Torrent {
		t.Fatalf("unexpected needs %+v", n)
	}
	if n := NeedsFor([]string{vid, "gdrive:Videos", "Letra R/Re:Zero"}); len(n.Anitsu) != 1 || n.Password || n.Torrent {
		t.Fatalf("only the Anitsu path needs a client: %+v", n)
	}
	c := classify("remote:gdrive:Backup/A.tar.enc|Show/S1 => Other Name")
	if c.kind != kindArchive || c.src != "gdrive:Backup/A.tar.enc" || c.inner != "Show/S1" {
		t.Fatalf("unexpected archive classification %+v", c)
	}
	if c := classify(vid); c.kind != kindLocal || c.src != vid {
		t.Fatalf("absolute local path must stay local: %+v", c)
	}
	if c := classify("gdrive:Videos"); c.kind != kindRclone {
		t.Fatalf("rclone path expected: %+v", c)
	}
}

func TestFocusIndexMatchesAcrossPrefixes(t *testing.T) {
	items := []Item{
		{Origin: "/home/u/Show/Season 1/01.mkv"},
		{Origin: "/home/u/Show/Season 2/01.mkv"},
		{Origin: "remote:gdrive:B/Show.tar.enc|Show/Season 2/02.mkv"},
		{Origin: "nyaa:123|Show - 03.mkv"},
		{Origin: "remote:gdrive:B/Show.tar.enc|Show/Extras/NCOP.mkv", Was: "Show/Season 1/Opening.mkv"}, // moved in there
	}
	cases := map[string]int{
		"/home/u/Show/Season 2/01.mkv":                           1,
		"local:/home/u/Show/Season 1/01.mkv":                     0,
		"remote:gdrive:B/Show.tar.enc|Show/Season 2/02.mkv":      2,
		"nyaa:123|[Grp] Show/Show - 03.mkv":                      3,
		"Animes/Show/Season 2/01.MKV":                            1,
		"nothing.mkv":                                            -1,
		"remote:gdrive:B/Show.tar.enc|Show/Extras/NCOP.mkv":      4,
		"remote:gdrive:B/Show.tar.enc|Show/Season 1/Opening.mkv": 4,
		"": -1,
	}
	for focus, want := range cases {
		if got := FocusIndex(items, focus); got != want {
			t.Errorf("FocusIndex(%q) = %d, want %d", focus, got, want)
		}
	}
}

func TestLocalSendfileCountsProgressivelyDuringLongRange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.mkv")
	data := pattern(12<<20, 9)
	writeFile(t, p, data)
	lib, err := Resolve(context.Background(), []string{p}, ResolveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	resp, err := http.Get(sess.ItemURL(0))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	head := make([]byte, 6<<20)
	if _, err := io.ReadFull(resp.Body, head); err != nil {
		t.Fatal(err)
	}
	// The player paused mid-file: the first zero-copy chunk must already be
	// counted although the response is far from complete.
	deadline := time.Now().Add(3 * time.Second)
	for sess.Stats().BytesServed < sendfileChunk {
		if time.Now().After(deadline) {
			t.Fatalf("served counter stuck at %d while streaming a long range", sess.Stats().BytesServed)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := sess.Stats(); st.Active != 1 {
		t.Fatalf("expected one active response, got %d", st.Active)
	}
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(head, rest...), data) {
		t.Fatalf("local stream content mismatch")
	}
	waitServed(t, sess, int64(len(data)))
}

// flakyReader serves data from off but fails after limit bytes, like an
// upstream connection that timed out while the player was paused.
type flakyReader struct {
	data  []byte
	off   int
	limit int
	err   error
}

func (f *flakyReader) Read(p []byte) (int, error) {
	if f.limit <= 0 {
		return 0, f.err
	}
	if f.off >= len(f.data) {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), f.limit)], f.data[f.off:])
	f.off += n
	f.limit -= n
	return n, nil
}

func (f *flakyReader) Close() error { return nil }

func TestServerResumesUpstreamDropsAtCurrentOffset(t *testing.T) {
	prev := resumeBackoff
	resumeBackoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { resumeBackoff = prev })

	data := make([]byte, 3<<20)
	for i := range data {
		data[i] = byte(i*7 + i/251)
	}
	var mu sync.Mutex
	var opens []int64
	failures := []error{io.ErrUnexpectedEOF, io.EOF, errors.New("connection reset by peer")}
	open := func(_ context.Context, off int64) (io.ReadCloser, error) {
		mu.Lock()
		defer mu.Unlock()
		opens = append(opens, off)
		if k := len(opens) - 1; k < len(failures) {
			// Each early connection dies after 700 KiB (premature EOF included).
			return &flakyReader{data: data, off: int(off), limit: 700 << 10, err: failures[k]}, nil
		}
		return io.NopCloser(bytes.NewReader(data[off:])), nil
	}
	lib := &Library{Items: []Item{{Name: "ep.mkv", Title: "ep", Size: int64(len(data)), OpenAt: open}}}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	req, _ := http.NewRequest(http.MethodGet, sess.ItemURL(0), nil)
	req.Header.Set("Range", "bytes=100000-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("response must survive upstream drops: %v", err)
	}
	if !bytes.Equal(body, data[100000:]) {
		t.Fatalf("resumed body mismatch (%d bytes)", len(body))
	}
	mu.Lock()
	got := append([]int64(nil), opens...)
	mu.Unlock()
	want := []int64{100000, 100000 + 700<<10, 100000 + 1400<<10, 100000 + 2100<<10}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("must reopen exactly at the current offset: %v, want %v", got, want)
	}

	// A source that keeps failing without delivering bytes gives up
	// (bounded), so the player sees an error instead of a hang.
	dead := func(context.Context, int64) (io.ReadCloser, error) {
		return &flakyReader{limit: 0, err: io.ErrUnexpectedEOF}, nil
	}
	lib2 := &Library{Items: []Item{{Name: "x.mkv", Size: 1 << 20, OpenAt: dead}}}
	sess2, err := Serve(context.Background(), lib2, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess2.Close()
	resp2, err := http.Get(sess2.ItemURL(0))
	if err == nil {
		_, rerr := io.ReadAll(resp2.Body)
		resp2.Body.Close()
		if rerr == nil {
			t.Fatalf("dead upstream must abort the response, not fake a complete body")
		}
	}
}

func TestResolveRcloneRemoteFolderServesRangesAcrossRequests(t *testing.T) {
	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't installed")
	}
	// An env-defined remote of type local exercises the real rclone path
	// (lsjson listing + loopback serve http) without a config file.
	t.Setenv("RCLONE_CONFIG_LOC_TYPE", "local")
	root := t.TempDir()
	season := filepath.Join(root, "Show", "Season 1")
	if err := os.MkdirAll(season, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for i, name := range []string{"Show - 10.mkv", "Show - 02.mkv", "Show - 01.mkv"} {
		b := make([]byte, 300_000+i*1000)
		for j := range b {
			b[j] = byte(j*13 + i)
		}
		files[name] = b
		if err := os.WriteFile(filepath.Join(season, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(season, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := filepath.Join(root, "Show", "Season 2")
	if err := os.MkdirAll(s2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s2, "Show S2 - 01.mkv"), []byte("s2"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	lib, err := Resolve(ctx, []string{"loc:" + filepath.Join(root, "Show")}, ResolveOptions{RcloneBin: rclone})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, it := range lib.Items {
		titles = append(titles, it.Badge+" "+it.Title)
	}
	want := "[rclone] Season 1/Show - 01.mkv|[rclone] Season 1/Show - 02.mkv|[rclone] Season 1/Show - 10.mkv|[rclone] Season 2/Show S2 - 01.mkv"
	if strings.Join(titles, "|") != want {
		t.Fatalf("rclone folder must list media in natural order (seasons kept apart), got %q", titles)
	}
	sess, err := Serve(ctx, lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	src := files["Show - 02.mkv"]
	for _, off := range []int{123_456, 7, 250_000} { // later requests reuse the warm rclone source
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, sess.ItemURL(1), nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, src[off:]) {
			t.Fatalf("range %d-: status %d, %d bytes, err %v", off, resp.StatusCode, len(body), err)
		}
	}
}

func TestLaunchForRoutesPlaylistsAndWatchDetectsPlayersWithoutM3U(t *testing.T) {
	var items []Item
	for _, n := range []string{"ep01.mkv", "ep02.mp4", "ep03.mkv"} {
		items = append(items, Item{Name: n, Title: n, Size: 3, OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("abc"[off:])), nil
		}})
	}
	sess, err := Serve(context.Background(), &Library{Items: items}, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	desktop := Launcher{Name: "mpv", Path: "/x", Playlists: true}
	android := Launcher{Name: "android", Path: "/x", Detach: true, Playlists: true, ItemType: true}
	single := Launcher{Name: "x", Path: "/x"}
	cases := []struct {
		l          Launcher
		start      int
		playlist   bool
		u, mime    string
		isPlaylist bool
	}{
		{desktop, 1, true, sess.PlaylistURL(1), "audio/x-mpegurl", true},
		{android, 1, true, sess.PlaylistURL(1), "video/mp4", true}, // typed as the start episode
		{android, 0, true, sess.PlaylistURL(0), "video/x-matroska", true},
		{android, 2, true, sess.ItemURL(2), "video/x-matroska", false}, // last item: nothing follows
		{android, 0, false, sess.ItemURL(0), "video/x-matroska", false},
		{single, 0, true, sess.ItemURL(0), "video/x-matroska", false},
	}
	for i, c := range cases {
		u, mime, isPl := sess.LaunchFor(c.l, c.start, c.playlist)
		if u != c.u || mime != c.mime || isPl != c.isPlaylist {
			t.Fatalf("case %d: got %s %s %v, want %s %s %v", i, u, mime, isPl, c.u, c.mime, c.isPlaylist)
		}
	}

	get := func(method, u string) {
		t.Helper()
		req, _ := http.NewRequest(method, u, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	ctx := context.Background()
	const grace = 150 * time.Millisecond

	// A player reading the playlist asks for an episode: no fallback.
	mark := sess.Mark()
	get(http.MethodGet, sess.PlaylistURL(0))
	get(http.MethodGet, sess.ItemURL(0))
	if sess.WatchPlaylist(ctx, mark, grace, 2*time.Second) {
		t.Fatalf("a player that requested an item must not trigger the fallback")
	}

	// Playlist fetched, no episode requested: the player cannot read M3U.
	mark = sess.Mark()
	get(http.MethodGet, sess.PlaylistURL(0))
	t0 := time.Now()
	if !sess.WatchPlaylist(ctx, mark, grace, 2*time.Second) {
		t.Fatalf("a playlist fetched without any item request must be reported")
	}
	if el := time.Since(t0); el < grace {
		t.Fatalf("fallback must wait the grace period, fired after %v", el)
	}

	// Nothing fetched (chooser dismissed) or only probed with HEAD: give up
	// quietly at maxWait.
	mark = sess.Mark()
	get(http.MethodHead, sess.PlaylistURL(0))
	if sess.WatchPlaylist(ctx, mark, grace, 300*time.Millisecond) {
		t.Fatalf("a HEAD probe alone is not a playlist fetch")
	}

	// Ending the session ends the watch at once.
	mark = sess.Mark()
	get(http.MethodGet, sess.PlaylistURL(0))
	go func() { time.Sleep(30 * time.Millisecond); sess.Close() }()
	t0 = time.Now()
	if sess.WatchPlaylist(ctx, mark, 10*time.Second, time.Minute) || time.Since(t0) > 2*time.Second {
		t.Fatalf("closing the session must stop the watch without a fallback")
	}
}

// Episodes spread over two remotes play in their order.
func TestResolveFolderOnSeveralRemotes(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	var remotes []string
	for _, eps := range [][]string{{"ep01.mkv", "ep03.mkv"}, {"ep02.mkv", "ep10.mkv"}} {
		dir := t.TempDir()
		for _, ep := range eps {
			p := filepath.Join(dir, "Show", ep)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, pattern(1000, 1), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		remotes = append(remotes, ":local:"+dir)
	}
	archive.SetBackupRemotes(remotes)
	defer archive.SetBackupRemotes(nil)
	for _, r := range remotes {
		lib, err := Resolve(context.Background(), []string{r + "/Show"}, ResolveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range lib.Items {
			got = append(got, it.Title)
		}
		lib.Close()
		if want := "ep01.mkv ep02.mkv ep03.mkv ep10.mkv"; strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %s", r, got, want)
		}
	}
}

// What the player keeps of a container that was moved is where it is now.
func TestResolveMovedContainer(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	one, two := t.TempDir(), t.TempDir()
	archive.SetBackupRemotes([]string{":local:" + one, ":local:" + two})
	defer archive.SetBackupRemotes(nil)
	ep := pattern(300_000, 3)
	buildArchive(t, filepath.Join(one, "Show.tar.enc"), "pw", []string{"Show/ep01.mkv"}, map[string][]byte{"Show/ep01.mkv": ep})
	old, now := ":local:"+one+"/Show.tar.enc", ":local:"+two+"/Show.tar.enc"
	indexes := map[string]*archive.ArchiveIndex{}
	resolve := func(target, want string) *Library {
		t.Helper()
		lib, err := Resolve(t.Context(), []string{target}, ResolveOptions{Password: "pw", IndexCache: indexes, OnIndex: func(at string, idx *archive.ArchiveIndex) { indexes[at] = idx }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { lib.Close() })
		if want = "remote:" + want + "|Show/ep01.mkv"; len(lib.Items) != 1 || lib.Items[0].Origin != want {
			t.Fatalf("got %+v, want %s", lib.Items, want)
		}
		return lib
	}
	resolve(old, old)
	if err := os.Rename(filepath.Join(one, "Show.tar.enc"), filepath.Join(two, "Show.tar.enc")); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{old, "remote:" + old + "|Show/ep01.mkv"} {
		lib := resolve(target, now)
		sess, err := Serve(t.Context(), lib, ServeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if resp, body := get(t, http.MethodGet, sess.ItemURL(0), "bytes=1000-200000"); resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, ep[1000:200001]) {
			t.Errorf("%s: %d, %d bytes", target, resp.StatusCode, len(body))
		}
		sess.Close()
	}
}
