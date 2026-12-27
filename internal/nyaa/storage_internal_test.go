package nyaa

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
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/transfer"
)

// writeTestTorrent saves a .torrent for a one-file release and returns its
// path. No peer has the data, so reads of it block until something ends them.
func writeTestTorrent(t *testing.T, size int) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "[Grp] Show (1080p)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ep01.mkv"), bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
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

// blockedReadEndsWith starts a Read on r, checks it blocks, fails sess's
// storage and expects the Read to return that failure.
func blockedReadEndsWith(t *testing.T, what string, r io.Reader, sess *Session) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(make([]byte, 4096))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("%s: Read returned before any data or failure: %v", what, err)
	case <-time.After(300 * time.Millisecond):
	}
	diskFull := errors.New("no space left on device")
	sess.failStorage(diskFull)
	select {
	case err := <-done:
		if !errors.Is(err, diskFull) {
			t.Fatalf("%s: Read error = %v, want the storage failure", what, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: Read still blocked after the storage failure", what)
	}
}

// A re-encode reads each file several times, so the files stay on the stage
// until the upload ends, and it has to know that they take room there.
// Otherwise each goes once it is sent.
func TestStreamTellsWhatStaysOnTheStage(t *testing.T) {
	t.Setenv("ANICLI_TMP_DIR", t.TempDir())
	torrentFile := writeTestTorrent(t, 40000)
	for _, reencode := range []bool{false, true} {
		prep, err := PrepareStream(t.Context(), []GroupedTarget{{Source: torrentFile}}, BuildOptions{
			DisableNet: true, Reencode: transfer.ReencodeOptions{Enabled: reencode, HTTPInput: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		if st := prep.Plan.Items[0].Stage; (st != nil) != reencode || st != nil && (st.Dir != prep.Session.StageDir || st.Have() != 0) {
			t.Errorf("re-encoding %t: %+v on %s", reencode, st, prep.Session.StageDir)
		}
		if err := prep.FinishAndCleanup(t.Context(), nil); err != nil {
			t.Error(err)
		}
	}
}

// Readers waiting for pieces that the stage can no longer store end with the
// storage error: the stream to the remote fails instead of stalling, and so
// does the player's request.
func TestStorageFailureEndsBlockedReads(t *testing.T) {
	t.Setenv("ANICLI_TMP_DIR", t.TempDir())
	torrentFile := writeTestTorrent(t, 40000)
	groups := []GroupedTarget{{Source: torrentFile}}

	prep, err := PrepareStream(context.Background(), groups, BuildOptions{DisableNet: true})
	if err != nil {
		t.Fatalf("PrepareStream: %v", err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	if len(prep.Plan.Items) != 1 || prep.Plan.Items[0].OpenStream == nil {
		t.Fatalf("stream plan = %+v", prep.Plan.Items)
	}
	rc, err := prep.Plan.Items[0].OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	blockedReadEndsWith(t, "stream", rc, prep.Session)
	_ = rc.Close()

	pb, err := OpenPlayback(context.Background(), groups, PlaybackOptions{DisableNet: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatalf("OpenPlayback: %v", err)
	}
	defer pb.Close()
	r, err := pb.Files[0].Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	blockedReadEndsWith(t, "playback", r, pb.sess)
	_ = r.Close()
	if why := pb.Trouble(); !strings.Contains(why, "no space left on device") {
		t.Errorf("the trouble is %q, not the storage failure", why)
	}

	// A reader opened after the failure fails at once.
	late, err := pb.Files[0].Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	lateErr := make(chan error, 1)
	go func() {
		_, err := late.Read(make([]byte, 16))
		lateErr <- err
	}()
	select {
	case err := <-lateErr:
		if err == nil || !strings.Contains(err.Error(), "no space left on device") {
			t.Fatalf("late reader error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reader opened after the failure blocked")
	}
}

// Downloads and streams keep every selected file in the stage until the
// session closes, so they stop before fetching anything when its disk is too
// small.
func TestPrepareFailsWhenStageDiskTooSmall(t *testing.T) {
	old := transfer.RoomAt
	transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: 1000} }
	t.Cleanup(func() { transfer.RoomAt = old })
	t.Setenv("ANICLI_TMP_DIR", t.TempDir())
	groups := []GroupedTarget{{Source: writeTestTorrent(t, 40000)}}

	stage := filepath.Join(t.TempDir(), "stage")
	_, err := PrepareDownload(context.Background(), groups, "", BuildOptions{TempDir: stage, DisableNet: true})
	if err == nil || !strings.Contains(err.Error(), "it doesn't fit in") {
		t.Fatalf("PrepareDownload error = %v, want insufficient space", err)
	}
	if _, serr := os.Stat(stage); !os.IsNotExist(serr) {
		t.Fatalf("stage dir left behind (stat err %v)", serr)
	}

	for _, stageFirst := range []bool{false, true} {
		_, err := PrepareStream(context.Background(), groups, BuildOptions{DisableNet: true, StageFirst: stageFirst})
		if err == nil || !strings.Contains(err.Error(), "it doesn't fit in") {
			t.Fatalf("PrepareStream(stageFirst=%v) error = %v, want insufficient space", stageFirst, err)
		}
	}
}

func TestSettled(t *testing.T) {
	state := func(complete, checking, marking bool) torrent.FilePieceState {
		s := torrent.FilePieceState{Bytes: 1}
		s.Complete, s.Ok, s.Checking, s.Marking = complete, true, checking, marking
		return s
	}
	there := state(true, false, false)
	for name, c := range map[string]struct {
		pieces []torrent.FilePieceState
		want   bool
	}{
		"an empty file":               {nil, true},
		"all there":                   {[]torrent.FilePieceState{there, there}, true},
		"one not checked yet":         {[]torrent.FilePieceState{there, state(false, true, false)}, false},
		"one missing":                 {[]torrent.FilePieceState{state(false, false, false), there}, false},
		"one checked once more":       {[]torrent.FilePieceState{state(true, true, false), there}, false},
		"one that is noted right now": {[]torrent.FilePieceState{there, state(true, false, true)}, false},
	} {
		if got := settled(c.pieces); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A session may close while a piece that was just checked is noted as
// complete, for which anacrolix goes through the others of its file and
// panics if it finds none.
func TestStorageKnowsItsPiecesAfterItCloses(t *testing.T) {
	sess, err := NewSession(t.TempDir(), SessionOptions{DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(true)
	const pieceSize = 16 << 10
	info := &metainfo.Info{Name: "ep01.mkv", PieceLength: pieceSize, Length: 4 * pieceSize, Pieces: make([]byte, 4*metainfo.HashSize)}
	tor, err := sess.Storage.OpenTorrent(t.Context(), info, metainfo.Hash{1})
	if err != nil {
		t.Fatal(err)
	}
	first := tor.Piece(info.Piece(0))
	if _, err := first.WriteAt(make([]byte, pieceSize), 0); err != nil {
		t.Fatal(err)
	}
	if err := first.MarkComplete(); err != nil {
		t.Fatal(err)
	}
	_ = sess.Storage.Close()
	if c := first.Completion(); !c.Ok || !c.Complete {
		t.Errorf("after it closed, the piece is %+v", c)
	}
}
