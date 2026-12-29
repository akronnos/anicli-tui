package mux

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// showWithOST has two episodes of Show on this device, their subtitles, and
// the soundtrack of Show on the cloud, which has no picture.
func showWithOST(t *testing.T) (opts Options, cloud *anitsutest.Server, songs map[string][]byte) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // the cloud's list of OSTs is kept
	pictures := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(pictures.Close)
	albumstest.Serve(t, &albums.APIURL, nil)

	dir := t.TempDir()
	first := makeVideo(t, filepath.Join(dir, "Show", "Show - 01.mkv"), "30", "jpn")
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "Show", "Show - 02.mkv"), string(data))
	for _, n := range []string{"01", "02"} {
		write(t, filepath.Join(dir, "subs", "Show - "+n+".por.srt"), strings.ReplaceAll(srt, "%", "hi"))
	}
	songs = map[string][]byte{
		"OSTs/Animes/S/Show/Blue Sky/01.mp3": append(albumstest.MP3("TALB", "Blue Sky"), bytes.Repeat([]byte("a"), 100_000)...),
		"OSTs/Animes/S/Show/Blue Sky/02.mp3": append(albumstest.MP3("TALB", "Blue Sky"), bytes.Repeat([]byte("b"), 140_000)...),
	}
	cloud = anitsutest.Serve(t, songs)
	return Options{
		Video:      []string{filepath.Join(dir, "Show")},
		Subs:       TrackSource{Targets: []string{filepath.Join(dir, "subs")}},
		Resolve:    player.ResolveOptions{TempDir: t.TempDir(), Client: cloud.Client},
		Catalog:    []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show", Image: pictures.URL + "/show.png"}},
		IncludeOST: true,
	}, cloud, songs
}

