package benchmarks

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Benchmarks for the remote browser's slow paths: inspecting an episode
// (ffprobe through a Range proxy, or inside a .tar.enc container through
// `rclone serve`), peeking a container's index and listing a folder. They
// run over a simulated WAN link: 150 ms to the first byte of every request,
// 20 MB/s per connection and, for the rclone ones, 40 MB/s for the whole
// link. rclone reaches the files through its http backend (wanDirServer),
// so its own requests (listings, the reads its VFS makes) count too. They
// need rclone, and the inspect ones ffmpeg and ffprobe; they skip without.
//
//	go test -run '^$' -bench 'WAN' -benchtime 5x ./benchmarks/

const (
	wanTTFB    = 150 * time.Millisecond
	wanPerConn = 20e6
	wanLink    = 40e6
)

// benchMKV generates a 20 s 720p H.264 episode with FLAC audio, an ASS
// subtitle, two chapters and three font attachments (9 MiB of them, as
// anime releases carry), muxed by ffmpeg: fonts at the head, Cues at the
// tail, the two places ffprobe reads.
func benchMKV(b *testing.B) []byte {
	b.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg isn't installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		b.Skip("ffprobe isn't installed")
	}
	dir := b.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			b.Fatal(err)
		}
		return p
	}
	font := func(n int) []byte {
		data := make([]byte, n)
		_, _ = rand.Read(data)
		return data
	}
	subs := write("subs.ass", []byte("[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\n"+
		"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n"+
		"Style: Default,Arial,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,2,2,10,10,10,1\n\n[Events]\n"+
		"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n"+
		"Dialogue: 0,0:00:01.00,0:00:04.00,Default,,0,0,0,,Hello\n"))
	meta := write("meta.txt", []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=10000\ntitle=Abertura\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=10000\nEND=20000\ntitle=Part A\n"))
	out := filepath.Join(dir, "ep01.mkv")
	cmd := exec.Command(ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24:d=20",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=20",
		"-i", subs, "-i", meta,
		"-map", "0:v", "-map", "1:a", "-map", "2:s", "-map_metadata", "3", "-map_chapters", "3",
		"-attach", write("Main.ttf", font(6<<20)), "-metadata:s:t:0", "mimetype=font/ttf",
		"-attach", write("Sign.ttf", font(3<<20)), "-metadata:s:t:1", "mimetype=font/ttf",
		"-attach", write("Note.otf", font(300<<10)), "-metadata:s:t:2", "mimetype=font/otf",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "23", "-c:a", "flac", "-c:s", "copy",
		"-metadata:s:s:0", "language=por", out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		b.Fatalf("ffmpeg: %v\n%s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		b.Fatal(err)
	}
	return data
}

func checkBenchInfo(b *testing.B, info inspect.VideoInfo, err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
	if info.Engine != "ffprobe" || len(info.Video) != 1 || len(info.Audio) != 1 || len(info.Subtitles) != 1 || info.FontCount != 3 || info.ChapterCount != 2 {
		b.Fatalf("unexpected inspect result: engine=%s video=%d audio=%d subs=%d fonts=%d chapters=%d",
			info.Engine, len(info.Video), len(info.Audio), len(info.Subtitles), info.FontCount, info.ChapterCount)
	}
}

// benchContainer packs the episode into a .tar.enc the way uploads do
// (with the embedded index) and serves it as wan:Backups/Letra A/Anime.tar.enc.
func benchContainer(b *testing.B, episode []byte) (*wanDirServer, string, []byte) {
	b.Helper()
	ep := filepath.Join(b.TempDir(), "ep01.mkv")
	if err := os.WriteFile(ep, episode, 0o600); err != nil {
		b.Fatal(err)
	}
	items := []paths.PlannedItem{{RelPath: "Anime/ep01.mkv", LocalPath: ep, Size: int64(len(episode)), PreserveRelPath: true}}
	var buf bytes.Buffer
	if err := transfer.StreamPlanToWriter(context.Background(), nil, paths.Plan{Items: items}, &buf,
		time.Unix(1700000000, 0), transfer.StreamOptions{Password: "password"}, nil); err != nil {
		b.Fatal(err)
	}
	s := &wanDirServer{
		files:       map[string][]byte{"Backups/Letra A/Anime.tar.enc": buf.Bytes()},
		ttfb:        wanTTFB,
		bytesPerSec: wanPerConn,
		linkPerSec:  wanLink,
	}
	startWANRemote(b, s)
	return s, "wan:Backups/Letra A/Anime.tar.enc", buf.Bytes()
}

func reportTraffic(b *testing.B, s *wanDirServer) {
	b.ReportMetric(float64(s.reqs.Load())/float64(b.N), "reqs/op")
	b.ReportMetric(float64(s.bodySent.Load())/float64(b.N)/(1<<20), "MiB/op")
}

// resetTraffic zeroes the server's counters, for a timed section.
func resetTraffic(s *wanDirServer) {
	s.reqs.Store(0)
	s.gets.Store(0)
	s.bodySent.Store(0)
}

// BenchmarkInspectWAN inspects an episode on Anitsu: ffprobe reads it
// through a local Range proxy backed by 1 MiB blocks fetched over the link.
func BenchmarkInspectWAN(b *testing.B) {
	data := benchMKV(b)
	const p = "Animes/Letra A/Anime/ep01.mkv"
	sim := &netSim{files: map[string][]byte{p: data}, ttfb: wanTTFB, bytesPerSec: wanPerConn}
	client := newNetSim(b, sim)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		info, err := inspect.InspectRemoteFile(context.Background(), client, p, int64(len(data)))
		checkBenchInfo(b, info, err)
	}
	b.ReportMetric(float64(sim.reqs.Load())/float64(b.N), "reqs/op")
}

