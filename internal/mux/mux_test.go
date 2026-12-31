package mux

import (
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
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seadex"
	anilist "anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
)

// TestMain keeps the torrent metadata cache out of the user's cache folder.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "rclone.conf"), nil, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir) // nothing goes to the user's folders
	os.Setenv("ANICLI_CACHE_DIR", dir)
	os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf")) // never the user's remotes
	anilist.APIURL = "http://127.0.0.1:1"                         // tests that look seasons up serve them
	albums.APIURL = "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	nyaa.NoSwarms = true // nobody on the network is asked for what tests make up
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skip(name + " unavailable")
	}
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

func ffmpeg(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, "ffmpeg", append([]string{"-nostdin", "-v", "error", "-y"}, args...)...)
}

// md5 of one stream's packets.
func streamMD5(t *testing.T, file, stream string) string {
	t.Helper()
	return ffmpeg(t, "-i", file, "-map", "0:"+stream, "-c", "copy", "-f", "md5", "-")
}

const srt = "1\n00:00:01,000 --> 00:00:02,000\n%\n\n"

func write(t *testing.T, p, data string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// makeVideo writes a 4 s video with one audio track per language and an
// English subtitle.
func makeVideo(t *testing.T, p string, freq string, langs ...string) string {
	t.Helper()
	sub := write(t, filepath.Join(t.TempDir(), "s.srt"), strings.ReplaceAll(srt, "%", "from "+filepath.Base(p)))
	args := []string{"-f", "lavfi", "-i", "testsrc2=s=160x90:r=25:d=4", "-i", sub}
	for range langs {
		args = append(args, "-f", "lavfi", "-i", "sine=d=4:f="+freq)
		freq += "0"
	}
	args = append(args, "-map", "0:v")
	for i := range langs {
		args = append(args, "-map", string(rune('2'+i))+":a")
	}
	args = append(args, "-map", "1:s", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-metadata:s:s:0", "language=eng")
	for i, l := range langs {
		args = append(args, "-metadata:s:a:"+string(rune('0'+i)), "language="+l)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, append(args, p)...)
	return p
}

// serveAnitsu serves the files of dir as the Anitsu folder remote.
func serveAnitsu(t *testing.T, remote, dir string) *anitsu.Client {
	t.Helper()
	srv := httptest.NewServer(anitsuFiles(remote, dir))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func anitsuFiles(remote, dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.Trim(r.URL.Query().Get("path"), "/")
		switch {
		case r.URL.Path == "/api/files" && p == remote:
			entries, _ := os.ReadDir(dir)
			var list []anitsu.FileInfo
			for _, e := range entries {
				st, _ := e.Info()
				list = append(list, anitsu.FileInfo{Name: e.Name(), Size: st.Size()})
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: list})
		case r.URL.Path == "/api/download" && strings.HasPrefix(p, remote+"/"):
			f, err := os.Open(filepath.Join(dir, filepath.Base(p)))
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			defer f.Close()
			http.ServeContent(w, r, "f.mkv", time.Time{}, f)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// seedTorrent seeds the folder dir on loopback and returns its .torrent.
func seedTorrent(t *testing.T, dir string) (torrentFile string, seeder *nyaa.Session) {
	t.Helper()
	torrentFile, seeder, _ = seedPieces(t, dir, 16<<10)
	return torrentFile, seeder
}

// seedPieces does so with pieces that are piece long.
func seedPieces(t *testing.T, dir string, piece int64) (torrentFile string, seeder *nyaa.Session, st *torrent.Torrent) {
	t.Helper()
	info := metainfo.Info{PieceLength: piece}
	if err := info.BuildFromFilePath(dir); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	torrentFile = write(t, filepath.Join(t.TempDir(), "release.torrent"), buf.String())
	base := t.TempDir()
	hashDir := filepath.Join(base, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(hashDir, filepath.Base(dir)), os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	seeder, err = nyaa.NewSession(base, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	st, err = seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	return torrentFile, seeder, st
}

func prepared(t *testing.T, ctx context.Context, opts Options) *Plan {
	t.Helper()
	p, err := Prepare(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if err := p.Analyze(ctx); err != nil {
		t.Fatal(err)
	}
	return p
}

func probe(t *testing.T, p string) inspect.VideoInfo {
	t.Helper()
	info, err := transfer.ProbeMedia(context.Background(), p, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// Video from Anitsu, dub from a torrent, subtitles from local files: saved
// locally, then uploaded.
func TestMergeAcrossSources(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	src := t.TempDir()
	for _, n := range []string{"1", "2"} {
		makeVideo(t, filepath.Join(src, "vid", "ep0"+n+".mkv"), "3"+n, "jpn")
		makeVideo(t, filepath.Join(src, "[Dub] Show (1080p)", "[Dub] Show - 0"+n+" [ABCDEF12].mkv"), "5"+n, "eng", "por")
		// "café" in Windows-1252, as old subtitle files come.
		write(t, filepath.Join(src, "subs", "Show - 0"+n+".pt-BR.srt"), strings.ReplaceAll(srt, "%", "caf\xe9 "+n))
	}
	torrentFile, seeder := seedTorrent(t, filepath.Join(src, "[Dub] Show (1080p)"))
	tmp := t.TempDir()
	opts := Options{
		Video: []string{"Animes/Letra S/Show/Season 1"},
		Audio: TrackSource{Targets: []string{"nyaa:" + torrentFile}, Langs: []string{"pt-br"}},
		Subs:  TrackSource{Targets: []string{filepath.Join(src, "subs")}, Keep: true},
		Resolve: player.ResolveOptions{
			Client:            serveAnitsu(t, "Animes/Letra S/Show/Season 1", filepath.Join(src, "vid")),
			TempDir:           tmp,
			TorrentPeers:      seeder.PeerInfo(),
			DisableTorrentNet: true,
		},
		Threads: 4, ChunkSizeMB: 4, RAMBufferMB: 32,
	}
	check := func(t *testing.T, n, out string) {
		t.Helper()
		vid := filepath.Join(src, "vid", "ep0"+n+".mkv")
		dub := filepath.Join(src, "[Dub] Show (1080p)", "[Dub] Show - 0"+n+" [ABCDEF12].mkv")
		if streamMD5(t, out, "v:0") != streamMD5(t, vid, "v:0") {
			t.Errorf("ep%s: the video changed", n)
		}
		info := probe(t, out)
		if len(info.Audio) != 1 || normLang(info.Audio[0].Language) != "por" || !info.Audio[0].Default {
			t.Fatalf("ep%s audio = %+v", n, info.Audio)
		}
		if streamMD5(t, out, "a:0") != streamMD5(t, dub, "a:1") {
			t.Errorf("ep%s: not the Portuguese track", n)
		}
		if s := info.Subtitles; len(s) != 2 || normLang(s[0].Language) != "por" || !s[0].Default || normLang(s[1].Language) != "eng" || s[1].Default {
			t.Fatalf("ep%s subtitles = %+v", n, info.Subtitles)
		}
		if got := ffmpeg(t, "-i", out, "-map", "0:s:0", "-f", "srt", "-"); !strings.Contains(got, "café "+n) {
			t.Errorf("ep%s subtitle text = %q", n, got)
		}
	}

	p := prepared(t, ctx, opts)
	if len(p.Jobs) != 2 || len(p.Unpaired) != 0 || p.Jobs[0].Err != nil || len(p.Jobs[0].Notes()) != 0 {
		t.Fatalf("plan = %+v, unpaired %v", p.Pairs(), p.Unpaired)
	}
	for i, j := range p.Jobs {
		if there := j.onDisk(); there <= 0 {
			t.Errorf("episode %d: %d bytes of its torrent are there after its header was read", i+1, there)
		}
	}
	dest := t.TempDir()
	res, err := p.Download(ctx, DownloadOptions{DestDir: dest})
	if err != nil || len(res.Files) != 2 || len(res.Failed) != 0 {
		t.Fatalf("Download = %+v, %v", res, err)
	}
	for _, n := range []string{"1", "2"} {
		check(t, n, filepath.Join(dest, "Show", "Season 1", "ep0"+n+".mkv"))
	}
	// The dub's data goes as each episode finishes, before Close.
	_ = filepath.WalkDir(tmp, func(f string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "[Dub]") && transfer.OnDisk(f) > 16<<10 { // the ends of its pieces may stay
			t.Errorf("torrent data left after its merge: %d bytes of %s", transfer.OnDisk(f), f)
		}
		return nil
	})
	p.Close()
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	// The same from the local dub (a seeder serves one session only),
	// uploaded through a temporary remote.
	opts.Audio.Targets = []string{filepath.Join(src, "[Dub] Show (1080p)")}
	remote, scratch := t.TempDir(), t.TempDir()
	so := transfer.StreamOptions{RemoteDir: remote, Password: "pw", DriveChunkSize: "8M"}
	p = prepared(t, ctx, opts)
	if found, err := p.FindUploaded(ctx, so); found != nil || err != nil {
		t.Fatalf("FindUploaded before the upload = %v, %v", found, err)
	}
	sres, err := p.Stream(ctx, StreamOptions{StreamOptions: so, TempRemote: scratch})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(remote, "Letra S", "Show.tar.enc")
	if sres.RemoteTarget != want || sres.FilesCount != 2 {
		t.Fatalf("Stream = %+v, want %s", sres, want)
	}
	if found, err := p.FindUploaded(ctx, so); err != nil || found == nil || found.RemotePath != want {
		t.Errorf("FindUploaded = %+v, %v", found, err)
	}
	if left, _ := os.ReadDir(scratch); len(left) != 0 {
		t.Errorf("temporary remote not emptied: %v", left)
	}
	pb, err := archive.OpenPlayback(ctx, want, archive.PlaybackOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	lib, err := player.Resolve(ctx, []string{"remote:" + want}, player.ResolveOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	for i, it := range lib.Items {
		n := string(rune('1' + i))
		if it.Path != "Show/Season 1/ep0"+n+".mkv" {
			t.Fatalf("entry %d = %q", i, it.Path)
		}
		rc, err := openItem(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		check(t, n, write(t, filepath.Join(t.TempDir(), "x.mkv"), string(data)))
	}
}

// Episodes picked one by one, and a dub from another folder of the same
// release: the torrent, then the container, is opened once for all of them.
func TestSourcesInOneReleaseShareASession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	release := filepath.Join(t.TempDir(), "[Grp] Show (1080p)")
	for _, n := range []string{"1", "2", "3"} {
		makeVideo(t, filepath.Join(release, "[Grp] Show - 0"+n+".mkv"), "3"+n, "jpn")
		makeVideo(t, filepath.Join(release, "Dub", "[Grp] Show - 0"+n+" [Dub].mkv"), "5"+n, "por")
	}
	check := func(t *testing.T, opts Options) {
		t.Helper()
		p := prepared(t, ctx, opts)
		if len(p.sessions) != 1 {
			t.Errorf("%d sessions for one source", len(p.sessions))
		}
		pairs := p.Pairs()
		if len(pairs) != 2 || len(p.Unpaired) != 1 || !strings.Contains(p.Unpaired[0].Name, "Show - 03 [Dub]") {
			t.Fatalf("pairs = %+v, unpaired = %+v", pairs, p.Unpaired)
		}
		dest := t.TempDir()
		res, err := p.Download(ctx, DownloadOptions{DestDir: dest})
		if err != nil || len(res.Files) != 2 || len(res.Failed) != 0 {
			t.Fatalf("Download = %+v, %v", res, err)
		}
		for i, out := range res.Files {
			n := string(rune('1' + i))
			if streamMD5(t, out, "v:0") != streamMD5(t, filepath.Join(release, "[Grp] Show - 0"+n+".mkv"), "v:0") ||
				streamMD5(t, out, "a:0") != streamMD5(t, filepath.Join(release, "Dub", "[Grp] Show - 0"+n+" [Dub].mkv"), "a:0") {
				t.Errorf("%s has the wrong tracks", filepath.Base(out))
			}
		}
	}

	t.Run("torrent", func(t *testing.T) {
		torrentFile, seeder := seedTorrent(t, release)
		check(t, Options{
			Video: []string{"nyaa:" + torrentFile + "|[Grp] Show - 01.mkv", "nyaa:" + torrentFile + "|[Grp] Show - 02.mkv"},
			Audio: TrackSource{Targets: []string{"nyaa:" + torrentFile + "|Dub"}},
			Resolve: player.ResolveOptions{
				TempDir: t.TempDir(), TorrentPeers: seeder.PeerInfo(), DisableTorrentNet: true,
			},
		})
	})
	t.Run("container", func(t *testing.T) {
		if _, err := exec.LookPath("rclone"); err != nil {
			t.Skip("rclone isn't available")
		}
		var plan paths.Plan
		_ = filepath.WalkDir(release, func(f string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				st, _ := d.Info()
				rel, _ := filepath.Rel(filepath.Dir(release), f)
				plan.Items = append(plan.Items, paths.PlannedItem{LocalPath: f, RelPath: filepath.ToSlash(rel), Size: st.Size()})
			}
			return nil
		})
		up, err := transfer.StreamToRemote(ctx, nil, plan, transfer.StreamOptions{RemoteDir: t.TempDir(), ContainerName: "Show", Password: "pw", Flat: true, DriveChunkSize: "8M"})
		if err != nil {
			t.Fatal(err)
		}
		in := "remote:" + up.RemoteTarget + "|" + filepath.Base(release) + "/"
		check(t, Options{
			Video:   []string{in + "[Grp] Show - 01.mkv", in + "[Grp] Show - 02.mkv", in + "[Grp] Show - 01.mkv"},
			Audio:   TrackSource{Targets: []string{in + "Dub"}},
			Resolve: player.ResolveOptions{TempDir: t.TempDir(), Password: "pw"},
		})
	})
}

func TestDownloadNeverReplacesASource(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	video := makeVideo(t, filepath.Join(dir, "Show", "Show - 01.mkv"), "30", "jpn")
	before, err := os.ReadFile(video)
	if err != nil {
		t.Fatal(err)
	}
	subs := write(t, filepath.Join(dir, "subtitle.srt"), strings.ReplaceAll(srt, "%", "hi"))
	opts := Options{
		Video:   []string{filepath.Join(dir, "Show")},
		Subs:    TrackSource{Targets: []string{subs}, Langs: []string{"por"}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	}
	merged := filepath.Join(dir, "Show", "Show - 01 [mux].mkv")
	for i, force := range []bool{true, false, true} {
		p := prepared(t, ctx, opts)
		if len(p.Jobs) != 1 {
			t.Fatalf("run %d takes its own output as a source: %+v", i, p.Pairs())
		}
		res, err := p.Download(ctx, DownloadOptions{DestDir: dir, Force: force})
		p.Close()
		if err != nil || len(res.Failed) != 0 {
			t.Fatalf("run %d: %+v, %v", i, res, err)
		}
		if got := append(res.Files, res.Skipped...); !slices.Equal(got, []string{merged}) || (len(res.Skipped) == 1) == force {
			t.Fatalf("run %d (force=%v): %+v", i, force, res)
		}
	}
	if after, err := os.ReadFile(video); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the source changed (%v)", err)
	}
	// The language comes from the request: a bare file doesn't state it.
	if s := probe(t, merged).Subtitles; len(s) != 1 || normLang(s[0].Language) != "por" {
		t.Errorf("subtitles = %+v", s)
	}

	// A copy of the source elsewhere, as a plain download leaves, is kept too.
	other := t.TempDir()
	write(t, filepath.Join(other, "Show", "Show - 01.mkv"), string(before))
	p := prepared(t, ctx, opts)
	res, err := p.Download(ctx, DownloadOptions{DestDir: other, Force: true})
	if err != nil || !slices.Equal(res.Files, []string{filepath.Join(other, "Show", "Show - 01 [mux].mkv")}) {
		t.Fatalf("over a copy: %+v, %v", res, err)
	}
}

func TestAnalyzeReportsProblems(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	video := makeVideo(t, filepath.Join(dir, "v", "Show - 01.mkv"), "30", "jpn")
	makeVideo(t, filepath.Join(dir, "v", "Show - 02.mkv"), "30", "jpn")
	ffmpeg(t, "-f", "lavfi", "-i", "sine=d=9", "-c:a", "flac", filepath.Join(dir, "Show - 01.mka"))
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "Show - 01.mka"), filepath.Join(dir, "a", "Show - 01.mka")); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, "-i", video, "-map", "0:a", "-c", "copy", filepath.Join(dir, "a", "Show - 02.mka"))
	p := prepared(t, ctx, Options{
		Video:   []string{filepath.Join(dir, "v")},
		Audio:   TrackSource{Targets: []string{filepath.Join(dir, "a")}, Langs: []string{"por"}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	})
	if len(p.Jobs) != 2 {
		t.Fatalf("pairs = %+v, %+v", p.Pairs(), p.Unpaired)
	}
	// 01: untagged, so taken for Portuguese, but 5 s longer than the video.
	if n := p.Jobs[0].Notes(); p.Jobs[0].Err != nil || len(n) != 1 || !strings.Contains(n[0], "lasts 00:09 and the video 00:04") {
		t.Errorf("job 1: %v, notes %q", p.Jobs[0].Err, n)
	}
	// 02: tagged Japanese, so it is not what was asked for.
	if err := p.Jobs[1].Err; err == nil || !strings.Contains(err.Error(), "has no audio in por (it has: jpn)") {
		t.Errorf("job 2: %v", err)
	}

	// An upload with an episode missing would pass for complete.
	remote := t.TempDir()
	if _, err := exec.LookPath("rclone"); err == nil {
		if _, err := p.Stream(ctx, StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: remote, Password: "pw"}}); err == nil {
			t.Error("Stream went ahead with a broken episode")
		}
		if left, _ := os.ReadDir(remote); len(left) != 0 {
			t.Errorf("uploaded anyway: %v", left)
		}
	}
	// A download does the others.
	res, err := p.Download(ctx, DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 1 || len(res.Failed) != 1 || !res.Failed[0].Known {
		t.Errorf("Download = %+v, %v", res, err)
	}
}

func TestCheckSpace(t *testing.T) {
	const gb = 1 << 30
	var jobs []*Job
	for range 10 {
		dub := &file{item: player.Item{Size: gb, Source: player.SourceTorrent}}
		jobs = append(jobs, &Job{pair: pair{video: &file{item: player.Item{Size: gb}}, audio: []sourced{{dub, 1}}, subs: []sourced{{dub, 1}}}})
	}
	for _, tc := range []struct {
		avail      int64
		remote     bool
		warn, fail bool
	}{
		{20 * gb, false, false, false},
		{11 * gb, false, true, false}, // ten episodes and one staged dub
		{6 * gb, false, true, false},  // the dubs could be read a stretch at a time
		{4 * gb, false, false, true},
		{4 * gb, true, false, false}, // finished ones wait on the remote
	} {
		b := (&Plan{tmpDir: "/tmp/anicli-mux-1"}).batch(jobs, "")
		b.Moved = tc.remote
		warn, err := b.CheckIn(transfer.Room{Bytes: tc.avail})
		if (warn != "") != tc.warn || (err != nil) != tc.fail {
			t.Errorf("%d GiB, remote %v: %q, %v", tc.avail/gb, tc.remote, warn, err)
		}
	}
}

// Torrents are fetched to the temporary folder: they count where that is the
// disk that the merged files go to, but for what is there by now.
func TestWhatMergesTake(t *testing.T) {
	const gb = 1 << 30
	there := int64(gb / 4)
	video := &file{item: player.Item{Size: gb, Source: player.SourceTorrent, OnDisk: func() int64 { return there }}}
	dub := &file{item: player.Item{Size: gb / 2, Source: player.SourceTorrent}} // that doesn't tell
	subs := &file{item: player.Item{Size: gb / 8, Source: player.SourceAnitsu}}
	jobs := []*Job{{Rel: "Show/01.mkv", pair: pair{video: video, audio: []sourced{{dub, 1}}, subs: []sourced{{subs, 1}, {dub, 2}}}}}
	p := &Plan{Jobs: jobs, tmpDir: filepath.Join(t.TempDir(), "anicli-mux-1")}
	if n := p.UploadBytes(nil); n != gb {
		t.Errorf("sends %d", n)
	}
	here := t.TempDir()
	if n := p.DownloadBytes(DownloadOptions{DestDir: here}); n != 2*gb+gb/2 {
		t.Errorf("takes %.2f GiB beside them", float64(n)/gb)
	}
	b := p.batch(jobs, "")
	b.Next().There = jobs[0].onDisk // while it is merged
	if n, _ := b.Need(); n != gb+3*gb/4+gb/2 {
		t.Errorf("takes %.2f GiB beside what is there", float64(n)/gb)
	}
	there = gb
	if n, _ := b.Need(); n != gb+gb/2 {
		t.Errorf("takes %.2f GiB beside what is there", float64(n)/gb)
	}
	if _, err := os.Stat("/dev/shm"); err == nil && !transfer.SameDisk("/dev/shm", here) {
		if n := p.DownloadBytes(DownloadOptions{DestDir: "/dev/shm/anicli-nothing"}); n != gb {
			t.Errorf("takes %.2f GiB of another disk", float64(n)/gb)
		}
	}
}

// A part that is left without its container has episodes too, and takes its
// place.
func TestStreamWhereAPartIsLeft(t *testing.T) {
	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	dir, remote := t.TempDir(), t.TempDir()
	stream := func(episodes ...string) (transfer.StreamResult, error) {
		var video []string
		for _, ep := range episodes {
			video = append(video, filepath.Join(dir, "Show", "Show - "+ep+".mkv"))
			if _, err := os.Stat(video[len(video)-1]); err != nil {
				makeVideo(t, video[len(video)-1], "30", "jpn")
				makeVideo(t, filepath.Join(dir, "Dub", "Show - "+ep+".mkv"), "50", "por")
			}
		}
		p := prepared(t, t.Context(), Options{
			Video:   video,
			Audio:   TrackSource{Targets: []string{filepath.Join(dir, "Dub")}, Langs: []string{"por"}, Keep: true},
			Resolve: player.ResolveOptions{TempDir: t.TempDir()},
		})
		return p.Stream(t.Context(), StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: remote, Password: "pw", RcloneBin: rclone}})
	}
	if _, err := stream("01"); err != nil {
		t.Fatal(err)
	}
	main, part := filepath.Join(remote, "Letra S", "Show.tar.enc"), filepath.Join(remote, "Letra S", "Show.part2.tar.enc")
	if err := os.Rename(main, part); err != nil {
		t.Fatal(err)
	}
	was, _ := os.ReadFile(part)
	if res, err := stream("01", "02"); err != nil || res.FilesCount != 1 || res.FilesPresent != 1 {
		t.Errorf("sent %d, and %d were there, %v", res.FilesCount, res.FilesPresent, err)
	}
	now, _ := os.ReadFile(main)
	if added, err := os.ReadFile(part); err != nil || !bytes.Equal(now, was) || bytes.Equal(added, was) {
		t.Errorf("the part didn't take the place of its container, or nothing was added: %v", err)
	}
}

// An upload merges everything before it sends anything: it looks at the disk
// and at the remote before the first episode, and at each one after that.
func TestStreamThatDoesNotFit(t *testing.T) {
	ctx := context.Background()
	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	dir := t.TempDir()
	for _, n := range []string{"01", "02", "03"} { // with the dub, they get larger than their videos
		makeVideo(t, filepath.Join(dir, "Show", "Show - "+n+".mkv"), "30", "jpn")
		makeVideo(t, filepath.Join(dir, "Dub", "Show - "+n+".mkv"), "50", "por")
	}
	fileSize := func(p string) int64 {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Size()
	}
	size := fileSize(filepath.Join(dir, "Show", "Show - 01.mkv"))
	plan := func(episodes ...string) *Plan {
		var video []string
		for _, ep := range episodes {
			video = append(video, filepath.Join(dir, "Show", "Show - "+ep+".mkv"))
		}
		return prepared(t, ctx, Options{
			Video:   video,
			Audio:   TrackSource{Targets: []string{filepath.Join(dir, "Dub")}, Langs: []string{"por"}, Keep: true},
			Resolve: player.ResolveOptions{TempDir: t.TempDir()},
		})
	}
	res, err := plan("01").Download(ctx, DownloadOptions{DestDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	made := res.Bytes
	if made < size*6/5 {
		t.Fatalf("merged files of %d bytes, of %d", made, size)
	}

	const plenty = 1 << 40
	for name, tc := range map[string]struct {
		disk, remote int64
		tempRemote   bool
		there        bool // the first two, in the container
		replace      bool
		done         int // episodes, until it ends
		warned, want string
	}{
		"the remote, from the start":  {disk: plenty, remote: size, want: "it doesn't fit on %s: the upload comes to about "},
		"the remote, after one":       {disk: plenty, remote: 3*size + size/20, done: 1, warned: "maybe it doesn't fit on %s: the upload comes to about ", want: "it doesn't fit on %s: the upload comes to about "},
		"the disk, from the start":    {disk: size, remote: plenty, want: "it doesn't fit: the merge takes about "},
		"the disk, after one":         {disk: 3*size + size/20, remote: plenty, done: 1, warned: "maybe it doesn't fit: the merge takes about ", want: "it doesn't fit: the merge still takes about "},
		"it fits":                     {disk: 4 * made, remote: 4 * made, done: 3},
		"it fits with temp_remote":    {disk: made * 11 / 10, remote: 8 * made, tempRemote: true, done: 3},
		"but temp_remote is there":    {disk: plenty, remote: 4 * made, tempRemote: true, done: 1, warned: "maybe it doesn't fit on %s: the upload comes to about ", want: "it doesn't fit on %s: the upload comes to about "},
		"the container has two":       {disk: 2 * made, remote: 2 * made, there: true, done: 3},
		"they are replaced":           {disk: plenty, remote: 2 * made, there: true, replace: true, done: 3},
		"they are replaced, too many": {disk: plenty, remote: made / 4, there: true, replace: true, done: 1, warned: "maybe it doesn't fit on %s: the upload comes to about ", want: "it doesn't fit on %s: the upload comes to about "},
	} {
		t.Run(name, func(t *testing.T) {
			remote, bin := t.TempDir(), filepath.Join(t.TempDir(), "rclone")
			script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in about*) echo '{\"free\": %d}'; exit;; esac\nexec %s \"$@\"\n", tc.remote, rclone)
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			opts := StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: remote, Password: "pw", DriveChunkSize: "8M", RcloneBin: rclone}}
			if tc.there {
				if _, err := plan("01", "02").Stream(ctx, opts); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadDir(filepath.Join(remote, "Letra S"))
			opts.RcloneBin = bin
			if tc.replace {
				opts.IfExists = archive.IfExistsReplace
			}
			if tc.tempRemote {
				opts.TempRemote = filepath.Join(remote, "tmp")
			}
			p := plan("01", "02", "03")
			old := transfer.RoomAt
			t.Cleanup(func() { transfer.RoomAt = old })
			transfer.RoomAt = func(string) transfer.Room {
				left := tc.disk
				merged, _ := filepath.Glob(filepath.Join(p.TempDir(), "*.mkv"))
				for _, m := range merged {
					left -= fileSize(m)
				}
				return transfer.Room{Bytes: max(0, left)}
			}
			var said []string
			tracker := transfer.NewTracker("t", func(s transfer.Snapshot) {
				if s.Caution != "" {
					said = append(said, s.Caution)
				}
			})
			opts.Tracker = tracker
			_, err := p.Stream(ctx, opts)
			folder := remote // the closest one to the container that is there
			if tc.there {
				folder = filepath.Join(remote, "Letra S")
			}
			at := func(s string) string { return strings.Replace(s, "%s", folder, 1) }
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), at(tc.want)) || !strings.HasSuffix(err.Error(), "(nothing was sent)") || !transfer.IsNoSpaceError(err)) {
				t.Fatalf("got %v", err)
			}
			if tc.warned == "" && len(said) > 0 || tc.warned != "" && (len(said) == 0 || !strings.HasPrefix(said[0], at(tc.warned))) {
				t.Errorf("warned with %q", said)
			}
			after, _ := os.ReadDir(filepath.Join(remote, "Letra S"))
			if sent := len(after) != len(before) || tc.replace && tc.want == ""; sent != (tc.want == "") {
				t.Errorf("%d containers were there, %d are now", len(before), len(after))
			}
			if tc.want != "" {
				if snap := tracker.Snapshot(); snap.DoneFiles != tc.done || snap.Stage != transfer.StageError || snap.Caution != "" {
					t.Errorf("ended after %d, at stage %v, with %q", snap.DoneFiles, snap.Stage, snap.Caution)
				}
			}
			if left, _ := os.ReadDir(filepath.Join(remote, "tmp")); len(left) != 0 {
				t.Errorf("left %v on temp_remote", left)
			}
		})
	}

	// The review tells before that.
	p := plan("01", "02", "03")
	ask := func(_ context.Context, remote string) (archive.Space, error) {
		return archive.Space{Free: size, Total: 10 * size, Used: 9 * size}, nil
	}
	opts := StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: "account:Animes", Password: "pw"}}
	remotes := p.AskRoom(ctx, nil, opts, ask)
	if _, err := p.CheckSpace(transfer.Room{Bytes: plenty}, "", nil, remotes); err == nil || !strings.HasPrefix(err.Error(), "it doesn't fit on account: the upload comes to about ") {
		t.Errorf("the review says %v", err)
	}
	if n := p.UploadBytes(nil); n < 3*size-3000 || n > 3*size+3000 {
		t.Errorf("sends %d, not 3 times %d", n, size)
	}
}