func filesIn(t *testing.T, dir string) (out []string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func TestSavedMergesGetTheirOST(t *testing.T) {
	opts, cloud, songs := showWithOST(t)
	opts.IncludeCovers = true
	dest := t.TempDir()
	p := prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	size := bytesOf(p.SongsToSave(dest))
	if about := p.AboutOST(p.SongsToSave(dest)); about != "OST: 2 files, "+transfer.FormatBytes(size) || size < 240_000 {
		t.Errorf("before it, %q, %d bytes", about, size)
	}
	listed := len(cloud.Listed())

	// What it takes counts: without room for the songs it may still start.
	save := DownloadOptions{DestDir: dest}
	need := p.DownloadBytes(save)
	if p.SetOST(false, ""); p.DownloadBytes(save) != need-size {
		t.Errorf("takes %d, and %d without the OST of %d", need, p.DownloadBytes(save), size)
	}
	if _, about := p.SongsToSave(dest), p.AboutOST(nil); about != "" {
		t.Errorf("without it, %q", about)
	}
	p.SetOST(true, "")
	if warn, err := p.CheckDownload(transfer.Room{Bytes: need - 1}, save); err != nil || !strings.HasPrefix(warn, "the OST may not fit whole: with it, about ") {
		t.Errorf("with little room: %q, %v", warn, err)
	}
	if warn, err := p.CheckDownload(transfer.Room{Bytes: need}, save); err != nil || warn != "" {
		t.Errorf("with room: %q, %v", warn, err)
	}

	tracker := transfer.NewTracker("t", nil)
	save.Tracker = tracker
	res, err := p.Download(t.Context(), save)
	if err != nil || res.OSTErr != nil || res.Songs != 2 || len(res.Files) != 2 {
		t.Fatalf("%+v, %v", res, err)
	}
	all := []string{"Show/OST/Blue Sky/01.mp3", "Show/OST/Blue Sky/02.mp3", "Show/OST/Blue Sky/cover.jpg", "Show/Show - 01.mkv", "Show/Show - 02.mkv", "Show/cover.png"}
	if got := filesIn(t, dest); !slices.Equal(got, all) {
		t.Errorf("saved %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "Show", "OST", "Blue Sky", "02.mp3")); !bytes.Equal(got, songs["OSTs/Animes/S/Show/Blue Sky/02.mp3"]) {
		t.Errorf("a song came as %d bytes", len(got))
	}
	if snap := tracker.Snapshot(); snap.Stage != transfer.StageDone || snap.Message != "2 episode(s) merged, with 2 file(s) of the OST" || snap.DoneFiles != 4 || snap.TotalFiles != 4 || snap.DoneBytes != snap.TotalBytes {
		t.Errorf("ended with %+v", snap)
	}
	if n := len(cloud.Listed()); n != listed {
		t.Errorf("looked for the OST again: %d folders listed, and %d before", n, listed)
	}

	// Once they are there, nothing comes again.
	reads := cloud.Reads.Load()
	p = prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	if about := p.AboutOST(p.SongsToSave(dest)); about != "OST: 2 files there already" {
		t.Errorf("when they are there, %q", about)
	}
	if res, err = p.Download(t.Context(), DownloadOptions{DestDir: dest}); err != nil || len(res.Skipped) != 2 || res.Songs != 2 || cloud.Reads.Load() != reads {
		t.Errorf("again: %+v, %v, %d reads", res, err, cloud.Reads.Load()-reads)
	}
	// One that is missing does, beside episodes that were merged before.
	if err := os.Remove(filepath.Join(dest, "Show", "OST", "Blue Sky", "01.mp3")); err != nil {
		t.Fatal(err)
	}
	p = prepared(t, t.Context(), opts)
	if res, err = p.Download(t.Context(), DownloadOptions{DestDir: dest}); err != nil || res.Songs != 2 || !slices.Equal(filesIn(t, dest), all) {
		t.Errorf("one more: %+v, %v, %q", res, err, filesIn(t, dest))
	}

	// The episodes are of use without a song that can't be saved.
	dest = t.TempDir()
	p = prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	write(t, filepath.Join(dest, "Show", "OST", "Blue Sky", "01.mp3", "a folder, not a song"), "")
	tracker = transfer.NewTracker("t", nil)
	res, err = p.Download(t.Context(), DownloadOptions{DestDir: dest, Tracker: tracker})
	if err != nil || res.OSTErr == nil || res.Songs != 1 || len(res.Files) != 2 || len(res.Failed) != 0 {
		t.Errorf("without a song: %+v, %v", res, err)
	}
	if snap := tracker.Snapshot(); snap.Stage != transfer.StageDone || !strings.Contains(strings.Join(snap.Warnings, " "), "Not all of the OST came: ") {
		t.Errorf("without a song, it ended with %+v", snap)
	}
}

func TestSentMergesGetTheirOST(t *testing.T) {
	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	opts, cloud, _ := showWithOST(t)
	send := StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: t.TempDir(), Password: "pw", RcloneBin: rclone}}
	videos := opts.Video[0]
	stream := func(ost bool, episodes ...string) (transfer.StreamResult, string, *archive.ArchiveIndex) {
		t.Helper()
		o := opts
		o.IncludeOST, o.Video = ost, nil
		for _, ep := range episodes {
			o.Video = append(o.Video, filepath.Join(videos, "Show - "+ep+".mkv"))
		}
		p := prepared(t, t.Context(), o)
		s := send
		s.Tracker = transfer.NewTracker("t", nil)
		res, err := p.Stream(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		c, err := p.FindUploaded(t.Context(), s.StreamOptions)
		if err != nil || c == nil {
			t.Fatalf("no container: %v", err)
		}
		cmp, err := p.CompareUploaded(t.Context(), *c, s.StreamOptions)
		if err != nil || len(cmp.Missing) > 0 {
			t.Fatalf("still lacks %v, %v", cmp.Missing, err)
		}
		return res, s.Tracker.Snapshot().Message, cmp.Index
	}
	in := func(idx *archive.ArchiveIndex) (out []string) {
		for _, e := range idx.Entries {
			if !e.IsDir {
				out = append(out, e.Path)
			}
		}
		slices.Sort(out)
		return out
	}

	if _, _, idx := stream(false, "01"); !slices.Equal(in(idx), []string{"Show/Show - 01.mkv"}) {
		t.Fatalf("without it, sent %q", in(idx))
	}
	if res, said, _ := stream(false, "01"); !res.Skipped || said != "Nothing to send: Show.tar.enc already has the 1 episode(s)" {
		t.Errorf("again without it, %+v, %q", res, said)
	}
	// Its episodes are there, and the OST isn't: only that goes.
	want := []string{"Show/OST/Blue Sky/01.mp3", "Show/OST/Blue Sky/02.mp3", "Show/Show - 01.mkv"}
	if res, said, idx := stream(true, "01"); res.FilesCount != 2 || res.FilesPresent != 1 || !slices.Equal(in(idx), want) {
		t.Errorf("sent %d, %d were there, %q, and it has %q", res.FilesCount, res.FilesPresent, said, in(idx))
	}
	reads := cloud.Reads.Load()
	if res, _, idx := stream(true, "01"); !res.Skipped || !slices.Equal(in(idx), want) {
		t.Errorf("with all of it there, sent %+v", res)
	}
	want = append(want, "Show/Show - 02.mkv")
	if res, _, idx := stream(true, "01", "02"); res.FilesCount != 1 || res.FilesPresent != 3 || !slices.Equal(in(idx), want) {
		t.Errorf("sent %d, %d were there, and it has %q", res.FilesCount, res.FilesPresent, in(idx))
	}
	if n := cloud.Reads.Load(); n != reads {
		t.Errorf("songs that are there were read %d times", n-reads)
	}

	// What is to go counts, and only that.
	p := prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	with := p.UploadBytes(nil)
	size := bytesOf(p.SongsToSend(nil))
	if p.SetOST(false, ""); size == 0 || p.UploadBytes(nil) != with-size {
		t.Errorf("sends %d, and %d without the OST of %d", with, p.UploadBytes(nil), size)
	}
	p.SetOST(true, "")
	c, err := p.FindUploaded(t.Context(), send.StreamOptions)
	if err != nil {
		t.Fatal(err)
	}
	cmp, err := p.CompareUploaded(t.Context(), *c, send.StreamOptions)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmp.Lost) > 0 {
		t.Errorf("a new container would lack %q", cmp.Lost)
	}
	if left := p.SongsToSend(cmp.Index); len(left) != 0 || p.AboutOST(left) != "OST: 2 files there already" || p.UploadBytes(cmp.Index) != 0 {
		t.Errorf("still to go: %v, %d bytes", left, p.UploadBytes(cmp.Index))
	}
}

