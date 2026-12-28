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
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/traffic"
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
	seed        *torrent.Torrent
}

var swarmPieces int64 = 16 << 10 // how large the pieces of its torrent are

// newLoopbackSwarm starts a fresh seeder: anacrolix refuses a whole IP block
// for 15 minutes after one failed handshake, so a seeder must not be shared by
// two leecher sessions.
func newLoopbackSwarm(t *testing.T, relName string, files map[string][]byte) loopbackSwarm {
	t.Helper()
	return newLoopbackSwarms(t, map[string]map[string][]byte{relName: files})[relName]
}

// newLoopbackSwarms starts one that has a torrent for each of the releases.
func newLoopbackSwarms(t *testing.T, releases map[string]map[string][]byte) map[string]loopbackSwarm {
	t.Helper()
	seedBase := t.TempDir()
	seeder, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	swarms := make(map[string]loopbackSwarm)
	for relName, files := range releases {
		swarms[relName] = seedRelease(t, seeder, seedBase, relName, files)
	}
	return swarms
}

func seedRelease(t *testing.T, seeder *nyaa.Session, seedBase, relName string, files map[string][]byte) loopbackSwarm {
	t.Helper()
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
	info.PieceLength = swarmPieces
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
		seed:        seedT,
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

// The last bytes of a file have come a moment before they are checked, and
// only then it has its name.
func TestDownloadsWaitUntilAllIsChecked(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	defer nyaa.SlowChecks(400 * time.Millisecond)() // the download looks every 250 ms
	dest := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tracker := transfer.NewTracker("", nil)
	prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}},
		filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker})
	if err != nil {
		t.Fatalf("PrepareDownload: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	if n := tracker.Snapshot().DoneFiles; n != 2 {
		t.Errorf("%d files done, want 2", n)
	}
	if err := nyaa.PlaceDownloadedFiles(dest, prep, false, nil); err != nil {
		t.Fatal(err)
	}
	for rel, want := range twoEpisodes() {
		if got, err := os.ReadFile(filepath.Join(dest, "Show", loopbackRelName, rel)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %d bytes of %d, %v", rel, len(got), len(want), err)
		}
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
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "couldn't write the torrent's data") {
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
	} else if w := tracker.Snapshot().Work; w.Received.Bytes != want || w.Sent.Bytes != 0 {
		t.Errorf("counted as %+v, not as %d bytes received", w, want)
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
	if !strings.HasPrefix(snap.Message, "Torrent files saved in") || !strings.Contains(snap.Message, "seeding stopped") {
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
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	files := episodes(2, 32<<10)
	disk := &smallDisk{dir: t.TempDir()}
	p := openPlayback(t, files, disk.dir, nyaa.PlaybackOptions{})
	if len(p.Files) != len(files) {
		t.Fatalf("%d files, want %d", len(p.Files), len(files))
	}
	p.touch(0)
	p.touch(1)
	for i, pf := range p.Files {
		name := filepath.Base(pf.Path)
		r := p.open(i)
		p.rest(r, i, 0)
		pf.Discard() // waits for the reader
		if n := disk.taken(name); n < pf.Size {
			t.Fatalf("%s was deleted with a reader open: %d bytes are left", name, n)
		}
		_ = r.Close()
		p.until(name+" is gone but for what it shares with the other", func() bool { return disk.taken(name) <= 16<<10 })
	}
	p.until("both are gone", func() bool { return disk.taken("") == 0 })
}

// Opening a file again takes back that it can go.
func TestPlaybackKeepsWhatIsOpenedAgain(t *testing.T) {
	disk := &smallDisk{dir: t.TempDir()}
	p := openPlayback(t, episodes(2, 32<<10), disk.dir, nyaa.PlaybackOptions{})
	a := p.open(0)
	p.rest(a, 0, 0)
	p.Files[0].Discard()
	b := p.open(0)
	_ = a.Close()
	_ = b.Close()
	if n := disk.taken("ep01"); n < p.Files[0].Size {
		t.Errorf("it was deleted: %d bytes are left", n)
	}
}

// The torrents of a merge are opened to be looked at. They stand back for
// players only while it runs.
func TestTorrentsStandBackWhileTheyAreMerged(t *testing.T) {
	files := map[string][]byte{"ep01.mkv": episodes(1, 24*mib)["ep01.mkv"]}
	defer traffic.Force(true)()
	for _, runs := range []bool{false, true} {
		var merging atomic.Bool
		merging.Store(runs)
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		ctx := traffic.TransferWhile(t.Context(), merging.Load)
		pb, err := nyaa.OpenPlayback(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, nyaa.PlaybackOptions{TempDir: t.TempDir(), DisableNet: true, ExtraPeers: sw.peers})
		if err != nil {
			t.Fatal(err)
		}
		defer pb.Close()
		r, err := pb.Files[0].Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		ended := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, r)
			ended <- err
		}()
		stands, wait := false, 3*time.Second
		if !runs {
			wait = 15 * time.Second // under the race detector; standing back takes longer still
		}
		select {
		case err = <-ended:
		case <-time.After(wait):
			stands = true
			merging.Store(false)
			select {
			case err = <-ended:
			case <-time.After(15 * time.Second):
				t.Fatal("it still stands back once the merge ended")
			}
		}
		if err != nil || stands != runs {
			t.Errorf("merging: %v, but it stood back: %v (%v)", runs, stands, err)
		}
	}
}

// A torrent that is downloaded stands back for players. Its peers stay, so that
// it goes on at once.
func TestTorrentDownloadsStandBack(t *testing.T) {
	files := map[string][]byte{"ep01.mkv": episodes(1, 24*mib)["ep01.mkv"]}
	for _, isTransfer := range []bool{true, false} {
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		ctx, tracker, dir := t.Context(), transfer.NewTracker("", nil), t.TempDir()
		if isTransfer {
			ctx = traffic.Transfer(ctx)
		}
		goOn := traffic.Force(true)
		ended := make(chan error, 1)
		go func() {
			prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, dir, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker})
			if err == nil {
				_ = prep.FinishAndCleanup(ctx, nil)
			}
			ended <- err
		}()
		stands, err := false, error(nil)
		select {
		case err = <-ended:
		case <-time.After(3 * time.Second):
			stands = true
			if n := tracker.Snapshot().DoneBytes; n > 8*mib {
				t.Errorf("%d bytes came while it stood back", n)
			}
		}
		goOn()
		if start := time.Now(); stands {
			if err = <-ended; time.Since(start) > 5*time.Second {
				t.Errorf("then it took %v", time.Since(start))
			}
		}
		if err != nil || stands != isTransfer {
			t.Errorf("a transfer: %v, but it stood back: %v (%v)", isTransfer, stands, err)
		}
	}
}
