package nyaa_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// loopbackSwarm is a multi-file torrent seeded from a loopback session, with
// its .torrent saved to disk and served over HTTP.
type loopbackSwarm struct {
	mi          metainfo.MetaInfo
	magnet      string
	torrentFile string
	torrentURL  string
	peers       []torrent.PeerInfo
}

// newLoopbackSwarm starts a fresh seeder: anacrolix refuses a whole IP block
// for 15 minutes after one failed handshake, so a seeder must not be shared by
// two leecher sessions.
func newLoopbackSwarm(t *testing.T, relName string, files map[string][]byte) loopbackSwarm {
	t.Helper()
	seedBase := t.TempDir()
	relRoot := filepath.Join(seedBase, relName)
	for p, data := range files {
		full := filepath.Join(relRoot, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var info metainfo.Info
	info.PieceLength = 16 * 1024
	if err := info.BuildFromFilePath(relRoot); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	mi.SetDefaults()
	var tb bytes.Buffer
	if err := mi.Write(&tb); err != nil {
		t.Fatal(err)
	}
	torrentFile := filepath.Join(t.TempDir(), "release.torrent")
	if err := os.WriteFile(torrentFile, tb.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	hashDir := filepath.Join(seedBase, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(relRoot, filepath.Join(hashDir, relName)); err != nil {
		t.Fatal(err)
	}
	seeder, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	seedT, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	// Files whose names the engine had to make unique live under that name.
	for _, f := range seedT.Files() {
		have := filepath.Join(hashDir, filepath.FromSlash(f.Path()))
		if want := seeder.LocalDiskPath(seedT, f); want != have {
			if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(have, want); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := seedT.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	body := tb.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return loopbackSwarm{
		mi:          mi,
		magnet:      mi.Magnet(nil, &info).String(),
		torrentFile: torrentFile,
		torrentURL:  srv.URL + "/download/1.torrent",
		peers:       seeder.PeerInfo(),
	}
}

const loopbackRelName = "[Grp] Show (1080p)"

func twoEpisodes() map[string][]byte {
	return map[string][]byte{
		"ep01.mkv": bytes.Repeat([]byte("EP01-"), 9000),
		"ep02.mkv": bytes.Repeat([]byte("EP02-"), 9000),
	}
}

// anacrolix makes a file read-only when it renames it from its .part file;
// the files a download places must stay writable (tag editors, mkvpropedit).
func TestPlacedTorrentFilesStayWritable(t *testing.T) {
	for _, keepForSeed := range []bool{false, true} {
		sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
		dest := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile, SelectPaths: []string{"ep01.mkv"}}},
			filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
		cancel()
		if err != nil {
			t.Fatalf("PrepareDownload: %v", err)
		}
		if err := nyaa.PlaceDownloadedFiles(dest, prep, keepForSeed, nil); err != nil {
			t.Fatal(err)
		}
		placed := filepath.Join(dest, "Show", loopbackRelName, "ep01.mkv")
		fi, err := os.Stat(placed)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o200 == 0 {
			t.Errorf("keepForSeed=%v: placed file mode %v, want owner-writable", keepForSeed, fi.Mode().Perm())
		}
		_ = prep.FinishAndCleanup(context.Background(), nil)
	}
}

// A file the stage cannot store (here: no permission; a full disk takes the
// same path) must fail the download, not leave it waiting forever.
func TestTorrentWriteErrorFailsDownload(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	stage := filepath.Join(t.TempDir(), "stage")
	hashDir := filepath.Join(stage, sw.mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hashDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hashDir, 0o755) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	_, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, "", nyaa.BuildOptions{
		TempDir: stage, ExtraPeers: sw.peers, DisableNet: true,
	})
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "falha ao gravar dados do torrent") {
		t.Fatalf("PrepareDownload error = %v, want the storage write error", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("storage error took %v to surface", took)
	}
	if _, serr := os.Stat(stage); !os.IsNotExist(serr) {
		t.Fatalf("failed download left its stage dir behind (stat err %v)", serr)
	}
}

// The same torrent named through several sources (its .torrent URL, a saved
// copy, its magnet) is selected once: each file is downloaded, counted and
// placed a single time.
func TestSameTorrentFromSeveralSourcesIsSelectedOnce(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	groups := nyaa.GroupTargets([]paths.ParsedTarget{
		paths.ParseTarget(paths.FormatNyaaTarget(sw.torrentURL, "ep01.mkv")),
		paths.ParseTarget(paths.FormatNyaaTarget(sw.torrentFile, "ep01.mkv")),
		paths.ParseTarget(paths.FormatNyaaTarget(sw.magnet, "ep01.mkv")),
	})
	if len(groups) != 3 {
		t.Fatalf("GroupTargets = %d groups, want 3 (one per source)", len(groups))
	}
	tracker := transfer.NewTracker("dl", nil)
	dest := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prep, err := nyaa.PrepareDownload(ctx, groups, filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{
		ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker,
	})
	if err != nil {
		t.Fatalf("PrepareDownload: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	if len(prep.Plan.Items) != 1 || len(prep.Torrents) != 1 {
		t.Fatalf("plan has %d items over %d torrents, want 1 and 1: %+v", len(prep.Plan.Items), len(prep.Torrents), prep.Plan.Items)
	}
	if got, want := tracker.Snapshot().TotalBytes, int64(len(twoEpisodes()["ep01.mkv"])); got != want {
		t.Errorf("progress total = %d bytes, want %d", got, want)
	}
	if err := nyaa.PlaceDownloadedFiles(dest, prep, false, nil); err != nil {
		t.Fatalf("PlaceDownloadedFiles: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "Show", loopbackRelName, "ep01.mkv"))
	if err != nil || !bytes.Equal(got, twoEpisodes()["ep01.mkv"]) {
		t.Fatalf("placed ep01 mismatch: %v (len %d)", err, len(got))
	}
}

// A whole-torrent selection and a partial one of the same torrent merge into
// the whole torrent.
func TestSameTorrentWholeAndPartialMerge(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	groups := []nyaa.GroupedTarget{
		{Source: sw.torrentURL},
		{Source: sw.torrentFile, SelectPaths: []string{"ep01.mkv"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prep, err := nyaa.PrepareDownload(ctx, groups, "", nyaa.BuildOptions{
		TempDir: filepath.Join(t.TempDir(), "stage"), ExtraPeers: sw.peers, DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareDownload: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	var rels []string
	for _, it := range prep.Plan.Items {
		rels = append(rels, it.RelPath)
	}
	want := []string{"Show/" + loopbackRelName + "/ep01.mkv", "Show/" + loopbackRelName + "/ep02.mkv"}
	if strings.Join(rels, "\n") != strings.Join(want, "\n") {
		t.Fatalf("plan items = %q, want %q", rels, want)
	}
}

// Seeding is a download job's last phase: when it ends, by reaching the ratio
// or by being cancelled, the job is done and its clock stops.
func TestSeedingEndsWithJobDone(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	tracker := transfer.NewTracker("dl", nil)
	dest := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(dest, ".anicli-torrents"),
		nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true, SeedRatio: 1, Tracker: tracker})
	cancel()
	if err != nil {
		t.Fatalf("PrepareDownload: %v", err)
	}
	if err := nyaa.PlaceDownloadedFiles(dest, prep, true, tracker); err != nil {
		t.Fatal(err)
	}
	// Nobody downloads from us, so the ratio is never reached: seeding ends
	// when the job is cancelled.
	seedCtx, seedCancel := context.WithTimeout(context.Background(), time.Second)
	defer seedCancel()
	if err := prep.FinishAndCleanup(seedCtx, tracker); err != nil {
		t.Fatalf("FinishAndCleanup: %v", err)
	}
	snap := tracker.Snapshot()
	if snap.Stage != transfer.StageDone {
		t.Fatalf("stage after seeding = %s (%q), want %s", snap.Stage, snap.Message, transfer.StageDone)
	}
	if !strings.HasPrefix(snap.Message, "Arquivos torrent salvos em") || !strings.Contains(snap.Message, "semeadura encerrada") {
		t.Errorf("message after seeding = %q, want the save location and the seeding summary", snap.Message)
	}
	time.Sleep(300 * time.Millisecond)
	if later := tracker.Snapshot().Elapsed; later != snap.Elapsed {
		t.Errorf("elapsed still running after seeding: %v -> %v", snap.Elapsed, later)
	}
}

// Playing a file fetches the rest of it in the background. Looking at its
// header must not: on a phone that would be paid data.
func TestPlaybackHeadersOnlyFetchesWhatIsRead(t *testing.T) {
	data := make([]byte, 24<<20)
	rand.New(rand.NewSource(1)).Read(data)
	for _, headers := range []bool{false, true} {
		sw := newLoopbackSwarm(t, loopbackRelName, map[string][]byte{"ep01.mkv": data})
		pb, err := nyaa.OpenPlayback(t.Context(), []nyaa.GroupedTarget{{Source: sw.torrentFile}},
			nyaa.PlaybackOptions{ExtraPeers: sw.peers, DisableNet: true, TempDir: t.TempDir(), HeadersOnly: headers})
		if err != nil {
			t.Fatal(err)
		}
		pf := pb.Files[0]
		r, err := pf.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 100)
		if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, data[:100]) {
			t.Fatalf("headers %v: %v", headers, err)
		}
		if headers {
			time.Sleep(1500 * time.Millisecond) // several times what the whole file takes
			if n := pf.BytesCompleted(); n > 4<<20 {
				t.Errorf("%d MiB of 24 fetched for a header", n>>20)
			}
			if _, err := r.Seek(-100, io.SeekEnd); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, data[len(data)-100:]) {
				t.Fatalf("the end can't be read: %v", err)
			}
		} else {
			start := time.Now()
			for pf.BytesCompleted() < pf.Size && time.Since(start) < 20*time.Second {
				time.Sleep(20 * time.Millisecond)
			}
			if pf.BytesCompleted() < pf.Size {
				t.Errorf("only %d of %d bytes fetched for playback", pf.BytesCompleted(), pf.Size)
			}
			t.Logf("the whole file took %v", time.Since(start))
		}
		_ = r.Close()
		pb.Close()
	}
}

// A merge looks at the start of every episode, then reads them one after the
// other. Each one's data goes as soon as it was read, and the next ones,
// which share a piece with it, stay readable.
func TestPlaybackDiscardFreesTheEpisode(t *testing.T) {
	files := twoEpisodes()
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	tmp := t.TempDir()
	pb, err := nyaa.OpenPlayback(context.Background(), []nyaa.GroupedTarget{{Source: sw.torrentFile}},
		nyaa.PlaybackOptions{ExtraPeers: sw.peers, DisableNet: true, TempDir: tmp})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	if len(pb.Files) != len(files) {
		t.Fatalf("%d files, want %d", len(pb.Files), len(files))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	staged := func(name string) (n int) {
		_ = filepath.WalkDir(tmp, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), name) {
				n++
			}
			return nil
		})
		return n
	}
	for _, pf := range pb.Files {
		r, err := pf.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
	for _, pf := range pb.Files {
		name := filepath.Base(pf.Path)
		r, err := pf.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, files[pf.DisplayPath]) {
			t.Fatalf("%s: read %d of %d bytes, %v", name, len(got), pf.Size, err)
		}
		pf.Discard() // waits for the reader
		if staged(name) == 0 {
			t.Fatalf("%s was deleted with a reader open", name)
		}
		_ = r.Close()
		if n := staged(name); n != 0 {
			t.Fatalf("%s still has %d staged file(s) after Discard", name, n)
		}
	}
}