// The songs of a season go to its folder, as in a download, and only with its
// episodes.
func TestOSTOfTheSeasonsThatAreMerged(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	cloud := anitsutest.Serve(t, map[string][]byte{
		"OSTs/Animes/S/Show/Show Season 1 OST/one.mp3": []byte("1"),
		"OSTs/Animes/S/Show/Show Season 2 OST/two.mp3": []byte("2"),
		"OSTs/Animes/O/Other/song.mp3":                 []byte("3"),
	})
	s1, s2, other := &Job{Rel: "Show/Season 1/01.mkv"}, &Job{Rel: "Show/Season 2/01.mkv"}, &Job{Rel: "Other/01.mkv"}
	p := &Plan{
		opts: Options{IncludeOST: true, Catalog: []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}, {ID: 2, Name: "Other", Path: "Animes/Letra O", Title: "Other"}}},
		Jobs: []*Job{s1, s2, other},
	}
	if p.FindOST(t.Context(), nil); p.AboutOST(nil) != "The OST doesn't go along: it needs a login to Anitsu" {
		t.Errorf("nobody signed in: %q", p.AboutOST(nil))
	}
	p.opts.Resolve.Client = anitsu.NewPublicClient("")
	if p.FindOST(t.Context(), nil); p.AboutOST(nil) != "The OST doesn't go along: it needs a login to Anitsu" {
		t.Errorf("only World Cloud: %q", p.AboutOST(nil))
	}
	p.opts.Resolve.Client = cloud.Client
	var said []string
	p.FindOST(t.Context(), func(s string) { said = append(said, s) })
	for name, tc := range map[string]struct {
		jobs []*Job
		want []string
	}{
		"all":      {p.Jobs, []string{"Show/Season 1/OST/one.mp3", "Show/Season 2/OST/two.mp3", "Other/OST/song.mp3"}},
		"season 1": {[]*Job{s1}, []string{"Show/Season 1/OST/one.mp3"}},
		"other":    {[]*Job{other}, []string{"Other/OST/song.mp3"}},
		"none":     {nil, nil},
	} {
		var got []string
		for _, it := range p.songsOf(tc.jobs) {
			got = append(got, it.RelPath)
		}
		slices.Sort(got)
		slices.Sort(tc.want)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
	if len(said) == 0 {
		t.Error("it didn't tell what it did")
	}

	// It isn't looked for again unless the episodes go elsewhere.
	p.Jobs = []*Job{s2}
	p.FindOST(t.Context(), func(s string) { t.Errorf("looked again for some of them: %s", s) })
	p.Jobs = []*Job{{Rel: "Show/Season 2 [BD]/01.mkv"}}
	p.FindOST(t.Context(), nil)
	if got := p.songsOf(p.Jobs); len(got) != 1 || got[0].RelPath != "Show/Season 2 [BD]/OST/two.mp3" {
		t.Errorf("in another folder: %v", got)
	}
	p.Jobs = []*Job{{Rel: "Nothing Known/01.mkv"}}
	if p.FindOST(t.Context(), nil); p.AboutOST(nil) != "No OST was found on Anitsu" {
		t.Errorf("without one: %q", p.AboutOST(nil))
	}
}

