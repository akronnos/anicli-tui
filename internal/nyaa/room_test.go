package nyaa_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/transfer"
)

func setRoom(t *testing.T, f func(string) transfer.Room) {
	t.Helper()
	old := transfer.RoomAt
	transfer.RoomAt = f
	t.Cleanup(func() { transfer.RoomAt = old })
}

// A torrent brings the files that fit when asked to, whole and in their
// order. Without that, or if the job brings more besides, nothing is fetched.
func TestTorrentThatDoesNotFit(t *testing.T) {
	files := map[string][]byte{"ep01.mkv": piecesOf('1', 3), "ep02.mkv": piecesOf('2', 5), "ep03.mkv": piecesOf('3', 3)}
	const piece = 16 * 1024
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	dest := t.TempDir()
	prepare := func(room int64, opts nyaa.BuildOptions) (*nyaa.PreparedTorrentPlan, *transfer.NoRoomError) {
		t.Helper()
		setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: room} })
		opts.DisableNet = true
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(dest, ".anicli-torrents"), opts)
		var full *transfer.NoRoomError
		if err != nil && !errors.As(err, &full) {
			t.Fatalf("PrepareDownload: %v", err)
		}
		return prep, full
	}

	for _, tc := range []struct {
		room int64
		opts nyaa.BuildOptions
		need int64
	}{
		{10 * piece, nyaa.BuildOptions{}, 11 * piece},
		{12 * piece, nyaa.BuildOptions{Also: 2 * piece}, 13 * piece},
		{2 * piece, nyaa.BuildOptions{WhatFits: true}, 11 * piece},
	} {
		if _, full := prepare(tc.room, tc.opts); full == nil || full.Need != tc.need || full.Begun || full.Dir != dest {
			t.Errorf("with room for %d: %+v", tc.room, full)
		}
	}

	prep, full := prepare(7*piece, nyaa.BuildOptions{WhatFits: true, ExtraPeers: sw.peers})
	if full != nil || prep.LeftOut != 5*piece {
		t.Fatalf("what fits: %+v, %+v", full, prep)
	}
	placeAndFinish(t, dest, prep)
	got := filesUnder(t, dest)
	if len(got) != 2 || string(got["ep01.mkv"]) != string(files["ep01.mkv"]) || string(got["ep03.mkv"]) != string(files["ep03.mkv"]) {
		t.Errorf("placed %q", keys(got))
	}
}

// Something else may fill the disk while a torrent comes. What it has stays
// for the next run.
func TestTorrentStopsWhenTheDiskFillsUp(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(time.Millisecond))
	files := map[string][]byte{"ep01.mkv": piecesOf('1', 3), "ep02.mkv": piecesOf('2', 3)}
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	dest := t.TempDir()
	base := filepath.Join(dest, ".anicli-torrents")
	writeStagePart(t, base, sw, "ep01.mkv", files["ep01.mkv"])
	looks := 0
	setRoom(t, func(string) transfer.Room {
		if looks++; looks > 2 {
			return transfer.Room{Bytes: 100}
		}
		return transfer.Room{Bytes: 1 << 30}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, base, nyaa.BuildOptions{DisableNet: true})
	var full *transfer.NoRoomError
	if !errors.As(err, &full) || !full.Begun || full.Dir != dest || full.Need != 3*16*1024 || looks != 3 {
		t.Errorf("got %v after %d looks", err, looks)
	}
	var kept bool
	for _, data := range filesUnder(t, base) {
		kept = kept || string(data) == string(files["ep01.mkv"])
	}
	if !kept {
		t.Error("what was there is gone")
	}
}