// Merging to this device checks the disk before, and before each episode.
func TestDownloadThatDoesNotFit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, n := range []string{"01", "02", "03"} {
		makeVideo(t, filepath.Join(dir, "Show", "Show - "+n+".mkv"), "30", "jpn")
		write(t, filepath.Join(dir, "subs", "Show - "+n+".srt"), strings.ReplaceAll(srt, "%", "hi"))
	}
	st, err := os.Stat(filepath.Join(dir, "Show", "Show - 01.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	size := st.Size()
	p := prepared(t, ctx, Options{
		Video:   []string{filepath.Join(dir, "Show")},
		Subs:    TrackSource{Targets: []string{filepath.Join(dir, "subs")}, Langs: []string{"por"}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	})
	dest := t.TempDir()
	opts := DownloadOptions{DestDir: dest}
	check := func(room int64, warn, fail bool) {
		t.Helper()
		w, err := p.CheckDownload(transfer.Room{Bytes: room}, opts)
		if (w != "") != warn || (err != nil) != fail {
			t.Errorf("with room for %d of %d: %q, %v", room, size, w, err)
		}
	}
	check(size, false, true)
	check(2*size, true, false)
	check(4*size, false, false)
	check(-1, false, false)

	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room {
		if done, _ := os.ReadDir(filepath.Join(dest, "Show")); len(done) == 2 {
			return transfer.Room{Bytes: size / 2}
		}
		return transfer.Room{Bytes: 2 * size}
	}
	var said []string
	tracker := transfer.NewTracker("t", func(s transfer.Snapshot) {
		if s.Caution != "" && !slices.Contains(said, s.Caution) {
			said = append(said, s.Caution)
		}
	})
	opts.Tracker = tracker
	res, err := p.Download(ctx, opts)
	if len(said) == 0 || !strings.HasPrefix(said[0], "maybe it doesn't fit: the merge takes about ") || !strings.Contains(said[0], " in "+dest+", and there are ") || tracker.Snapshot().Caution != "" {
		t.Errorf("warned with %q, and then %q", said, tracker.Snapshot().Caution)
	}
	var full *transfer.NoRoomError
	if !errors.As(err, &full) || !full.Begun || full.Dir != dest || full.Need < size*9/10 || full.Need > size*11/10 {
		t.Errorf("got %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(dest, "Show")); len(left) != 2 || len(res.Files) != 2 || len(res.Failed) != 1 || tracker.Snapshot().Stage != transfer.StageError {
		t.Errorf("%d files there, %+v", len(left), res)
	}
	check(size/3, false, true) // one is missing
	check(size*3/4, true, false)
}

// ffmpeg only knows that it can't read a source. If the source knows why, the
// merge says so.
func TestFailedMergeSaysWhatKeepsASourceFromBeingRead(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	video := makeVideo(t, filepath.Join(dir, "Show", "Show - 01.mkv"), "30", "jpn")
	p := prepared(t, ctx, Options{
		Video:   []string{video},
		Subs:    TrackSource{Targets: []string{write(t, filepath.Join(dir, "subtitle.srt"), strings.ReplaceAll(srt, "%", "hi"))}, Langs: []string{"por"}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	})
	const why = "disk nearly full: only what was downloaded plays"
	lib := &player.Library{Items: []player.Item{{Name: "x.mkv", Size: 1}}}
	lib.AddTrouble(func() string { return why })
	sess, err := player.Serve(ctx, lib, player.ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.sessions = append(p.sessions, sess)
	if err := os.Remove(video); err != nil {
		t.Fatal(err)
	}
	res, err := p.Download(ctx, DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Failed) != 1 || !strings.HasSuffix(res.Failed[0].Err.Error(), ": "+why) {
		t.Errorf("%+v, %v", res, err)
	}
}

func TestPrepareRejectsIncompleteRequests(t *testing.T) {
	for _, opts := range []Options{
		{},
		{Video: []string{"x"}},
		{Audio: TrackSource{Targets: []string{"x"}}},
	} {
		if _, err := Prepare(context.Background(), opts); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%+v: %v", opts, err)
		}
	}
}

func TestCloudBudget(t *testing.T) {
	cloud := func() *file { return &file{item: player.Item{Source: player.SourceAnitsu}} }
	local := &file{item: player.Item{Source: player.SourceLocal}}
	video, dub, dub2 := cloud(), cloud(), cloud()
	for name, tc := range map[string]struct {
		pair       pair
		chunk, ram int64
	}{
		"local subtitles take nothing": {pair{video: video, subs: []sourced{{local, 1}}}, 8 << 20, 64 << 20},
		"two cloud sources":            {pair{video: video, audio: []sourced{{dub, 1}}, subs: []sourced{{local, 1}}}, 32 << 20 / 6, 32 << 20},
		"one source for both":          {pair{video: video, audio: []sourced{{dub, 1}}, subs: []sourced{{dub, 1}}}, 32 << 20 / 6, 32 << 20},
		"four cloud sources":           {pair{video: video, audio: []sourced{{dub, 1}, {dub2, 2}}, subs: []sourced{{cloud(), 1}}}, 16 << 20 / 6, 16 << 20},
	} {
		p := Plan{opts: Options{Threads: 6, ChunkSizeMB: 8, RAMBufferMB: 64}, Jobs: []*Job{{pair: pair{video: video}}, {pair: tc.pair}}}
		p.countReads()
		if threads, chunk, ram := p.opts.cloudBudget(int(p.reads.Load())); threads != 6 || chunk != tc.chunk || ram != tc.ram {
			t.Errorf("%s: %d connections of %d in %d bytes", name, threads, chunk, ram)
		}
	}
}

// makeSubbed writes a file with one subtitle track per title, all with the
// text of their title. A title is "lang/name", with "!" in front of a forced
// one.
func makeSubbed(t *testing.T, p string, titles ...string) {
	t.Helper()
	args := []string{"-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=4"}
	var maps []string
	for i, title := range titles {
		lang, name, _ := strings.Cut(strings.TrimPrefix(title, "!"), "/")
		args = append(args, "-i", write(t, filepath.Join(t.TempDir(), "s.srt"), strings.ReplaceAll(srt, "%", name)))
		n := strconv.Itoa(i)
		flag := "0"
		if strings.HasPrefix(title, "!") {
			flag = "forced"
		}
		maps = append(maps, "-map", strconv.Itoa(i+1)+":0", "-metadata:s:s:"+n, "language="+lang, "-metadata:s:s:"+n, "title="+name, "-disposition:s:"+n, flag)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, append(append(append(args, "-map", "0:v"), maps...), "-c:v", "mpeg4", "-c:s", "srt", p)...)
}

// Two dubs, and subtitles picked one by one from two sources.
func TestSeveralSourcesAndTracks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	src := t.TempDir()
	in := func(parts ...string) string { return filepath.Join(append([]string{src}, parts...)...) }
	for _, n := range []string{"1", "2"} {
		makeVideo(t, in("v", "Show - 0"+n+".mkv"), "3"+n, "jpn")
		makeVideo(t, in("pt", "[PT] Show - 0"+n+".mkv"), "4"+n, "por")
		makeVideo(t, in("en", "Show - 0"+n+" [Dual].mkv"), "5"+n, "jpn", "eng")
		titles := []string{"por/Completa", "!por/Placas", "eng/Full"}
		if n == "2" {
			titles = titles[:1]
		}
		makeSubbed(t, in("s", "[Group] Show - 0"+n+".mkv"), titles...)
		write(t, in("fan", "[Fansub] Show - 0"+n+".por.srt"), strings.ReplaceAll(srt, "%", "fã"))
	}
	base := Options{
		Video:   []string{in("v")},
		Audio:   TrackSource{Targets: []string{in("pt"), in("en")}, Langs: []string{"por", "eng"}, Delays: []time.Duration{0, time.Second}},
		Subs:    TrackSource{Targets: []string{in("s"), in("fan")}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	}
	p := prepared(t, ctx, base)
	groups := func(kind transfer.MuxTrackKind) string {
		var out []string
		for i, g := range p.TrackGroups(kind) {
			mark := " "
			if g.On {
				mark = "*"
			}
			if g.On && g.Default {
				mark = ">"
			}
			out = append(out, fmt.Sprintf("%s%d. %s [%s] %d", mark, i+1, g, g.Label, g.Episodes))
		}
		return strings.Join(out, "\n")
	}
	expect := func(what, got string, want ...string) {
		t.Helper()
		if got != strings.Join(want, "\n") {
			t.Errorf("%s:\n%s\nwant\n%s", what, got, strings.Join(want, "\n"))
		}
	}
	expect("audio", groups(transfer.MuxAudio),
		">1. por FLAC mono [pt] 2", " 2. jpn FLAC mono [en] 2", "*3. eng FLAC mono [en] 2", " 4. jpn FLAC mono [of the video itself] 2")
	expect("subtitles", groups(transfer.MuxSubtitle),
		">1. por “Completa” SRT [s] 2", "*2. por “Placas” SRT (forced) [s] 1", "*3. eng “Full” SRT [s] 1", "*4. por SRT [fan] 2",
		" 5. eng ASS/SSA [of the video itself] 2")

	// Nothing is read again from here on.
	for _, j := range p.Jobs {
		for _, f := range j.files() {
			f.probe = nil
		}
	}
	if err := p.SelectTracks(transfer.MuxSubtitle, []string{"por placas", "4"}); err != nil {
		t.Fatal(err)
	}
	expect("picked", groups(transfer.MuxSubtitle),
		" 1. por “Completa” SRT [s] 2", ">2. por “Placas” SRT (forced) [s] 1", " 3. eng “Full” SRT [s] 1", "*4. por SRT [fan] 2",
		" 5. eng ASS/SSA [of the video itself] 2")
	if n := p.Jobs[1].Notes(); p.Jobs[1].Err != nil || !slices.Equal(n, []string{"no subtitle por “Placas” in this episode"}) {
		t.Errorf("episode without a picked track: %v, %q", p.Jobs[1].Err, n)
	}
	if got := p.Jobs[1].reads(); len(got) != 4 { // [Group] 02 gives nothing now
		t.Errorf("episode 2 reads %d files", len(got))
	}
	for pat, want := range map[string]string{"9": "number 9", "klingon": "klingon"} {
		if err := p.SelectTracks(transfer.MuxSubtitle, []string{pat}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("SelectTracks(%q) = %v", pat, err)
		}
	}
	full := p.TrackGroups(transfer.MuxSubtitle)[0].TrackID
	p.SetDefaultTrack(transfer.MuxSubtitle, full)
	// A new delay keeps what was picked; other languages do not.
	next := base.Audio
	next.Delays = []time.Duration{0, 500 * time.Millisecond}
	if err := p.Retrack(next, base.Subs); err != nil {
		t.Fatal(err)
	}
	expect("after a new delay", groups(transfer.MuxSubtitle),
		">1. por “Completa” SRT [s] 2", "*2. por “Placas” SRT (forced) [s] 1", " 3. eng “Full” SRT [s] 1", "*4. por SRT [fan] 2",
		" 5. eng ASS/SSA [of the video itself] 2")

	res, err := p.Download(ctx, DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 2 {
		t.Fatalf("Download = %+v, %v", res, err)
	}
	if got, want := p.Jobs[1].Tracks(), "video H.264 90p · audio por FLAC · audio eng FLAC +500 ms · subtitle por “Fansub” SRT · subtitle por “Completa” SRT"; got != want {
		t.Errorf("Tracks = %q, want %q", got, want)
	}
	info := probe(t, res.Files[0])
	if a := info.Audio; len(a) != 2 || normLang(a[0].Language) != "por" || !a[0].Default || normLang(a[1].Language) != "eng" || a[1].Default {
		t.Fatalf("audio = %+v", a)
	}
	if streamMD5(t, res.Files[0], "a:0") != streamMD5(t, in("pt", "[PT] Show - 01.mkv"), "a:0") ||
		streamMD5(t, res.Files[0], "a:1") != streamMD5(t, in("en", "Show - 01 [Dual].mkv"), "a:1") {
		t.Error("wrong audio tracks")
	}
	if got := ffprobeStart(t, res.Files[0], "a:0"); got != "0.000000" {
		t.Errorf("first dub starts at %s", got)
	}
	if got := ffprobeStart(t, res.Files[0], "a:1"); got != "0.500000" {
		t.Errorf("second dub starts at %s", got)
	}
	// The untitled one is told apart from the others by its group.
	var subs []string
	for _, s := range info.Subtitles {
		subs = append(subs, fmt.Sprintf("%s %s %v", normLang(s.Language), s.Title, s.Default))
	}
	if want := []string{"por Placas false", "por Fansub false", "por Completa true"}; !slices.Equal(subs, want) {
		t.Errorf("subtitles = %q, want %q", subs, want)
	}
	if got := ffmpeg(t, "-i", res.Files[0], "-map", "0:s:1", "-f", "srt", "-"); !strings.Contains(got, "fã") {
		t.Errorf("second subtitle = %q", got)
	}

	if next.Langs = nil; p.Retrack(next, base.Subs) != nil || len(p.chosen(transfer.MuxAudio)) != 3 {
		t.Errorf("without languages: %+v", p.chosen(transfer.MuxAudio))
	}
	if next.Delays = make([]time.Duration, 3); p.Retrack(next, base.Subs) == nil {
		t.Error("three delays for two sources were taken")
	}
}

func ffprobeStart(t *testing.T, file, stream string) string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_entries", "packet=pts_time", "-of", "csv=p=0", "-read_intervals", "%+#1", file).Output()
	if err != nil {
		t.Skip("ffprobe isn't available")
	}
	return strings.Trim(strings.TrimSpace(string(out)), ",")
}

// Each season's folder gets its own cover, if something was merged there.
func TestMergesGetTheirCovers(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer srv.Close()
	seasonstest.Serve(t, &anilist.APIURL, func(id int64) string { return fmt.Sprintf("%s/%d.png", srv.URL, id) })
	p := &Plan{
		opts: Options{IncludeCovers: true, Catalog: []catalog.Entry{{ID: 2, MALID: 2167, Name: "CLANNAD", Path: "Animes/Letra C", Title: "Clannad", Image: srv.URL + "/clannad.jpg"}}},
		Jobs: []*Job{{Rel: "CLANNAD/CLANNAD After Story/01.mkv"}, {Rel: "CLANNAD/CLANNAD After Story/02.mkv"}, {Rel: "CLANNAD/CLANNAD Movie/01.mkv"}, {Rel: "Other/01.mkv"}, {Rel: "Other/02.mkv"}},
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "CLANNAD", "CLANNAD After Story", "01.mkv"), "")
	write(t, filepath.Join(dir, "Other", "01.mkv"), "")                         // the 02 of each failed
	for _, own := range []string{"", "CLANNAD/CLANNAD After Story/cover.jpg"} { // the second time, one of the user's own is there
		if own != "" {
			if err := os.Remove(filepath.Join(dir, "CLANNAD", "CLANNAD After Story", "cover.png")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, filepath.FromSlash(own)), "mine")
		}
		p.saveCovers(t.Context(), dir)
		var got []string
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() != "01.mkv" {
				rel, _ := filepath.Rel(dir, path)
				data, _ := os.ReadFile(path)
				got = append(got, filepath.ToSlash(rel)+" "+string(data))
			}
			return err
		})
		want := []string{"CLANNAD/CLANNAD After Story/cover.png /4181.png", "CLANNAD/cover.jpg /clannad.jpg"}
		if own != "" {
			want[0] = own + " mine"
		}
		if !slices.Equal(got, want) {
			t.Errorf("saved %q", got)
		}
	}

	// An upload gets those of what is in it.
	plan := p.withCovers(t.Context(), paths.Plan{Items: []paths.PlannedItem{{RelPath: "CLANNAD/CLANNAD Movie/01.mkv"}}}, nil, "")
	var got []string
	for _, it := range plan.Items {
		got = append(got, it.RelPath)
	}
	if want := []string{"CLANNAD/cover.jpg", "CLANNAD/CLANNAD Movie/cover.png", "CLANNAD/CLANNAD Movie/01.mkv"}; !slices.Equal(got, want) {
		t.Errorf("sends %q", got)
	}
}
