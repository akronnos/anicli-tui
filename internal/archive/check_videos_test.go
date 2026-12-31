package archive_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/transfer/mkvtest"
)

// A video that was damaged before it was uploaded: its container is whole, so
// only what is in the video tells.
func TestCheckNamesDamagedVideos(t *testing.T) {
	s := newSecond(t, 1, false)
	good, bad := string(mkvtest.Episode(20)), string(mkvtest.Episode(21, 8, 15))
	s.upload(map[string]string{"ep1.mkv": good, "ep2.mkv": bad, "ep3.mkv": string(mkvtest.Episode(22, 3))}, archive.IfExistsAdd)
	const two, three = "Show.tar.enc · ep2.mkv: damaged at 00:08, 00:15: audio jpn", "Show.tar.enc · ep3.mkv: damaged at 00:03: audio jpn"
	finds := func(did string, videos []string, change func(*archive.CheckOptions)) {
		t.Helper()
		snap, err := s.check(change, s.remotes[0])
		if videos == nil {
			if err != nil || snap.Stage != transfer.StageDone || snap.Message != did {
				t.Errorf("%v, told %+v, want %q", err, snap, did)
			}
			return
		}
		tr := s.trouble(err)
		if !slices.Equal(tr.Videos, videos) || len(tr.Damaged) != 0 || tr.Did != did || snap.Stage != transfer.StageError || len(snap.Warnings) != len(videos) {
			t.Errorf("damaged %q and %q, did %q, want %q and %q\n%+v", tr.Videos, tr.Damaged, tr.Did, videos, did, snap)
		}
	}
	finds("1 whole file(s)", []string{two, three}, nil)
	finds("1 checked before", []string{two, three}, nil) // which it says again, without reading it
	finds("1 whole file(s)", []string{two, three}, func(o *archive.CheckOptions) { o.Again = true })

	// Earlier versions didn't look at videos, so what they checked is read again.
	file := filepath.Join(os.Getenv("ANICLI_DATA_DIR"), "checked.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	old := make(map[string]map[string]any)
	if err := json.Unmarshal(raw, &old); err != nil || len(old) != 1 {
		t.Fatal(err, old)
	}
	for _, c := range old {
		delete(c, "looked")
		delete(c, "videos")
	}
	if raw, err = json.Marshal(old); err == nil {
		err = os.WriteFile(file, raw, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	finds("1 whole file(s)", []string{two, three}, nil)

	// It is copied all the same, as it is in the backup.
	snap, err := s.copy(nil)
	if err != nil || snap.Stage != transfer.StageDone || !strings.HasSuffix(strings.Join(snap.Warnings, "|"), "|ep2.mkv: damaged at 00:08, 00:15: audio jpn|ep3.mkv: damaged at 00:03: audio jpn") {
		t.Errorf("copied: %v, told %+v", err, snap)
	}
	s.has("1:" + showRel)
	if snap, err := s.copy(nil); err != nil || snap.Message != "1 already there" {
		t.Errorf("copied again: %v, told %+v", err, snap)
	}
	if _, err := s.check(nil, s.to); !slices.Equal(s.trouble(err).Videos, []string{two, three}) {
		t.Errorf("at the second place: %v", err)
	}

	// Once a better one takes its place, or it is moved or deleted, that is told
	// of what the container shows.
	s.upload(map[string]string{"ep2.mkv": string(mkvtest.Episode(23))}, archive.IfExistsAdd)
	finds("1 whole file(s); 1 checked before", []string{three}, nil)
	edit := func(e archive.Edit) {
		t.Helper()
		opts := archive.PeekOptions{Password: partsPass, RcloneBin: s.opts.RcloneBin, RcloneFlags: s.opts.RcloneFlags}
		idx, err := archive.Peek(t.Context(), s.at(0, showRel), opts)
		if err == nil {
			_, err = archive.EditContainer(t.Context(), idx, e, archive.EditOptions{DeleteOptions: archive.DeleteOptions{RcloneBin: s.opts.RcloneBin, RcloneFlags: s.opts.RcloneFlags}, Password: partsPass})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	const show = "Show/ep3.mkv"
	edit(archive.Edit{Move: []archive.MoveTo{{From: show, To: "Show/S01E03.mkv"}}})
	finds("1 whole file(s); 2 checked before", []string{strings.Replace(three, "ep3", "S01E03", 1)}, nil)
	edit(archive.Edit{Delete: []string{"Show/S01E03.mkv"}})
	finds("1 whole file(s); 2 checked before", nil, nil) // the second list of changes took the place of the first
}

// Videos of this device can be looked through too, and nothing is changed.
func TestCheckOfLooseVideos(t *testing.T) {
	s := newSecond(t, 1, false)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"A/ep1.mkv": string(mkvtest.Episode(20)), "A/ep2.mkv": string(mkvtest.Episode(20, 8)), "A/note.txt": "x", "B/other.mp4": "not Matroska", "B/ep1.mkv": string(mkvtest.Episode(9)),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeContainer(t, filepath.Join(dir, "Box.tar.enc"), "ep5.mkv", string(mkvtest.Episode(20, 4)))
	noPassword := func(o *archive.CheckOptions) { o.Password = "" }

	snap, err := s.check(noPassword, filepath.Join(dir, "A/ep1.mkv"))
	if err != nil || snap.Message != "1 video(s) without damage" || snap.DoneBytes != int64(len(mkvtest.Episode(20))) || snap.Work.Received.Bytes != 0 {
		t.Errorf("one: %v, told %+v", err, snap)
	}
	for range 2 {
		snap, err = s.check(nil, dir)
		if tr := s.trouble(err); !slices.Equal(tr.Videos, []string{"Box.tar.enc · ep5.mkv: damaged at 00:04: audio jpn", "ep2.mkv: damaged at 00:08: audio jpn"}) || !strings.Contains(tr.Did, "2 video(s) without damage") || len(tr.Failed) != 0 {
			t.Errorf("the folder: %q, did %q, told %+v", tr.Videos, tr.Did, snap)
		}
	}
	link := filepath.Join(t.TempDir(), "downloads")
	if err := os.Symlink(filepath.Join(dir, "A"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.check(noPassword, link); err == nil || !strings.Contains(err.Error(), "without the containers' password") {
		t.Errorf("a folder may have containers: %v", err)
	}
	if _, err := s.check(nil, link); len(s.trouble(err).Failed) != 0 || !slices.Equal(s.trouble(err).Videos, []string{"ep2.mkv: damaged at 00:08: audio jpn"}) {
		t.Errorf("a link to a folder: %v", err)
	}
	t.Chdir(dir)
	for _, there := range []string{"./A", "A", "./A/"} {
		if _, err := s.check(nil, there); len(s.trouble(err).Failed) != 0 || len(s.trouble(err).Videos) != 1 {
			t.Errorf("%s: %v", there, err)
		}
	}
	if _, err := s.check(nil, "."); len(s.trouble(err).Failed) != 0 || len(s.trouble(err).Videos) != 2 {
		t.Errorf("the folder it is in: %v", err)
	}
	if _, err := s.check(nil, "./Box.tar.enc"); len(s.trouble(err).Failed) != 0 || len(s.trouble(err).Videos) != 1 {
		t.Errorf("a container by its short path: %v", err)
	}
	for _, f := range snap.Files {
		if want := map[string]string{"ep2.mkv": "error", "other.mp4": "skipped"}[f.Name]; want != "" && f.Status != want {
			t.Errorf("%s is %s", f.Name, f.Status)
		}
	}
	if _, err := s.check(nil, filepath.Join(dir, "A/gone.mkv")); err == nil {
		t.Error("one that isn't there")
	}
	// What else is on the disk of the second copy isn't aniCLI's.
	if snap, err := s.check(func(o *archive.CheckOptions) { o.Second = dir }, dir); err == nil || strings.Contains(err.Error(), "ep2.mkv") {
		t.Errorf("the second place: %v, told %+v", err, snap)
	}
}
