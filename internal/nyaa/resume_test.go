package nyaa_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

const testPieceLen = 16 * 1024

// piecesOf returns n whole pieces of b: files that end on a piece boundary
// share no piece with their neighbours.
func piecesOf(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n*testPieceLen) }

func placeAndFinish(t *testing.T, dest string, prep *nyaa.PreparedTorrentPlan) {
	t.Helper()
	if err := nyaa.PlaceDownloadedFiles(dest, prep, false, nil); err != nil {
		t.Fatalf("PlaceDownloadedFiles: %v", err)
	}
	if err := prep.FinishAndCleanup(context.Background(), nil); err != nil {
		t.Fatalf("FinishAndCleanup: %v", err)
	}
}

// filesUnder maps the base name of every regular file below root to its data.
func filesUnder(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[d.Name()] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Two names that differ only after SafeName's 150-character cut used to make
// anacrolix refuse the whole torrent ("path ... conflicts with file 0"), and
// placement would have put both episodes at one path.
func TestLongNamesThatCollideStayApart(t *testing.T) {
	stem := strings.Repeat("Sousou no Frieren Long Subtitle ", 5) // 160 characters
	nameA := stem + "- 01 [Multi-Subs].mkv"
	nameB := stem + "- 02 [Multi-Subs].mkv"
	if paths.SafeName(nameA) != paths.SafeName(nameB) {
		t.Fatal("test names must collide after SafeName")
	}
	files := map[string][]byte{nameA: piecesOf('A', 3), nameB: piecesOf('B', 3)}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("download", func(t *testing.T) {
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		dest := t.TempDir()
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}},
			filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
		if err != nil {
			t.Fatalf("PrepareDownload: %v", err)
		}
		placeAndFinish(t, dest, prep)
		got := filesUnder(t, dest)
		if len(got) != 2 {
			t.Fatalf("placed %d files, want 2: %v", len(got), keys(got))
		}
		plain := paths.SafeName(nameA)
		if !bytes.Equal(got[plain], files[nameA]) {
			t.Fatalf("the first file should keep its plain safe name %q with its own data; placed %v", plain, keys(got))
		}
		for name, data := range got {
			if name == plain {
				continue
			}
			if !strings.Contains(name, " ~") || !strings.HasSuffix(name, ".mkv") || len([]rune(name)) > 150 {
				t.Fatalf("renamed file = %q, want a hash tag before .mkv within 150 characters", name)
			}
			if !bytes.Equal(data, files[nameB]) {
				t.Fatalf("renamed file %q holds the wrong data", name)
			}
		}
	})

	t.Run("stream", func(t *testing.T) {
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		prep, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}},
			nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
		if err != nil {
			t.Fatalf("PrepareStream: %v", err)
		}
		defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
		if len(prep.Plan.Items) != 2 || strings.EqualFold(prep.Plan.Items[0].RelPath, prep.Plan.Items[1].RelPath) {
			t.Fatalf("tar entries must differ: %+v", prep.Plan.Items)
		}
		for _, it := range prep.Plan.Items {
			data := readItem(t, ctx, it)
			want := files[nameA]
			if strings.Contains(it.RelPath, " ~") {
				want = files[nameB]
			}
			if !bytes.Equal(data, want) {
				t.Fatalf("tar entry %q holds the wrong data", it.RelPath)
			}
		}
	})
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func readItem(t *testing.T, ctx context.Context, it paths.PlannedItem) []byte {
	t.Helper()
	rc, err := it.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream(%s): %v", it.RelPath, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, it.Size))
	if err != nil {
		t.Fatalf("read %s: %v", it.RelPath, err)
	}
	return data
}