// What stays out for its format is told, and another format is another search.
func TestTheOSTOfAMergeInOneFormat(t *testing.T) {
	opts, cloud, _ := showWithOST(t)
	cloud.Put("OSTs/Animes/S/Show/Blue Sky/01.flac", bytes.Repeat([]byte("f"), 300_000))
	opts.OSTFormat = config.OSTFLAC
	p := prepared(t, t.Context(), opts)
	dest := t.TempDir()
	about := func(want string, songs ...string) {
		t.Helper()
		var said []string
		p.FindOST(t.Context(), func(s string) { said = append(said, s) })
		if len(said) == 0 {
			t.Error("it didn't look")
		}
		p.FindOST(t.Context(), func(s string) { t.Errorf("looked again: %s", s) })
		var got []string
		for _, it := range p.SongsToSave(dest) {
			got = append(got, filepath.Base(it.RelPath))
		}
		if slices.Sort(got); !slices.Equal(got, songs) {
			t.Errorf("it has %q", got)
		}
		if a := p.AboutOST(p.SongsToSave(dest)); !strings.HasSuffix(a, want) || !strings.HasPrefix(a, fmt.Sprintf("OST: %d files, ", len(songs))) {
			t.Errorf("said %q", a)
		}
	}
	about("KiB, without 97.7 KiB of the same songs in MP3", "01.flac", "02.mp3")
	p.SetOST(true, config.OSTMP3)
	about("KiB, without 293.0 KiB of the same songs in other versions", "01.mp3", "02.mp3")
	p.SetOST(true, "")
	about("KiB", "01.flac", "01.mp3", "02.mp3")
}

// "No OST" is only said when the cloud was asked, and the merge asks again.
func TestAnOSTThatTheCloudDidntListYet(t *testing.T) {
	opts, cloud, _ := showWithOST(t)
	refuse := func(dir string) {
		cloud.Refuse(func(p string) (string, bool) { return "3600", p == dir })
	}
	refuse("OSTs/Animes")
	p := prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	dest := t.TempDir()
	if about := p.AboutOST(p.SongsToSave(dest)); about != "The cloud didn't say whether it has the OST (HTTP 429: Too many requests. Please slow down.). It is asked again when the merge starts" {
		t.Errorf("before it, %q", about)
	}
	cloud.Refuse(nil)
	if res, err := p.Download(t.Context(), DownloadOptions{DestDir: dest}); err != nil || res.OSTErr != nil || res.Songs != 2 {
		t.Errorf("asked again: %+v, %v", res, err)
	}

	// If it still doesn't, the episodes are of use, and it is told. What it listed is
	// kept, so this is another device.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	refuse("OSTs/Animes/S/Show/Blue Sky")
	p = prepared(t, t.Context(), opts)
	tracker := transfer.NewTracker("t", nil)
	res, err := p.Download(t.Context(), DownloadOptions{DestDir: t.TempDir(), Tracker: tracker})
	if snap := tracker.Snapshot(); err != nil || res.OSTErr == nil || len(res.Files) != 2 || snap.Stage != transfer.StageDone || len(snap.Warnings) != 1 || !strings.HasPrefix(snap.Warnings[0], "Not all of the OST came: ") {
		t.Errorf("%+v, %v, %q", res, err, snap.Warnings)
	}
	// Unless it wasn't asked for any more.
	p = prepared(t, t.Context(), opts)
	p.FindOST(t.Context(), nil)
	p.SetOST(false, "")
	if about := p.AboutOST(nil); about != "" {
		t.Errorf("without it, %q", about)
	}
	if res, err := p.Download(t.Context(), DownloadOptions{DestDir: t.TempDir()}); err != nil || res.OSTErr != nil {
		t.Errorf("without it, %+v, %v", res, err)
	}

	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	tracker = transfer.NewTracker("t", nil)
	p = prepared(t, t.Context(), opts)
	to := StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: t.TempDir(), Password: "pw", Tracker: tracker}}
	if _, err := p.Stream(t.Context(), to); err != nil || !slices.ContainsFunc(tracker.Snapshot().Warnings, func(w string) bool { return strings.HasPrefix(w, "Not all of the OST came: ") }) {
		t.Errorf("sent: %v, %q", err, tracker.Snapshot().Warnings)
	}
}
