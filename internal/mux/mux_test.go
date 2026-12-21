package mux

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// TestMain keeps the torrent metadata cache out of the user's cache folder.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err == nil {
		_ = os.Setenv("ANICLI_CACHE_DIR", dir)
	}
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skip(name + " indisponível")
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// seedTorrent seeds the folder dir on loopback and returns its .torrent.
func seedTorrent(t *testing.T, dir string) (torrentFile string, seeder *nyaa.Session) {
	t.Helper()
	info := metainfo.Info{PieceLength: 16 * 1024}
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
	st, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	return torrentFile, seeder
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
		// "ação" in Windows-1252, as old subtitle files come.
		write(t, filepath.Join(src, "subs", "Show - 0"+n+".pt-BR.srt"), strings.ReplaceAll(srt, "%", "a\xe7\xe3o "+n))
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
		if got := ffmpeg(t, "-i", out, "-map", "0:s:0", "-f", "srt", "-"); !strings.Contains(got, "ação "+n) {
			t.Errorf("ep%s subtitle text = %q", n, got)
		}
	}

	p := prepared(t, ctx, opts)
	if len(p.Jobs) != 2 || len(p.Unpaired) != 0 || p.Jobs[0].Err != nil || len(p.Jobs[0].Notes()) != 0 {
		t.Fatalf("plan = %+v, unpaired %v", p.Pairs(), p.Unpaired)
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
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "[Dub]") {
			t.Errorf("torrent data left after its merge: %s", f)
		}
		return nil
	})
	p.Close()
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	// The same from the local dub (a seeder serves one session only),
	// uploaded through a temporary remote.
	opts.Audio.Targets = []string{filepath.Join(src, "[Dub] Show (1080p)")}
	remote, scratch := t.TempDir(), t.TempDir()
	so := transfer.StreamOptions{RemoteDir: remote, Password: "pw", DriveChunkSize: "8M"}
	p = prepared(t, ctx, opts)
	if _, ok := p.FindUploaded(ctx, so); ok {
		t.Fatal("found a container before the upload")
	}
	sres, err := p.Stream(ctx, so, scratch)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(remote, "Letra S", "Show.tar.enc")
	if sres.RemoteTarget != want || sres.FilesCount != 2 {
		t.Fatalf("Stream = %+v, want %s", sres, want)
	}
	if target, ok := p.FindUploaded(ctx, so); !ok || target != want {
		t.Errorf("FindUploaded = %q, %v", target, ok)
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
			t.Skip("rclone indisponível")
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
	subs := write(t, filepath.Join(dir, "legenda.srt"), strings.ReplaceAll(srt, "%", "oi"))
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
	if n := p.Jobs[0].Notes(); p.Jobs[0].Err != nil || len(n) != 1 || !strings.Contains(n[0], "dura 00:09 e o vídeo 00:04") {
		t.Errorf("job 1: %v, notes %q", p.Jobs[0].Err, n)
	}
	// 02: tagged Japanese, so it is not what was asked for.
	if err := p.Jobs[1].Err; err == nil || !strings.Contains(err.Error(), "não tem áudio em por (tem: jpn)") {
		t.Errorf("job 2: %v", err)
	}

	// An upload with an episode missing would pass for complete.
	remote := t.TempDir()
	if _, err := exec.LookPath("rclone"); err == nil {
		if _, err := p.Stream(ctx, transfer.StreamOptions{RemoteDir: remote, Password: "pw"}, ""); err == nil {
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
		jobs = append(jobs, &Job{pair: pair{video: &file{item: player.Item{Size: gb}}, audio: dub, subs: []*file{dub}}})
	}
	for _, tc := range []struct {
		avail      int64
		remote     bool
		warn, fail bool
	}{
		{20 * gb, false, false, false},
		{11 * gb, false, true, false}, // ten episodes and one staged dub
		{5 * gb, false, false, true},
		{5 * gb, true, false, false}, // finished ones wait on the remote
	} {
		warn, err := checkSpace(jobs, tc.avail, "/tmp", tc.remote)
		if (warn != "") != tc.warn || (err != nil) != tc.fail {
			t.Errorf("%d GiB, remote %v: %q, %v", tc.avail/gb, tc.remote, warn, err)
		}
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
	subs := t.TempDir()
	base := Options{Video: []string{"Animes/Letra S/Show"}, Threads: 6, ChunkSizeMB: 8, RAMBufferMB: 64}
	for name, tc := range map[string]struct {
		audio, subs string
		chunk, ram  int64
	}{
		"local subtitles take nothing": {"", subs, 8 << 20, 64 << 20},
		"two cloud sources":            {"Animes/Letra S/Dub", subs, 32 << 20 / 6, 32 << 20},
		"one source for both":          {"Animes/Letra S/Dub", "Animes/Letra S/Dub", 32 << 20 / 6, 32 << 20},
	} {
		o := base
		if tc.audio != "" {
			o.Audio.Targets = []string{tc.audio}
		}
		o.Subs.Targets = []string{tc.subs}
		if threads, chunk, ram := o.cloudBudget(); threads != 6 || chunk != tc.chunk || ram != tc.ram {
			t.Errorf("%s: %d connections of %d in %d bytes", name, threads, chunk, ram)
		}
	}
}
