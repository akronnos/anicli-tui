package archive

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

const piece = 16 * 1024

// torrentOf makes the torrent of the folder release. Its data is stored under
// dest in stage while it is downloaded there. Nothing goes to the network.
func torrentOf(t *testing.T, release, dest string) (target, stage string) {
	t.Helper()
	info := metainfo.Info{PieceLength: piece}
	if err := info.BuildFromFilePath(release); err != nil {
		t.Fatal(err)
	}
	raw, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: raw}
	torrent := filepath.Join(t.TempDir(), "show.torrent")
	f, err := os.Create(torrent)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(mi.Write(f), f.Close()); err != nil {
		t.Fatal(err)
	}
	old := prepareTorrents
	t.Cleanup(func() { prepareTorrents = old })
	prepareTorrents = func(ctx context.Context, groups []nyaa.GroupedTarget, dir string, opts nyaa.BuildOptions) (*nyaa.PreparedTorrentPlan, error) {
		opts.DisableNet = true
		return old(ctx, groups, dir, opts)
	}
	return paths.FormatNyaaTarget(torrent, ""), filepath.Join(dest, ".anicli-torrents", mi.HashInfoBytes().HexString(), filepath.Base(release))
}

func setRoom(t *testing.T, bytes int64) {
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: bytes} }
}

// What fits of a torrent is put in its place, the rest is told of, and what
// there was of it stays for the next run.
func TestMixedDownloadOfATorrentThatDoesNotFit(t *testing.T) {
	release := filepath.Join(t.TempDir(), "[Grp] Show (1080p)")
	data := make([]byte, 3*piece)
	for _, name := range []string{"ep01.mkv", "ep02.mkv"} {
		if err := errors.Join(os.MkdirAll(release, 0o755), os.WriteFile(filepath.Join(release, name), data, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	// An earlier run got the first episode and a piece of the second.
	dest := t.TempDir()
	torrent, stage := torrentOf(t, release, dest)
	half := filepath.Join(stage, "ep02.mkv.part")
	if err := errors.Join(os.MkdirAll(stage, 0o755), os.WriteFile(filepath.Join(stage, "ep01.mkv.part"), data, 0o644), os.WriteFile(half, data[:piece], 0o644)); err != nil {
		t.Fatal(err)
	}

	setRoom(t, piece)
	tracker := transfer.NewTracker("t", nil)
	err := DownloadMixed(t.Context(), nil, []string{torrent}, MixedDownloadOptions{DestDir: dest, WhatFits: true, Tracker: tracker})
	var full *transfer.NoRoomError
	if !errors.As(err, &full) || !full.Begun || full.Need != 2*piece || full.Dir != dest || tracker.Snapshot().Stage != transfer.StageError {
		t.Errorf("got %v at stage %v", err, tracker.Snapshot().Stage)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "Show", filepath.Base(release), "ep01.mkv")); len(got) != len(data) {
		t.Errorf("the first episode has %d bytes", len(got))
	}
	if got, _ := os.ReadFile(half); len(got) < piece {
		t.Errorf("of the second, %d bytes were kept", len(got))
	}

	// No more of it fits, but what else there is does.
	extra := filepath.Join(t.TempDir(), "extra.mkv")
	if err := os.WriteFile(extra, data[:piece/2], 0o644); err != nil {
		t.Fatal(err)
	}
	err = DownloadMixed(t.Context(), nil, []string{torrent, paths.FormatLocalTarget(extra)}, MixedDownloadOptions{DestDir: dest, WhatFits: true, Tracker: tracker})
	if !errors.As(err, &full) || !full.Begun || full.Need != 2*piece {
		t.Errorf("with a file besides, got %v", err)
	}
	found, _ := filepath.Glob(filepath.Join(dest, "*", "extra.mkv"))
	if here, _ := filepath.Glob(filepath.Join(dest, "extra.mkv")); len(found)+len(here) != 1 {
		t.Error("the file besides didn't come")
	}
}

// What a torrent brings and isn't re-encoded is moved to its place: a copy
// would take twice the room.
func TestTorrentVideosTheCodecRulesKeepAreMoved(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg isn't available")
	}
	release := filepath.Join(t.TempDir(), "[Grp] Show (1080p)")
	dest := t.TempDir()
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, codec := range map[string]string{"ep01.mkv": "libx264", "ep02.mkv": "mpeg4"} {
		if out, err := exec.Command(bin, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x120:d=1", "-c:v", codec, "-pix_fmt", "yuv420p", filepath.Join(release, name)).CombinedOutput(); err != nil {
			t.Skipf("no sample: %v (%s)", err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(release, "ep01.ass"), []byte("subtitle"), 0o644); err != nil {
		t.Fatal(err)
	}
	torrent, stage := torrentOf(t, release, dest)
	if err := os.CopyFS(stage, os.DirFS(release)); err != nil { // an earlier run got it all
		t.Fatal(err)
	}
	setRoom(t, 0)
	if err := DownloadMixed(t.Context(), nil, []string{torrent}, MixedDownloadOptions{
		DestDir:  dest,
		Reencode: transfer.ReencodeOptions{Enabled: true, HTTPInput: true, SkipCodecs: []string{"h264"}, VideoCodec: "libx265", Preset: "ultrafast"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ep01.mkv", "ep01.ass", "ep02.mkv"} {
		was, _ := os.ReadFile(filepath.Join(release, name))
		got, err := os.ReadFile(filepath.Join(dest, "Show", filepath.Base(release), name))
		if err != nil || len(got) == 0 || bytes.Equal(got, was) == (name == "ep02.mkv") {
			t.Errorf("%s has %d bytes, and had %d: %v", name, len(got), len(was), err)
		}
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Errorf("the stage is still there: %v", err)
	}
}