// BenchmarkArchiveInspectWAN inspects the episode inside a container.
// "browser" is the TUI after a peek: index known, daemons running. "cli" is
// `anicli inspect` on a cold start: nothing running, size and index unknown.
func BenchmarkArchiveInspectWAN(b *testing.B) {
	b.Setenv("ANICLI_CACHE_DIR", b.TempDir())
	s, target, cipher := benchContainer(b, benchMKV(b))
	ctx := context.Background()
	opts := archive.RemoteInspectOptions{Password: "password"}

	b.Run("browser", func(b *testing.B) {
		archive.EnableWarmServePool(true)
		defer archive.EnableWarmServePool(false)
		idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: "password", KnownSize: int64(len(cipher))})
		if err != nil {
			b.Fatal(err)
		}
		archive.PrewarmInspectServeDir(ctx, "wan:Backups/Letra A", "", nil)
		time.Sleep(time.Second)
		o := opts
		o.Index, o.KnownSize = idx, idx.CipherSize
		resetTraffic(s)
		b.ResetTimer()
		for b.Loop() {
			info, _, err := archive.InspectRemoteEntry(ctx, target, "Anime/ep01.mkv", o)
			checkBenchInfo(b, info, err)
		}
		reportTraffic(b, s)
	})
	b.Run("cli", func(b *testing.B) {
		archive.EnableWarmServePool(true)
		defer archive.EnableWarmServePool(false)
		resetTraffic(s)
		b.ResetTimer()
		for b.Loop() {
			info, _, err := archive.InspectRemoteEntry(ctx, target, "Anime/ep01.mkv", opts)
			checkBenchInfo(b, info, err)
			b.StopTimer()
			archive.CloseWarmServes()
			b.StartTimer()
		}
		reportTraffic(b, s)
	})
}

// BenchmarkPeekWAN lists a container's entries from its embedded index.
// "browser": the folder's daemon was started when the folder was listed.
// "cli": `anicli remote peek` on a cold start, the size unknown.
func BenchmarkPeekWAN(b *testing.B) {
	b.Setenv("ANICLI_CACHE_DIR", b.TempDir())
	data := make([]byte, 8<<20)
	_, _ = rand.Read(data)
	s, target, cipher := benchContainer(b, data)
	ctx := context.Background()
	check := func(b *testing.B, idx *archive.ArchiveIndex, err error) {
		if err != nil {
			b.Fatal(err)
		}
		if len(idx.Entries) == 0 || idx.Entries[len(idx.Entries)-1].Path != "Anime/ep01.mkv" {
			b.Fatalf("unexpected entries %+v", idx.Entries)
		}
	}

	b.Run("browser", func(b *testing.B) {
		archive.EnableWarmServePool(true)
		defer archive.EnableWarmServePool(false)
		archive.PrewarmServeDir(ctx, "wan:Backups/Letra A", "", nil)
		time.Sleep(time.Second)
		resetTraffic(s)
		b.ResetTimer()
		for b.Loop() {
			idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: "password", KnownSize: int64(len(cipher))})
			check(b, idx, err)
		}
		reportTraffic(b, s)
	})
	b.Run("cli", func(b *testing.B) {
		archive.EnableWarmServePool(true)
		defer archive.EnableWarmServePool(false)
		resetTraffic(s)
		b.ResetTimer()
		for b.Loop() {
			idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: "password"})
			check(b, idx, err)
			b.StopTimer()
			archive.CloseWarmServes()
			b.StartTimer()
		}
		reportTraffic(b, s)
	})
}

// BenchmarkRemoteListWAN lists the backup folders as the remote browser
// does, with an `rclone lsjson` process per folder or through the listing
// daemon. The http backend runs with no_head (and the folder paths end in
// "/", which no_head needs to tell them from files), so a listing is one
// request, as on Drive. On Drive a fresh lsjson process also resolves the
// folder's path, one API call per component, which the daemon caches, so
// this understates the daemon's lead there.
func BenchmarkRemoteListWAN(b *testing.B) {
	files := map[string][]byte{}
	letters := []string{"0-9", "Letra A", "Letra B", "Letra C"}
	for _, l := range letters {
		for i := range 40 {
			files[fmt.Sprintf("Backups/%s/Anime %02d.tar.enc", l, i)] = []byte{byte(i)}
		}
	}
	s := &wanDirServer{files: files, ttfb: wanTTFB, bytesPerSec: wanPerConn, linkPerSec: wanLink}
	startWANRemote(b, s)
	b.Setenv("RCLONE_CONFIG_WAN_NO_HEAD", "true")
	ctx := context.Background()
	list := func(b *testing.B, i int) {
		entries, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: "wan:Backups/" + letters[i%len(letters)] + "/"})
		if err != nil {
			b.Fatal(err)
		}
		if len(entries) != 40 {
			b.Fatalf("listed %d entries, want 40", len(entries))
		}
	}
	for _, daemon := range []bool{false, true} {
		name := "lsjson"
		if daemon {
			name = "daemon"
		}
		b.Run(name, func(b *testing.B) {
			archive.EnableRemoteListDaemon(daemon)
			defer archive.EnableRemoteListDaemon(false)
			list(b, 0) // starts the daemon
			resetTraffic(s)
			b.ResetTimer()
			i := 0
			for b.Loop() {
				list(b, i)
				i++
			}
			reportTraffic(b, s)
		})
	}
}