// writeStagePart leaves data in the stage as an interrupted run would: the
// file's .part copy under <base>/<infohash>/<release>/.
func writeStagePart(t *testing.T, base string, sw loopbackSwarm, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(base, sw.mi.HashInfoBytes().HexString(), loopbackRelName, name+".part")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A download that stopped early leaves its data in <dest>/.anicli-torrents;
// the next download of that torrent checks it and fetches only the rest.
func TestDownloadResumesFromEarlierRun(t *testing.T) {
	ep1, ep2 := piecesOf('1', 3), piecesOf('2', 3)
	files := map[string][]byte{"ep01.mkv": ep1, "ep02.mkv": ep2}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("complete file needs no peers", func(t *testing.T) {
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		dest := t.TempDir()
		base := filepath.Join(dest, ".anicli-torrents")
		writeStagePart(t, base, sw, "ep01.mkv", ep1)
		tracker := transfer.NewTracker("dl", nil)
		// No peers: only the stage can supply ep01.
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile, SelectPaths: []string{"ep01.mkv"}}},
			base, nyaa.BuildOptions{DisableNet: true, Tracker: tracker})
		if err != nil {
			t.Fatalf("PrepareDownload from the stage alone: %v", err)
		}
		if snap := tracker.Snapshot(); snap.TotalBytes != 0 || snap.DoneBytes != 0 {
			t.Fatalf("resumed bytes counted as downloaded: total %d, done %d", snap.TotalBytes, snap.DoneBytes)
		}
		placeAndFinish(t, dest, prep)
		if got := filesUnder(t, dest)["ep01.mkv"]; !bytes.Equal(got, ep1) {
			t.Fatal("resumed ep01.mkv has the wrong data")
		}
		if _, err := os.Stat(base); !os.IsNotExist(err) {
			t.Fatalf("a finished download should remove its stage, stat: %v", err)
		}
	})

	t.Run("cancelled run keeps its data", func(t *testing.T) {
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		dest := t.TempDir()
		base := filepath.Join(dest, ".anicli-torrents")
		part := writeStagePart(t, base, sw, "ep02.mkv", ep2[:2*testPieceLen])

		cctx, ccancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := nyaa.PrepareDownload(cctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, base, nyaa.BuildOptions{DisableNet: true})
		ccancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("PrepareDownload without peers = %v, want the deadline", err)
		}
		if st, err := os.Stat(part); err != nil || st.Size() == 0 {
			t.Fatalf("the cancelled run should keep the stage data: %v", err)
		}

		tracker := transfer.NewTracker("dl", nil)
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, base,
			nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker})
		if err != nil {
			t.Fatalf("resumed PrepareDownload: %v", err)
		}
		if want := int64(len(ep1) + testPieceLen); tracker.Snapshot().TotalBytes != want {
			t.Fatalf("bytes to fetch = %d, want %d (ep01 and the last piece of ep02)", tracker.Snapshot().TotalBytes, want)
		}
		placeAndFinish(t, dest, prep)
		got := filesUnder(t, dest)
		if !bytes.Equal(got["ep01.mkv"], ep1) || !bytes.Equal(got["ep02.mkv"], ep2) {
			t.Fatal("resumed download placed the wrong data")
		}
	})
}

// Files already at their destination are neither downloaded nor placed.
func TestFilesAtDestinationAreSkipped(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dest := t.TempDir()
	tracker := transfer.NewTracker("dl", nil)
	prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{
		ExtraPeers: sw.peers,
		DisableNet: true,
		Tracker:    tracker,
		SkipFile:   func(it paths.PlannedItem) bool { return strings.HasSuffix(it.RelPath, "/ep01.mkv") },
	})
	if err != nil {
		t.Fatalf("PrepareDownload: %v", err)
	}
	if len(prep.Skipped) != 1 || !strings.HasSuffix(prep.Skipped[0].RelPath, "/ep01.mkv") {
		t.Fatalf("Skipped = %+v, want ep01.mkv", prep.Skipped)
	}
	if len(prep.Plan.Items) != 1 || !strings.HasSuffix(prep.Plan.Items[0].RelPath, "/ep02.mkv") {
		t.Fatalf("plan = %+v, want only ep02.mkv", prep.Plan.Items)
	}
	snap := tracker.Snapshot()
	if snap.TotalBytes != int64(len(twoEpisodes()["ep02.mkv"])) {
		t.Fatalf("bytes to fetch = %d, want only ep02's", snap.TotalBytes)
	}
	skippedShown := false
	for _, f := range snap.Files {
		if strings.HasSuffix(f.Name, "/ep01.mkv") && f.Status == "skipped" {
			skippedShown = true
		}
	}
	if !skippedShown {
		t.Fatalf("progress should list ep01.mkv as skipped: %+v", snap.Files)
	}
	placeAndFinish(t, dest, prep)
	if got := filesUnder(t, dest); len(got) != 1 || got["ep02.mkv"] == nil {
		t.Fatalf("placed %v, want only ep02.mkv", keys(got))
	}
}

