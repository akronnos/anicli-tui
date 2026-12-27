package nyaa

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/filelock"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func layoutInfo(files ...[]string) *metainfo.Info {
	info := &metainfo.Info{Name: "[Grp] Show", PieceLength: 16 * 1024}
	for _, p := range files {
		info.Files = append(info.Files, metainfo.FileInfo{Length: 100, Path: p})
	}
	return info
}

func layoutPaths(info *metainfo.Info) []string {
	l := newTorrentLayout(info)
	var out []string
	for fi := range info.UpvertedFilesIter() {
		out = append(out, strings.Join(l.segments(fi.TorrentOffset, fi.Length, fi.BestPath()), "/"))
	}
	return out
}

// Only files whose safe path collides with an earlier file's are renamed;
// everything else keeps the name it always had.
func TestTorrentLayoutRenamesOnlyCollisions(t *testing.T) {
	long := strings.Repeat("Frieren Beyond Journeys End ", 6) // 168 characters
	info := layoutInfo(
		[]string{long + "01.mkv"},
		[]string{long + "02.mkv"},
		[]string{"EP03.mkv"},
		[]string{"ep03.mkv"},
		[]string{"Extras"},
		[]string{"Extras", "NCOP.mkv"},
		[]string{"a.mkv"},
		[]string{"a.mkv.part"},
		[]string{"Notes: v2?.txt"},
	)
	got := layoutPaths(info)
	root := "[Grp] Show/"
	plainKept := map[int]string{
		0: root + paths.SafeName(long+"01.mkv"),
		2: root + "EP03.mkv",
		4: root + "Extras",
		6: root + "a.mkv",
		8: root + "Notes_ v2_.txt",
	}
	for i, want := range plainKept {
		if got[i] != want {
			t.Errorf("file %d = %q, want its plain name %q", i, got[i], want)
		}
	}
	renamed := map[int]string{1: ".mkv", 3: ".mkv", 7: ".part"}
	for i, ext := range renamed {
		base := filepath.Base(got[i])
		if !strings.Contains(base, " ~") || !strings.HasSuffix(base, ext) {
			t.Errorf("file %d = %q, want a hash tag before %s", i, got[i], ext)
		}
	}
	// A folder named like an earlier file moves aside, with its files.
	if dir := filepath.Dir(got[5]); !strings.HasPrefix(dir, root+"Extras ~") || filepath.Base(got[5]) != "NCOP.mkv" {
		t.Errorf("file 5 = %q, want NCOP.mkv in a renamed Extras folder", got[5])
	}
	seen := make(map[string]bool)
	for i, p := range got {
		low := strings.ToLower(p)
		if seen[low] || seen[low+".part"] {
			t.Errorf("file %d path %q collides", i, p)
		}
		seen[low], seen[low+".part"] = true, true
		for _, seg := range strings.Split(p, "/") {
			if paths.SafeName(seg) != seg || len([]rune(seg)) > maxSafeNameRunes {
				t.Errorf("segment %q of file %d is not a stable safe name", seg, i)
			}
		}
	}
	if again := layoutPaths(info); strings.Join(again, "\n") != strings.Join(got, "\n") {
		t.Fatal("the layout must be the same every time")
	}
}

// A second job on the same torrent and destination works in a private
// folder; the shared folder keeps its data for the next run, which reuses it.
func TestResumableStageLocksTorrentDirs(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".anicli-torrents")
	ih := metainfo.NewHashFromHex(strings.Repeat("ab", 20))
	shared := filepath.Join(base, ih.HexString())

	first := newStageDirs(base, true)
	if got := first.torrentDir(ih); got != shared {
		t.Fatalf("first session dir = %s, want %s", got, shared)
	}
	second := newStageDirs(base, true)
	priv := second.torrentDir(ih)
	if !strings.HasPrefix(priv, shared+".") {
		t.Fatalf("second session dir = %s, want a private dir next to %s", priv, shared)
	}
	for _, d := range []string{shared, priv} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "ep01.mkv.part"), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	second.release(false, false)
	if _, err := os.Stat(priv); !os.IsNotExist(err) {
		t.Fatalf("a private dir can't be resumed and should go: %v", err)
	}
	first.release(false, false)
	if _, err := os.Stat(filepath.Join(shared, "ep01.mkv.part")); err != nil {
		t.Fatalf("an interrupted session should keep its data: %v", err)
	}

	third := newStageDirs(base, true)
	if got := third.torrentDir(ih); got != shared {
		t.Fatalf("the next session should reuse %s, got %s", shared, got)
	}
	third.release(true, false)
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("a finished session should leave nothing behind: %v", err)
	}
}