// DownloadMixed skips torrent files already in the destination (it used to
// download and overwrite them), and --force downloads them again.
func TestDownloadMixedSkipsExistingTorrentFiles(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	_ = config.Save(config.DefaultSettings())
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Learn where the files go, without downloading anything.
	var rels []paths.PlannedItem
	probe, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(t.TempDir(), "stage"), nyaa.BuildOptions{
		DisableNet: true,
		SkipFile:   func(it paths.PlannedItem) bool { rels = append(rels, it); return true },
	})
	if err != nil {
		t.Fatalf("probe PrepareDownload: %v", err)
	}
	_ = probe.FinishAndCleanup(ctx, nil)

	dest := t.TempDir()
	for _, it := range rels {
		p := paths.LocalPath(dest, it.RelPath)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte("k"), int(it.Size)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tracker := transfer.NewTracker("dl", nil)
	// DownloadMixed can't reach the loopback seeder: it only succeeds
	// because there is nothing to download.
	if err := archive.DownloadMixed(ctx, nil, []string{"nyaa:" + sw.torrentFile}, archive.MixedDownloadOptions{DestDir: dest, Tracker: tracker}); err != nil {
		t.Fatalf("DownloadMixed with every file in place: %v", err)
	}
	if snap := tracker.Snapshot(); snap.Stage != transfer.StageDone || !strings.Contains(snap.Message, "Nothing to download") {
		t.Fatalf("stage = %s %q, want done with nothing to download", snap.Stage, snap.Message)
	}
	for _, it := range rels {
		if data, _ := os.ReadFile(paths.LocalPath(dest, it.RelPath)); !bytes.Equal(data, bytes.Repeat([]byte("k"), int(it.Size))) {
			t.Fatalf("%s was overwritten", it.RelPath)
		}
	}

	fctx, fcancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer fcancel()
	err = archive.DownloadMixed(fctx, nil, []string{"nyaa:" + sw.torrentFile}, archive.MixedDownloadOptions{DestDir: dest, Force: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("DownloadMixed --force = %v, want it to try the swarm until the deadline", err)
	}
}

// A direct stream frees what each file takes of the disk once it is sent, so
// the stage holds about two files instead of the whole selection. anacrolix is
// told the data is gone, so a file read again is fetched again.
func TestDirectStreamDropsSentFiles(t *testing.T) {
	files := map[string][]byte{"ep01.mkv": piecesOf('1', 3), "ep02.mkv": piecesOf('2', 3), "ep03.mkv": piecesOf('3', 3)}
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prep, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
	if err != nil {
		t.Fatalf("PrepareStream: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()

	tor := prep.Torrents[0]
	fileNamed := func(name string) *torrent.File {
		for _, f := range tor.Files() {
			if strings.HasSuffix(f.Path(), "/"+name) {
				return f
			}
		}
		t.Fatalf("no torrent file %s", name)
		return nil
	}
	for _, it := range prep.Plan.Items {
		name := filepath.Base(it.RelPath)
		if !it.Once {
			t.Errorf("%s: nobody is told that it can't be counted on again", name)
		}
		if got := readItem(t, ctx, it); !bytes.Equal(got, files[name]) {
			t.Fatalf("%s: wrong data", name)
		}
		f := fileNamed(name)
		stage := prep.Session.LocalDiskPath(tor, f)
		for _, p := range []string{stage, stage + ".part"} {
			if n := transfer.OnDisk(p); n != 0 {
				t.Fatalf("%s still takes %d bytes once sent: %s", name, n, p)
			}
		}
		if n := f.BytesCompleted(); n != 0 {
			t.Fatalf("%s: anacrolix still counts %d bytes of the deleted file as downloaded", name, n)
		}
	}
}

// The tar sends episodes before Extras/, while the torrent lists Extras/
// first: the stream must warm the files it sends first.
func TestDirectStreamWarmsFilesInTarOrder(t *testing.T) {
	files := map[string][]byte{"Extras/NCOP.mkv": piecesOf('o', 2), "ep01.mkv": piecesOf('1', 2), "ep02.mkv": piecesOf('2', 2)}
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// No peers: only the priorities matter here.
	prep, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, nyaa.BuildOptions{DisableNet: true})
	if err != nil {
		t.Fatalf("PrepareStream: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	if first := prep.Plan.Items[0].RelPath; !strings.HasSuffix(first, "/ep01.mkv") {
		t.Fatalf("first tar entry = %s, want ep01.mkv", first)
	}
	want := map[string]torrent.PiecePriority{
		"ep01.mkv": torrent.PiecePriorityHigh,
		"ep02.mkv": torrent.PiecePriorityNormal,
		"NCOP.mkv": torrent.PiecePriorityNone,
	}
	tor := prep.Torrents[0]
	if tor.Files()[0].Path() != loopbackRelName+"/Extras/NCOP.mkv" {
		t.Fatalf("the torrent should list Extras first, got %s", tor.Files()[0].Path())
	}
	for _, f := range tor.Files() {
		name := filepath.Base(f.Path())
		if got := f.Priority(); got != want[name] {
			t.Errorf("%s priority = %v, want %v", name, got, want[name])
		}
	}
}

// Metadata fetched from peers for a magnet is kept, so the next session
// adds the torrent at once instead of waiting on the swarm again.
func TestMagnetMetadataIsReused(t *testing.T) {
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.magnet}}, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
	if err != nil {
		t.Fatalf("PrepareStream from the swarm: %v", err)
	}
	_ = first.FinishAndCleanup(ctx, nil)

	cached := filepath.Join(config.CacheDir(), "torrents", sw.mi.HashInfoBytes().HexString()+".torrent")
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("metadata should be saved in the cache: %v", err)
	}
	// No peers at all now: without the kept metadata this waits 45 s.
	qctx, qcancel := context.WithTimeout(ctx, 5*time.Second)
	defer qcancel()
	start := time.Now()
	second, err := nyaa.PrepareStream(qctx, []nyaa.GroupedTarget{{Source: sw.magnet}}, nyaa.BuildOptions{DisableNet: true})
	if err != nil {
		t.Fatalf("PrepareStream with kept metadata: %v", err)
	}
	defer func() { _ = second.FinishAndCleanup(context.Background(), nil) }()
	if len(second.Plan.Items) != 2 || time.Since(start) > 3*time.Second {
		t.Fatalf("got %d items after %s", len(second.Plan.Items), time.Since(start))
	}
}