func age(t *testing.T, root string, d time.Duration) {
	t.Helper()
	when := time.Now().Add(-d)
	_ = filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err == nil {
			_ = os.Chtimes(p, when, when)
		}
		return nil
	})
}

func mkStage(t *testing.T, dir string, files ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPruneResumeBase(t *testing.T) {
	base := t.TempDir()
	h := func(c string) string { return filepath.Join(base, strings.Repeat(c, 40)) }
	oldDir, freshDir, busyDir := h("a"), h("b"), h("c")
	mkStage(t, oldDir, "ep01.mkv.part")
	mkStage(t, freshDir, "ep01.mkv.part")
	mkStage(t, busyDir, "ep01.mkv.part")
	age(t, oldDir, 8*24*time.Hour)
	age(t, busyDir, 8*24*time.Hour)
	busy, held, err := filelock.Try(busyDir + ".lock")
	if err != nil || !held {
		t.Fatalf("lock: %v %v", held, err)
	}
	defer busy.Release()
	privDir := h("d") + ".4242-1"
	mkStage(t, privDir, "ep01.mkv.part")
	legacyOld := filepath.Join(base, ".torrent-stage-111")
	legacyFresh := filepath.Join(base, ".torrent-stage-222")
	mkStage(t, legacyOld, "ep01.mkv")
	mkStage(t, legacyFresh, "ep01.mkv")
	age(t, legacyOld, 2*24*time.Hour)
	stray := h("e") + ".lock"
	mkStage(t, base)
	if err := os.WriteFile(stray, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "notes.txt")
	if err := os.WriteFile(other, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	pruneResumeBase(base, time.Now())

	for p, wantGone := range map[string]bool{
		oldDir: true, freshDir: false, busyDir: false, privDir: true,
		legacyOld: true, legacyFresh: false, stray: true, other: false,
	} {
		_, err := os.Stat(p)
		if gone := os.IsNotExist(err); gone != wantGone {
			t.Errorf("%s: gone = %v, want %v", filepath.Base(p), gone, wantGone)
		}
	}
}

func TestPruneTempStages(t *testing.T) {
	parent := t.TempDir()
	dead := filepath.Join(parent, "anicli-nyaa-play-1")
	live := filepath.Join(parent, "anicli-nyaa-stream-2")
	young := filepath.Join(parent, "anicli-nyaa-3")
	old := filepath.Join(parent, "anicli-nyaa-4")
	self := filepath.Join(parent, "anicli-nyaa-5")
	unrelated := filepath.Join(parent, "anicli-local-reenc-6")
	mkStage(t, dead, tempStageLockName, "data")
	mkStage(t, live, tempStageLockName, "data")
	mkStage(t, young, "data")
	mkStage(t, old, "data")
	mkStage(t, self, "data")
	mkStage(t, unrelated, "data")
	age(t, old, 2*24*time.Hour)
	age(t, self, 2*24*time.Hour)
	age(t, unrelated, 2*24*time.Hour)
	lk, held, err := filelock.Try(filepath.Join(live, tempStageLockName))
	if err != nil || !held {
		t.Fatalf("lock: %v %v", held, err)
	}
	defer lk.Release()

	pruneTempStages(parent, filepath.Base(self), time.Now())

	for p, wantGone := range map[string]bool{dead: true, live: false, young: false, old: true, self: false, unrelated: false} {
		_, err := os.Stat(p)
		if gone := os.IsNotExist(err); gone != wantGone {
			t.Errorf("%s: gone = %v, want %v", filepath.Base(p), gone, wantGone)
		}
	}
}

// A temporary session holds its stage's lock, so another process's prune
// leaves it alone, and releases it on close.
func TestTempSessionHoldsStageLock(t *testing.T) {
	stage := filepath.Join(t.TempDir(), "anicli-nyaa-play-x")
	sess, err := NewSession(stage, SessionOptions{DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, held, _ := filelock.Try(filepath.Join(stage, tempStageLockName)); held {
		t.Fatal("a live session's stage lock should be held")
	}
	pruneTempStages(filepath.Dir(stage), "", time.Now())
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("prune removed a live stage: %v", err)
	}
	sess.Close(true)
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("Close(true) should remove the stage: %v", err)
	}
}

func writeMultiTorrent(t *testing.T, files map[string]int) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "[Grp] Show (1080p)")
	for name, size := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var info metainfo.Info
	info.PieceLength = 16 * 1024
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
	path := filepath.Join(t.TempDir(), "release.torrent")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The player moving to another episode stops the fetch of the one it left,
// once nothing reads it any more.
func TestPlaybackStopsFetchingFilesThePlayerLeft(t *testing.T) {
	t.Setenv("ANICLI_TMP_DIR", t.TempDir())
	t.Cleanup(Jumps(50 * time.Millisecond))
	src := writeMultiTorrent(t, map[string]int{"ep01.mkv": 40000, "ep02.mkv": 40000})
	ctx := context.Background()
	pb, err := OpenPlayback(ctx, []GroupedTarget{{Source: src}}, PlaybackOptions{DisableNet: true})
	if err != nil {
		t.Fatalf("OpenPlayback: %v", err)
	}
	defer pb.Close()
	a, b := pb.Files[0], pb.Files[1]
	priority := func(pf *PlaybackFile) torrent.PiecePriority { return pf.f.State()[1].Priority } // the others share the first or the last
	fetching := func(pf *PlaybackFile) bool {
		return pf.Started() && priority(pf) == torrent.PiecePriorityNormal
	}
	idle := func(pf *PlaybackFile) bool {
		return !pf.Started() && priority(pf) == torrent.PiecePriorityNone
	}
	open := func(pf *PlaybackFile) func() {
		r, err := pf.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = r.Close() }
	}

	soon := func(ok func() bool) bool { // all of a file is fetched a little after it is opened
		for range 200 {
			if ok() {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return false
	}

	closeA := open(a)
	closeA()
	if !soon(func() bool { return fetching(a) }) {
		t.Fatal("the file being played keeps fetching between player requests")
	}
	closeB := open(b)
	if !idle(a) || !soon(func() bool { return fetching(b) }) {
		t.Fatalf("after moving to ep02: ep01 started=%v prio=%v, ep02 started=%v prio=%v",
			a.Started(), priority(a), b.Started(), priority(b))
	}
	closeA = open(a) // back to ep01 while ep02 still has a reader open
	if !soon(func() bool { return fetching(a) }) || !fetching(b) {
		t.Fatal("a file with an open reader keeps fetching")
	}
	closeB()
	if !idle(b) {
		t.Fatal("ep02 should stop once its last reader closes")
	}
	closeA()
	if !fetching(a) {
		t.Fatal("ep01 is still the file being played")
	}
}

// Direct streams only need room for about two files; staged streams need
// room for all of them.
func TestDirectStreamNeedsRoomForTwoFiles(t *testing.T) {
	t.Setenv("ANICLI_TMP_DIR", t.TempDir())
	const fileSize = 4 * 16 * 1024
	src := writeMultiTorrent(t, map[string]int{"ep01.mkv": fileSize, "ep02.mkv": fileSize, "ep03.mkv": fileSize, "ep04.mkv": fileSize})
	prev := transfer.RoomAt
	transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: 2*fileSize + 100} }
	defer func() { transfer.RoomAt = prev }()
	groups := []GroupedTarget{{Source: src}}

	prep, err := PrepareStream(context.Background(), groups, BuildOptions{DisableNet: true})
	if err != nil {
		t.Fatalf("direct PrepareStream with room for two files: %v", err)
	}
	_ = prep.FinishAndCleanup(context.Background(), nil)
	if _, err := PrepareStream(context.Background(), groups, BuildOptions{DisableNet: true, StageFirst: true}); err == nil || !strings.Contains(err.Error(), "it doesn't fit in") {
		t.Fatalf("staged PrepareStream error = %v, want insufficient space", err)
	}
}

// Kept metadata survives the process: a new run reads it from the cache dir
// and checks it against the infohash.
func TestSwarmMetadataDiskCache(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	src := writeMultiTorrent(t, map[string]int{"ep01.mkv": 1000})
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	ih := mi.HashInfoBytes().HexString()
	dir := swarmMetaDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ih+".torrent"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := cachedSwarmMeta(ih); got == nil {
		t.Fatal("metadata in the cache dir should be found")
	}
	// So its magnet tells what it has without joining the swarm.
	magnet := "magnet:?xt=urn:btih:" + ih + "&tr=http://127.0.0.1:1/announce"
	m, err := FetchTorrentMeta(t.Context(), "nyaa:"+magnet, MetaOptions{MagnetTimeout: time.Millisecond})
	if err != nil || len(m.Files) != 1 || m.Files[0].DisplayPath != "ep01.mkv" || m.Magnet != magnet {
		t.Errorf("its magnet = %+v, %v", m, err)
	}
	// A file that doesn't hash to its name is ignored.
	other := strings.Repeat("0", 40)
	if err := os.WriteFile(filepath.Join(dir, other+".torrent"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := cachedSwarmMeta(other); got != nil {
		t.Fatal("metadata under the wrong infohash must be refused")
	}
}
