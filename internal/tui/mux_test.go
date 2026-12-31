package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
)

func muxTestModel(t *testing.T, w, h int) *Model {
	t.Helper()
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "")
	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.settings.DefaultPassword = ""
	m.settings.DefaultRemote = ""
	m.settings.TempRemote = ""
	m.settings.IncludeCovers = false
	m.settings.TempDir = t.TempDir()
	m.settings.DownloadDir = t.TempDir()
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	t.Cleanup(func() { m.shutdown(5 * time.Second) })
	return m
}

// keys sends key presses by name ("enter", "down") or as typed text.
func keys(m *Model, ks ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range ks {
		_, cmd = m.Update(keyMsgFromString(k))
	}
	return cmd
}

func screen(m *Model) string { return ansi.Strip(m.View()) }

func TestMuxWindowGathersSourcesAcrossTabs(t *testing.T) {
	m := muxTestModel(t, 36, 60)
	var got mux.Options
	m.muxPrepare = func(_ context.Context, opts mux.Options) (*mux.Plan, error) {
		got = opts
		return nil, errors.New("the source is down")
	}

	// Video: a Nyaa release.
	m.tab, m.searchSource = TabSearch, searchNyaa
	release := nyaa.TorrentItem{ID: "123", Title: "[Sub] Frieren (01-28) [1080p]", ViewURL: "https://nyaa.si/view/123"}
	m.nyaaItems = []nyaa.TorrentItem{release}
	video := []string{torrentItemTarget(release)}
	keys(m, "M")
	if m.modal != ModalMux || m.mux.focus != mfVideo || !strings.Contains(screen(m), "[Nyaa] [Sub] Frieren (01-28)") {
		t.Fatalf("M did not bring the release:\n%s", screen(m))
	}
	keys(m, "enter")
	if !slices.Equal(m.mux.src[muxVideo], video) || m.mux.focus != mfAudio {
		t.Fatalf("video = %q, focus %d", m.mux.src[muxVideo], m.mux.focus)
	}
	keys(m, "enter") // a second Enter must not make it the audio source too
	if len(m.mux.src[muxAudio]) != 0 || !m.statusIsErr {
		t.Fatalf("the video's own source was taken for audio: %q", m.mux.src[muxAudio])
	}
	keys(m, "esc")
	if m.modal != ModalNone || !strings.Contains(strings.Split(screen(m), "\n")[0], "M:V") {
		t.Fatalf("no reminder in the header:\n%s", screen(m))
	}

	// Audio: a folder of the Browse tab. The header chip opens the window too.
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra F/Frieren", Files: []anitsu.FileInfo{{Name: "Season 1", IsDirectory: true}}})
	m.View()
	m.Update(tea.MouseMsg{X: m.frame.muxBadge[0], Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.modal != ModalMux || m.mux.focus != mfAudio || !strings.Contains(screen(m), "[Anitsu] Frieren/Season 1") {
		t.Fatalf("focus %d:\n%s", m.mux.focus, screen(m))
	}
	keys(m, "enter")
	keys(m, strings.Split("por,jpn", "")...)
	keys(m, "down")
	keys(m, strings.Split("-5x0", "")...) // x is no number
	keys(m, "down", " ", "esc")

	// Subtitles: one of two marked local files; the other stays marked.
	dir := t.TempDir()
	subs := []string{filepath.Join(dir, "a.srt"), filepath.Join(dir, "b.srt")}
	for _, s := range subs {
		if err := os.WriteFile(s, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		m.selected[paths.FormatLocalTarget(s)] = true
	}
	m.tab = TabLocal
	keys(m, "M")
	if m.mux.focus != mfSubs || !strings.Contains(screen(m), "2 marked") {
		t.Fatalf("focus %d:\n%s", m.mux.focus, screen(m))
	}
	keys(m, "right", "right", "enter")
	if want := []string{paths.FormatLocalTarget(subs[1])}; !slices.Equal(m.mux.src[muxSubs], want) || !m.selected["local:"+subs[0]] || len(m.selected) != 1 {
		t.Fatalf("subs = %q, still marked %v", m.mux.src[muxSubs], m.selected)
	}
	keys(m, "up", "enter") // the same item again takes it back
	if len(m.mux.src[muxSubs]) != 0 {
		t.Fatalf("Enter did not take the source back: %q", m.mux.src[muxSubs])
	}
	m.mux.setFocus(mfAudio)
	keys(m, "l", "l") // straight to the role; then it is text for its language
	if m.mux.focus != mfSubsLang || len(m.mux.src[muxSubs]) != 1 {
		t.Fatalf("l: focus %d, subs %q", m.mux.focus, m.mux.src[muxSubs])
	}
	m.mux.in[mfSubsLang].SetValue("")
	keys(m, "up", "enter", "+")
	keys(m, strings.Split("tosho:456", "")...)
	keys(m, "enter")
	if !slices.Equal(m.mux.src[muxSubs], []string{"tosho:456"}) {
		t.Fatalf("typed source = %q", m.mux.src[muxSubs])
	}

	// The check gets all of it, and its failure is shown in the form.
	_, cmd := m.Update(keyMsgFromString("enter"))
	if m.mux.phase != muxChecking || !strings.Contains(screen(m), "Looking") {
		t.Fatalf("not checking:\n%s", screen(m))
	}
	msg, ok := next[msgMuxChecked](runCmd(cmd), 5*time.Second)
	if !ok {
		t.Fatal("no answer from the check")
	}
	m.Update(msg)
	wantAudio := mux.TrackSource{Targets: []string{"Animes/Letra F/Frieren/Season 1"}, Langs: []string{"por", "jpn"}, Delays: []time.Duration{-50 * time.Millisecond}, Keep: true}
	if !slices.Equal(got.Video, video) || !slices.Equal(got.Subs.Targets, []string{"tosho:456"}) || got.Subs.Keep ||
		!slices.Equal(got.Audio.Targets, wantAudio.Targets) || !slices.Equal(got.Audio.Langs, wantAudio.Langs) || !slices.Equal(got.Audio.Delays, wantAudio.Delays) || !got.Audio.Keep {
		t.Fatalf("options = %+v", got)
	}
	if m.mux.phase != muxForm || !strings.Contains(screen(m), "the source is down") {
		t.Fatalf("the error is not shown:\n%s", screen(m))
	}
	for _, size := range [][2]int{{36, 60}, {36, 14}, {60, 20}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for range m.mux.fields() {
			keys(m, "down")
			assertFits(t, m.View(), size[0], size[1], "mux form")
			if !strings.Contains(screen(m), "› ") {
				t.Fatalf("focused row out of view at %v:\n%s", size, screen(m))
			}
		}
	}
}

func TestMuxWindowAsksForWhatIsMissing(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	m := muxTestModel(t, 80, 40)
	m.muxPrepare = func(context.Context, mux.Options) (*mux.Plan, error) { return nil, errors.New("stopped here") }
	expect := func(f muxField) {
		t.Helper()
		if cmd := m.checkMux(); cmd != nil || m.mux.focus != f || m.mux.phase != muxForm || !m.statusIsErr {
			t.Fatalf("focus = %d, want %d (%s)", m.mux.focus, f, m.statusMsg)
		}
	}
	m.openMux(ModalNone, nil, false)
	expect(mfVideo)
	m.addMuxSource(muxVideo, []string{"remote:gdrive:Letra F/Frieren.tar.enc"})
	expect(mfAudio)
	m.addMuxSource(muxAudio, []string{"nyaa:1"})
	m.mux.in[mfAudioDelay].SetValue("-")
	expect(mfAudioDelay)
	m.mux.in[mfAudioDelay].SetValue("")
	expect(mfSourcePass)
	m.mux.in[mfSourcePass].SetValue("source")
	m.mux.stream = true
	expect(mfRemote)
	m.mux.in[mfRemote].SetValue("gdrive:Animes")
	expect(mfUploadPass)
	m.mux.in[mfUploadPass].SetValue("upload")
	req, ok := m.readMuxForm()
	if !ok || req.opts.Resolve.Password != "source" || req.upload.Password != "upload" || req.upload.RemoteDir != "gdrive:Animes" {
		t.Fatalf("request = %+v, %v", req, ok)
	}
	assertFits(t, m.View(), 80, 40, "upload form")
}

// Only containers are "remote:" targets; other remote files are plain paths.
func TestMuxWindowFromRemoteTab(t *testing.T) {
	m := muxTestModel(t, 60, 40)
	m.tab = TabRemote
	m.remoteVis = []archive.RemoteEntry{
		{Name: "Frieren.tar.enc", RemotePath: "gdrive:Letra F/Frieren.tar.enc", IsArchive: true},
		{Name: "Dub", RemotePath: "gdrive:Letra F/Dub", IsDir: true},
	}
	for i, want := range []string{"remote:gdrive:Letra F/Frieren.tar.enc", "gdrive:Letra F/Dub"} {
		m.remoteCur = i
		keys(m, "M")
		if !slices.Equal(m.mux.hand, []string{want}) {
			t.Errorf("hand = %q, want %q", m.mux.hand, want)
		}
		keys(m, "esc")
	}
}

// Files picked inside a torrent go in together, and Esc goes back to them.
func TestMuxWindowFromPeek(t *testing.T) {
	m := muxTestModel(t, 36, 60)
	m.peekOf, m.nyaaPeekSource, m.peekName = peekTorrent, "77", "[Dub] Frieren"
	m.peekIndex = &archive.ArchiveIndex{Entries: []crypto.TarEntryMeta{{Path: "ep01.mkv", Size: 1}, {Path: "ep02.mkv", Size: 1}, {Path: "ep03.mkv", Size: 1}}}
	m.rebuildPeekRows()
	m.modal = ModalRemotePeek
	keys(m, " ", "down", " ", "M")
	if !slices.Equal(m.mux.hand, []string{"nyaa:77|ep01.mkv", "nyaa:77|ep02.mkv"}) {
		t.Fatalf("hand = %q", m.mux.hand)
	}
	keys(m, "enter", "esc")
	if m.modal != ModalRemotePeek || len(m.peekSelected) != 0 || len(m.mux.src[muxVideo]) != 2 {
		t.Fatalf("modal %d, marks %v, video %q", m.modal, m.peekSelected, m.mux.src[muxVideo])
	}
	keys(m, "M") // nothing marked: the file in focus
	if !slices.Equal(m.mux.hand, []string{"nyaa:77|ep02.mkv"}) {
		t.Fatalf("hand = %q", m.mux.hand)
	}
}

// muxFixture writes a folder of three episodes, the last without a subtitle.
func muxFixture(t *testing.T) (videos, subs string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	dir := t.TempDir()
	videos, subs = filepath.Join(dir, "Frieren"), filepath.Join(dir, "Subtitles")
	for _, d := range []string{videos, subs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	first := filepath.Join(videos, "Frieren - 01.mkv")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-metadata:s:a:0", "language=jpn", first).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		filepath.Join(videos, "Frieren - 02.mkv"):   data,
		filepath.Join(videos, "Frieren - 03.mkv"):   data,
		filepath.Join(subs, "Frieren - 01.por.srt"): []byte("1\n00:00:00,100 --> 00:00:00,900\none\n\n"),
		filepath.Join(subs, "Frieren - 02.por.srt"): []byte("1\n00:00:00,100 --> 00:00:00,900\ntwo\n\n"),
	} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return videos, subs
}

func checked(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	msg, ok := next[msgMuxChecked](runCmd(cmd), 2*time.Minute)
	if !ok {
		t.Fatal("no answer from the check")
	}
	m.Update(msg)
}

func waitJob(t *testing.T, m *Model, j *TransferJob) transfer.Snapshot {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		m.jobsMu.Lock()
		done := j.Done
		m.jobsMu.Unlock()
		if done {
			return j.Tracker.Snapshot()
		}
	}
	t.Fatalf("job still running: %+v", j.Tracker.Snapshot())
	return transfer.Snapshot{}
}

func assertEmptyDir(t *testing.T, dir, what string) {
	t.Helper()
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("%s: %v left (%v)", what, left, err)
	}
}

func TestMuxWindowReviewsAndMerges(t *testing.T) {
	videos, subs := muxFixture(t)
	m := muxTestModel(t, 36, 50)
	prepared := 0
	m.muxPrepare = func(ctx context.Context, opts mux.Options) (*mux.Plan, error) {
		prepared++
		return mux.Prepare(ctx, opts)
	}
	gather := func() {
		m.openMux(ModalNone, nil, false)
		m.addMuxSource(muxVideo, []string{"local:" + videos})
		m.addMuxSource(muxSubs, []string{"local:" + subs})
		checked(t, m, m.checkMux())
		if m.mux.phase != muxReview {
			t.Fatalf("no pairs to review: %s", m.mux.err)
		}
	}
	gather()
	view := screen(m)
	for _, want := range []string{"2 of 2 episodes", "Frieren/Frieren - 01.mkv", "subtitle por", "● E02 · Frieren - 02.mkv", "Without a match, left out (1):", "– E03 · Frieren - 03"} {
		if !strings.Contains(view, want) {
			t.Errorf("review lacks %q:\n%s", want, view)
		}
	}
	for _, size := range [][2]int{{36, 50}, {36, 14}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for i := range m.mux.review.rows {
			m.mux.cur = i
			assertFits(t, m.View(), size[0], size[1], "mux review")
			if !strings.Contains(screen(m), "┃ ") {
				t.Fatalf("row %d out of view at %v:\n%s", i, size, screen(m))
			}
		}
	}

	// A language no episode has: nothing to merge, and that is said.
	keys(m, "esc")
	m.mux.in[mfAudioLang].SetValue("por")
	checked(t, m, m.checkMux())
	if view := screen(m); !strings.Contains(view, "No match can be merged") || !strings.Contains(view, "has no audio in por") || strings.Contains(view, "Merge ·") {
		t.Fatalf("hopeless review:\n%s", view)
	}
	if keys(m, "enter"); len(m.jobs) != 0 {
		t.Fatal("merged anyway")
	}
	keys(m, "esc")
	m.mux.in[mfAudioLang].SetValue("")
	checked(t, m, m.checkMux())
	prepared = 1

	// Only the destination changes: the plan is not made again.
	dest := t.TempDir()
	keys(m, "esc")
	m.mux.in[mfDest].SetValue(dest)
	checked(t, m, m.checkMux())
	if prepared != 1 || m.mux.phase != muxReview || m.mux.review.target != dest {
		t.Fatalf("prepared %d time(s), phase %d, target %q", prepared, m.mux.phase, m.mux.review.target)
	}

	// It doesn't start if they don't fit there.
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	look := func(room func(string) transfer.Room) string {
		transfer.RoomAt = room
		m.room = roomState{}
		seeRoom(t, m)
		return flat(m)
	}
	if v := look(func(string) transfer.Room { return transfer.Room{Bytes: 1 << 10} }); !strings.Contains(v, "it doesn't fit: the merge takes about") || !strings.Contains(v, ", and there are 1.0 KiB free") {
		t.Errorf("without room:\n%s", screen(m))
	}
	if keys(m, "enter"); len(m.jobs) != 0 || m.modal != ModalMux {
		t.Fatal("merged without room")
	}
	look(old)
	if _, warn, err := m.muxSpace(); warn != "" || err != nil {
		t.Errorf("with room again: %q, %v", warn, err)
	}
	if v := look(func(string) transfer.Room { return transfer.Room{Bytes: 3 << 30} }); !strings.Contains(v, "✓ It fits: it takes about ") || !strings.Contains(v, " and there is room for 3.0 GiB") {
		t.Errorf("with room:\n%s", screen(m))
	}
	if v := look(func(string) transfer.Room { return transfer.Room{Bytes: -1} }); strings.Contains(v, "✓ It fits") || !strings.Contains(v, "? Unknown free space: it takes about ") {
		t.Errorf("without knowing:\n%s", screen(m))
	}

	// Leave episode 1 out and merge.
	keys(m, "g", " ")
	if !strings.Contains(screen(m), "1 of 2 episodes") {
		t.Fatalf("Space did not leave the episode out:\n%s", screen(m))
	}
	keys(m, "enter")
	if m.tab != TabTransfers || m.modal != ModalNone || !m.mux.empty() || len(m.jobs) != 1 {
		t.Fatalf("not started: tab %d, modal %d, %d job(s)", m.tab, m.modal, len(m.jobs))
	}
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || snap.DoneFiles != 1 {
		t.Fatalf("job = %+v", snap)
	}
	files, _ := filepath.Glob(filepath.Join(dest, "Frieren", "*"))
	if !slices.Equal(files, []string{filepath.Join(dest, "Frieren", "Frieren - 02.mkv")}) {
		t.Fatalf("saved %q", files)
	}
	assertEmptyDir(t, m.settings.TempDir, "after the merge")

	// The last sources come back with r, and what is done is announced.
	keys(m, "M", "r")
	m.mux.in[mfDest].SetValue(dest)
	checked(t, m, m.checkMux())
	if got := m.mux.review.rows; len(got) != 3 || got[0].exists || !got[1].exists || !strings.Contains(screen(m), "exists already") {
		t.Fatalf("rows = %+v\n%s", got, screen(m))
	}
	keys(m, "enter")
	if snap := waitJob(t, m, m.jobs[0]); snap.Message != "1 episode(s) merged, 1 already there" {
		t.Fatalf("job = %+v", snap)
	}

	// Upload, over a container that is already there.
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	remote := t.TempDir()
	m.settings.DefaultRemote, m.settings.DefaultPassword = remote, "pw"
	m.mux.stream = true
	target := filepath.Join(remote, "Letra F", "Frieren.tar.enc")
	upload := func(leaveOut int, warning string) transfer.Snapshot {
		t.Helper()
		gather()
		if m.mux.review.target != target || !strings.Contains(strings.Join(m.mux.review.warnings, " "), warning) || warning == "" && len(m.mux.review.warnings) > 0 {
			t.Fatalf("target %q, warnings %q, want %q", m.mux.review.target, m.mux.review.warnings, warning)
		}
		assertFits(t, m.View(), 120, 35, "upload review")
		if leaveOut >= 0 {
			m.mux.cur = leaveOut
			keys(m, " ")
		}
		n := len(m.jobs)
		keys(m, "enter")
		if m.modal == ModalConfirm {
			if len(m.jobs) != n || !strings.Contains(screen(m), "2 file(s) are only in the container") {
				t.Fatalf("confirmation:\n%s", screen(m))
			}
			keys(m, "y")
		}
		snap := waitJob(t, m, m.jobs[0])
		if len(m.jobs) != n+1 || snap.Stage != transfer.StageDone {
			t.Fatalf("job = %+v", snap)
		}
		return snap
	}
	parts := func(want ...string) {
		t.Helper()
		files, _ := filepath.Glob(filepath.Join(remote, "Letra F", "*"))
		for i, f := range files {
			files[i] = filepath.Base(f)
		}
		if !slices.Equal(files, want) {
			t.Fatalf("remote has %q, want %q", files, want)
		}
	}
	upload(1, "")
	parts("Frieren.tar.enc")
	if snap := upload(-1, "what is missing will be added: "+target); snap.Message != "1 file(s) added to Frieren.tar.enc; 1 already there" {
		t.Errorf("job says %q", snap.Message)
	}
	parts("Frieren.part2.tar.enc", "Frieren.tar.enc")
	if gather(); !m.mux.review.rows[0].exists || !m.mux.review.rows[1].exists {
		t.Errorf("rows = %+v", m.mux.review.rows)
	}
	keys(m, "esc", "esc")
	m.mux.ifExists = archive.IfExistsSkip
	upload(-1, "nothing will be sent: "+target)
	parts("Frieren.part2.tar.enc", "Frieren.tar.enc")
	// Episodes 1 and 2 are only there once these sources are renamed away.
	for _, n := range []string{"01", "02"} {
		if err := os.Rename(filepath.Join(videos, "Frieren - "+n+".mkv"), filepath.Join(videos, "Frieren - "+n+" v2.mkv")); err != nil {
			t.Fatal(err)
		}
	}
	m.mux.ifExists = archive.IfExistsReplace
	upload(-1, "will be replaced: "+target)
	parts("Frieren.tar.enc")
	assertEmptyDir(t, m.settings.TempDir, "after the uploads")
}

// Several sources for one role, each with its delay, and tracks picked out of
// them for every episode at once.
func TestMuxWindowSeveralSourcesAndTracks(t *testing.T) {
	videos, subs := muxFixture(t)
	more := filepath.Join(filepath.Dir(subs), "Fansub")
	if err := os.MkdirAll(more, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"[Fan] Frieren - 01.por.srt", "[Fan] Frieren - 02.por.srt", "[Fan] Frieren - 01.eng.srt", "[Fan] Frieren - 02.eng.srt"} {
		if err := os.WriteFile(filepath.Join(more, name), []byte("1\n00:00:00,100 --> 00:00:00,900\nné\n\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := muxTestModel(t, 36, 60)
	prepared := 0
	m.muxPrepare = func(ctx context.Context, opts mux.Options) (*mux.Plan, error) {
		prepared++
		return mux.Prepare(ctx, opts)
	}
	m.openMux(ModalNone, []string{"local:" + videos}, false)
	keys(m, "v")
	m.openMux(ModalNone, []string{"local:" + subs}, false)
	keys(m, "l", "esc")
	m.openMux(ModalNone, []string{"local:" + more}, false)
	m.mux.setFocus(mfCheck) // the shortcuts work away from the sources too
	keys(m, "l")
	if len(m.mux.src[muxSubs]) != 2 || !strings.Contains(screen(m), "1. [Local]") || !strings.Contains(screen(m), "2. [Local]") || !strings.Contains(screen(m), "Delays (ms): auto") {
		t.Fatalf("subs = %q\n%s", m.mux.src[muxSubs], screen(m))
	}
	assertFits(t, m.View(), 36, 60, "two sources")

	m.mux.setFocus(mfSubsDelay)
	keys(m, strings.Split("0,100,5", "")...)
	if cmd := m.checkMux(); cmd != nil || m.mux.focus != mfSubsDelay || m.mux.err != "Use 1 delay, or 2 (1 per source)" {
		t.Fatalf("three delays for two sources were taken:\n%s", screen(m))
	}
	keys(m, "backspace", "backspace")
	checked(t, m, m.checkMux())
	if view := screen(m); m.mux.phase != muxReview || !strings.Contains(view, "2 of 2 episodes") || !strings.Contains(view, "↵ Merge · ? More") {
		t.Fatalf("no pairs: %s\n%s", m.mux.err, view)
	}

	if got := keysOf(m.windowKeys()); !slices.Equal(got, []string{"enter", " ", "a", "t", "m"}) {
		t.Fatalf("keys of the matches: %q", got)
	}

	on := func() (out []string) {
		for _, r := range m.mux.review.trackRows() {
			if r.On {
				s := r.Lang
				if r.Default {
					s += "*"
				}
				out = append(out, s)
			}
		}
		return out
	}
	if got := on(); !slices.Equal(got, []string{"jpn", "por*", "eng", "por"}) {
		t.Fatalf("tracks = %q", got)
	}
	keys(m, " ", "t") // the first episode stays out while tracks are picked
	for _, size := range [][2]int{{36, 60}, {36, 14}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		keys(m, "g")
		for range m.mux.review.trackRows() {
			assertFits(t, m.View(), size[0], size[1], "track list")
			if !strings.Contains(screen(m), "┃ ") {
				t.Fatalf("focused track out of view at %v:\n%s", size, screen(m))
			}
			keys(m, "down")
		}
	}
	keys(m, "g", "down", " ", "down", " ", "down", "d") // only the fansub's Portuguese
	if got := on(); !slices.Equal(got, []string{"jpn", "por*"}) || !m.mux.review.rows[0].off || m.mux.review.rows[1].off {
		t.Fatalf("tracks = %q\n%s", got, screen(m))
	}
	keys(m, "esc")
	if view := screen(m); m.mux.phase != muxReview || !strings.Contains(view, "1 of 2 episodes") {
		t.Fatalf("Esc left the pairs:\n%s", view)
	}

	// The picks outlive a new delay, and a plan that had to be let go.
	keys(m, "esc")
	m.mux.in[mfSubsDelay].SetValue("200")
	checked(t, m, m.checkMux())
	if got := on(); prepared != 1 || !slices.Equal(got, []string{"jpn", "por*"}) {
		t.Fatalf("prepared %d time(s), tracks = %q", prepared, got)
	}
	keys(m, "esc", "esc", "M")
	checked(t, m, m.checkMux())
	if got := on(); prepared != 2 || !slices.Equal(got, []string{"jpn", "por*"}) {
		t.Fatalf("prepared %d time(s), tracks = %q", prepared, got)
	}
	keys(m, "enter")
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || snap.DoneFiles != 2 {
		t.Fatalf("job = %+v", snap)
	}
	out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", filepath.Join(m.settings.DownloadDir, "Frieren", "Frieren - 02.mkv"), "-map", "0:s", "-f", "srt", "-").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "né") || !strings.Contains(string(out), "00:00:00,300") {
		t.Fatalf("subtitle = %s, %v", out, err)
	}

	// x takes the last source back, one at a time.
	keys(m, "M", "r")
	m.mux.setFocus(mfSubs)
	keys(m, "x")
	if !slices.Equal(m.mux.src[muxSubs], []string{"local:" + subs}) {
		t.Fatalf("subs = %q", m.mux.src[muxSubs])
	}
}

// Plans hold torrents and temporary files: every way out must close them.
func TestMuxPlansAreReleased(t *testing.T) {
	videos, subs := muxFixture(t)
	m := muxTestModel(t, 80, 30)
	temp := m.settings.TempDir
	begin := func() tea.Cmd {
		m.openMux(ModalNone, nil, false)
		m.addMuxSource(muxVideo, []string{"local:" + videos})
		m.addMuxSource(muxSubs, []string{"local:" + subs})
		return m.checkMux()
	}
	released := func(what string) {
		t.Helper()
		done := make(chan struct{})
		go func() { m.muxWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: plan still open", what)
		}
		assertEmptyDir(t, temp, what)
	}

	// Hidden while it is checked, then left from the form.
	cmd := begin()
	keys(m, "esc")
	if m.modal != ModalNone || m.mux.phase != muxChecking {
		t.Fatalf("Esc stopped the check (phase %d)", m.mux.phase)
	}
	checked(t, m, cmd)
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "2 episodes") {
		t.Fatalf("hidden check: modal %d, %q", m.modal, m.statusMsg)
	}
	keys(m, "M")
	if m.modal != ModalMux || m.mux.phase != muxReview || m.mux.hold == nil {
		t.Fatalf("M does not show the pairs: phase %d", m.mux.phase)
	}
	keys(m, "esc", "esc")
	released("left from the form")

	// Cancelled while it is checked.
	cmd = begin()
	keys(m, "x")
	if m.mux.phase != muxForm {
		t.Fatalf("x did not cancel (phase %d)", m.mux.phase)
	}
	checked(t, m, cmd)
	if m.mux.phase != muxForm || m.mux.hold != nil {
		t.Fatalf("a cancelled check came back: phase %d", m.mux.phase)
	}
	released("cancelled check")

	// Taken off the queue before its turn.
	block := make(chan struct{})
	m.enqueueJob("download", "before", func(context.Context, *TransferJob) { <-block })
	checked(t, m, begin())
	keys(m, "enter")
	queued := m.jobs[0]
	if queued.Kind != "mux" {
		t.Fatalf("job = %+v", queued)
	}
	keys(m, "x")
	if m.modal == ModalConfirm {
		keys(m, "S")
	}
	released("queued job cancelled")
	close(block)
	waitJob(t, m, queued)

	// Quitting with pairs on screen.
	checked(t, m, begin())
	m.shutdown(5 * time.Second)
	released("quit")
}

// With a preset, only the sources are left to choose: nothing but M, Enter
// and Esc from the first item to the merged file.
func TestMuxWindowPreset(t *testing.T) {
	videos, subs := muxFixture(t)
	m := muxTestModel(t, 36, 60)
	open := func(target string) { m.openMux(ModalNone, []string{paths.FormatLocalTarget(target)}, false) }
	saved := func() config.Settings {
		t.Helper()
		s, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	open(videos)
	if m.mux.preset != "" || !strings.Contains(screen(m), "‹ none ›") {
		t.Fatalf("starts with a preset:\n%s", screen(m))
	}
	keys(m, "up", "right")
	if m.mux.preset != "dual" || !strings.Contains(screen(m), "‹ dual ›") || !strings.Contains(screen(m), "the video's jpn") || saved().MuxPreset != "dual" {
		t.Fatalf("→ did not choose the preset:\n%s", screen(m))
	}
	m.mux.setFocus(mfTag)
	keys(m, strings.Split("[Me]", "")...)
	if !strings.Contains(screen(m), "Tag in the name: [Me]") {
		t.Errorf("no tag:\n%s", screen(m))
	}
	m.mux.setFocus(mfVideo)
	keys(m, "enter")
	if m.mux.focus != mfAudio || !strings.Contains(screen(m), "Audio and subtitles") {
		t.Fatalf("focus %d after the video:\n%s", m.mux.focus, screen(m))
	}
	keys(m, "esc")
	open(subs)
	keys(m, "enter")
	if want := []string{paths.FormatLocalTarget(subs)}; m.mux.focus != mfCheck || !slices.Equal(m.mux.src[muxAudio], want) || !slices.Equal(m.mux.src[muxSubs], want) {
		t.Fatalf("focus %d, sources %q", m.mux.focus, m.mux.src)
	}
	for _, f := range m.mux.fields() {
		if f == mfAudioLang || f == mfSubsKeep || f == mfJoint {
			t.Errorf("row %d is there with the preset closed", f)
		}
	}
	// This source has subtitles only: the video keeps its Japanese audio.
	checked(t, m, keys(m, "enter"))
	if m.mux.phase != muxReview || len(m.mux.review.chosen()) != 2 {
		t.Fatalf("phase %d, %d episode(s): %s\n%s", m.mux.phase, len(m.mux.review.chosen()), m.mux.err, screen(m))
	}
	if got, want := m.mux.review.chosen()[0].Tracks(), "video H.264 36p · audio jpn FLAC (of the video) · subtitle por SRT"; got != want {
		t.Errorf("tracks = %q, want %q", got, want)
	}
	// That there is no dub is said once, and is nothing to look into.
	if view := flat(m); strings.Count(view, "no audio in por to add: the video's own stays") != 1 || strings.Contains(view, "⚠") || strings.Contains(view, "has no audio") {
		t.Errorf("without a dub:\n%s", screen(m))
	}
	if m.mux.review.rows[0].name != "Frieren/[Me] Frieren - 01.mkv" {
		t.Errorf("the review does not show the new name:\n%s", screen(m))
	}
	// Another tag does not take another check of the sources.
	keys(m, "esc")
	m.mux.in[mfTag].SetValue("Zoë")
	checked(t, m, m.checkMux())
	if m.mux.review.rows[0].name != "Frieren/[Zoë] Frieren - 01.mkv" {
		t.Errorf("after changing the tag:\n%s", screen(m))
	}
	keys(m, "enter")
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || snap.DoneFiles != 2 || snap.Files[0].Name != "Frieren/[Zoë] Frieren - 01.mkv" {
		t.Fatalf("job = %+v", snap)
	}
	if saved().MuxTag != "Zoë" {
		t.Errorf("tag remembered: %q", saved().MuxTag)
	}

	// The next merge starts with it too, whatever this one had changed.
	m.mux.in[mfAudioDefault].SetValue("eng")
	open(videos)
	if m.mux.preset != "dual" || m.mux.in[mfAudioDefault].Value() != "jpn" || m.mux.focus != mfVideo || strings.Contains(screen(m), "dual*") || m.mux.in[mfTag].Value() != "Zoë" {
		t.Fatalf("second merge:\n%s", screen(m))
	}

	// Adjusted, it can be saved under another name, or in its place.
	keys(m, "up", " ", "down", "down", "down")
	if m.mux.focus != mfAudioLang {
		t.Fatalf("Space did not open the preset: focus %d\n%s", m.mux.focus, screen(m))
	}
	m.mux.in[mfAudioLang].SetValue("por, eng")
	if !strings.Contains(screen(m), "‹ dual* ›") {
		t.Errorf("not marked as changed:\n%s", screen(m))
	}
	sizes := [][2]int{{36, 60}, {36, 14}, {60, 20}, {120, 35}}
	fits := func(what string) {
		t.Helper()
		for _, size := range sizes {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			for range m.mux.fields() {
				keys(m, "down")
				assertFits(t, m.View(), size[0], size[1], what)
				if !strings.Contains(screen(m), "› ") {
					t.Fatalf("%s: focused row out of view at %v:\n%s", what, size, screen(m))
				}
			}
		}
	}
	fits("open preset")
	m.mux.setFocus(mfPreset)
	keys(m, "s")
	m.mux.nameIn.SetValue("")
	keys(m, strings.Split("mine", "")...)
	for _, size := range sizes {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		assertFits(t, m.View(), size[0], size[1], "naming a preset")
		if !strings.Contains(screen(m), "Save as: mine") {
			t.Errorf("the name being typed is not shown at %v:\n%s", size, screen(m))
		}
	}
	keys(m, "enter")
	fits("closed preset")
	if p, ok := saved().FindMuxPreset("mine"); !ok || !slices.Equal(p.Audio.Langs, []string{"por", "eng"}) || !p.SameSource || saved().MuxPreset != "mine" || m.mux.details {
		t.Fatalf("saved %+v, %v, last used %q", p, ok, saved().MuxPreset)
	}
	if again := NewModel(context.Background()); again.settings.MuxPreset != "mine" {
		t.Error("not remembered by the next run")
	}

	// ← and → go around; x deletes only what was saved.
	m.mux.setFocus(mfPreset)
	keys(m, "right")
	if m.mux.preset != "" || m.mux.joint || m.mux.keep[muxAudio] || m.mux.in[mfAudioLang].Value() != "" || saved().MuxPreset != "" {
		t.Errorf("without a preset: %+v", m.mux.rules())
	}
	keys(m, "left", "x")
	if _, ok := saved().FindMuxPreset("mine"); ok || m.mux.preset != "" {
		t.Error("x did not delete the preset")
	}
	keys(m, "right", "x")
	if m.mux.preset != "dual" || !m.statusIsErr {
		t.Errorf("x on the one that comes with the program: preset %q", m.mux.preset)
	}
}

// One source for both kinds of tracks goes in and out of both at once.
func TestMuxWindowJointSource(t *testing.T) {
	m := muxTestModel(t, 80, 40)
	var got mux.Options
	m.muxPrepare = func(_ context.Context, opts mux.Options) (*mux.Plan, error) {
		got = opts
		return nil, errors.New("stopped here")
	}
	m.openMux(ModalNone, []string{"nyaa:2"}, false)
	m.addMuxSource(muxVideo, []string{"nyaa:1"})
	m.addMuxSource(muxAudio, []string{"nyaa:3"})
	m.addMuxSource(muxSubs, []string{"nyaa:4"})
	m.mux.in[mfSubsDelay].SetValue("-500")
	m.mux.setFocus(mfJoint)
	keys(m, " ")
	if want := []string{"nyaa:3", "nyaa:4"}; !slices.Equal(m.mux.src[muxAudio], want) || !slices.Equal(m.mux.src[muxSubs], want) {
		t.Fatalf("joined: %q", m.mux.src)
	}
	if fields := m.mux.fields(); slices.Contains(fields, mfSubs) || slices.Contains(fields, mfSubsDelay) {
		t.Error("the subtitles still have rows of their own")
	}
	keys(m, "l") // the item at hand, to both
	if m.mux.focus != mfCheck || len(m.mux.src[muxAudio]) != 3 || len(m.mux.src[muxSubs]) != 3 {
		t.Fatalf("focus %d, sources %q", m.mux.focus, m.mux.src)
	}
	m.mux.setFocus(mfAudio)
	keys(m, "enter", "x") // Enter takes out the one at hand, x the last one
	if want := []string{"nyaa:3"}; !slices.Equal(m.mux.src[muxAudio], want) || !slices.Equal(m.mux.src[muxSubs], want) {
		t.Fatalf("after taking out: %q", m.mux.src)
	}
	checked(t, m, m.checkMux())
	for _, s := range []mux.TrackSource{got.Audio, got.Subs} {
		if !slices.Equal(s.Targets, []string{"nyaa:3"}) || !slices.Equal(s.Delays, []time.Duration{-500 * time.Millisecond}) || !s.Optional {
			t.Errorf("source = %+v", s)
		}
	}
}

// Sources out of step with the video are put in step by their audio, also those
// cut differently. An episode that can't be starts unmarked, with the reason.
func TestMuxReviewMeasuresTheSync(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	dir := t.TempDir()
	videos, dubs := filepath.Join(dir, "BD"), filepath.Join(dir, "TV")
	long := 80
	release := func(p, filter string) {
		soundtrack := fmt.Sprintf("anoisesrc=d=%d:c=pink:r=8000:a=0.5:s=7,volume='0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))':eval=frame", long)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=64x36:r=5:d=%d", long), "-f", "lavfi", "-i", soundtrack,
			"-filter_complex", "[1:a]"+filter+"[a]", "-map", "0:v", "-map", "[a]", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac",
			"-metadata:s:a:0", "language=jpn", p).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v\n%s", err, out)
		}
	}
	release(filepath.Join(videos, "Show - 01.mkv"), "anull")
	release(filepath.Join(videos, "Show - 02.mkv"), "anull")
	release(filepath.Join(dubs, "Dub - 01.mkv"), "atrim=0.75,asetpts=PTS-STARTPTS")
	release(filepath.Join(dubs, "Dub - 02.mkv"), "atrim=0:40,asetpts=PTS-STARTPTS[x];[1:a]atrim=42,asetpts=PTS-STARTPTS[y];[x][y]concat=n=2:v=0:a=1")

	long = 420 // room for so many cuts that it isn't taken for the same episode
	release(filepath.Join(videos, "Show - 03.mkv"), "anull")
	var pieces, names strings.Builder
	for i := range 14 {
		fmt.Fprintf(&pieces, "atrim=%d:%g,asetpts=PTS-STARTPTS[p%d];[1:a]", i*30, float64(i)*30+29.5, i)
		fmt.Fprintf(&names, "[p%d]", i)
	}
	release(filepath.Join(dubs, "Dub - 03.mkv"), strings.TrimSuffix(pieces.String(), "[1:a]")+names.String()+"concat=n=14:v=0:a=1")

	m := muxTestModel(t, 42, 60)
	m.openMux(ModalNone, []string{"local:" + videos}, false)
	keys(m, "v")
	m.openMux(ModalNone, []string{"local:" + dubs}, false)
	keys(m, "a")
	m.mux.setFocus(mfAudioDelay)
	if view := screen(m); !strings.Contains(view, "Delay (ms): auto") || !strings.Contains(view, "Empty: measured by the audio") {
		t.Fatalf("the delay field doesn't say it is measured:\n%s", view)
	}
	// What is cut differently is left out also when that is found out later.
	dub := filepath.Join(dubs, "Dub - 03.mkv")
	late, err := os.ReadFile(dub)
	if err == nil {
		err = os.WriteFile(dub, []byte("not yet"), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	checked(t, m, m.checkMux())
	if r := m.mux.review.rows; len(r) != 3 || !r[2].missed || r[2].off {
		t.Fatalf("rows before all is there: %+v", r)
	}
	if err := os.WriteFile(dub, late, 0o600); err != nil {
		t.Fatal(err)
	}
	checked(t, m, keys(m, "r"))
	v := &m.mux.review
	if m.mux.phase != muxReview || len(v.rows) != 3 {
		t.Fatalf("no review: %s\n%s", m.mux.err, screen(m))
	}
	one, two, three := v.rows[0], v.rows[1], v.rows[2]
	if one.off || one.sync != "+0.75 s" || two.off || two.sync != "same as the video, +2.00 s from 00:42 on" || !strings.Contains(strings.Join(two.aside, " "), "at 00:40 it lacks 2.0 s") || len(two.notes) > 0 {
		t.Fatalf("rows: %+v\n%+v", one, two)
	}
	if !three.off || !strings.Contains(strings.Join(three.notes, " "), "they were cut differently") {
		t.Fatalf("row 3: %+v", three)
	}
	if view := screen(m); !strings.Contains(view, "≈ sync by the audio: +0.75 s") || !strings.Contains(view, "2 of 3 episodes") {
		t.Errorf("review:\n%s", view)
	}
	keys(m, "down")
	if view := strings.Join(strings.Fields(strings.NewReplacer("│", " ", "┃", " ").Replace(screen(m))), " "); !strings.Contains(view, "+2.00 s from 00:42 on") || !strings.Contains(view, "the video's own audio plays where the source has nothing") {
		t.Errorf("what is done isn't shown:\n%s", view)
	}
	keys(m, "down", " ")
	if len(v.chosen()) != 3 {
		t.Error("the episode that can't be put in step can't be marked")
	}
	if view := flat(m); !strings.Contains(view, "changes between 00:") {
		t.Errorf("the reason isn't shown:\n%s", view)
	}

	// Matched by hand, it is left out again once the check finds that.
	keys(m, "m", "g", "enter", "m", "end", "enter")
	if r := m.mux.review.rows[2]; !r.unread || r.off || r.from[1].String() != "audio: Dub - 03.mkv" {
		t.Fatalf("by hand: %+v", r)
	}
	checked(t, m, keys(m, "enter"))
	if r := m.mux.review.rows; r[2].unread || !r[2].off || r[0].off || r[0].sync != "+0.75 s" {
		t.Errorf("checked by hand: %+v", r)
	}
}

// Merges sent to a container that is there take the place of the older versions
// of their episodes, unless told otherwise; the window tells of which.
func TestMuxWindowTakesThePlaceOfOldEpisodes(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	videos, subs := muxFixture(t)
	inEveryLanguage(t, func(t *testing.T) {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		seasonstest.Serve(t, &seasons.APIURL)
		m := muxTestModel(t, 42, 37)
		m.settings.DefaultRemote, m.settings.DefaultPassword = t.TempDir(), "pw"
		m.mux.stream = true
		id, eps := int64(52991), int64(28)
		m.catAll = []catalog.Entry{{ID: 1, MALID: id, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren", Episodes: &eps}}
		if m.mux.ifExists != archive.IfExistsUpgrade {
			t.Fatalf("merges start with %q", m.mux.ifExists)
		}

		// What was backed up before: two episodes of it, an opening and a film.
		dir := filepath.Join(t.TempDir(), "Frieren")
		old := filepath.Join(dir, "[Old] Frieren (BD 720p) [Portuguese-BR]")
		for p, size := range map[string]int{
			filepath.Join(old, "[Old] Frieren - 01 (BD 720p) [0A1B2C3D].mkv"): 3 << 10,
			filepath.Join(old, "[Old] Frieren - 02 (BD 720p) [4E5F6071].mkv"): 5 << 10,
			filepath.Join(old, "[Old] Frieren - NCOP1.mkv"):                   7 << 10,
			filepath.Join(dir, "Film", "Frieren the Movie.mkv"):               9 << 10,
		} {
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, make([]byte, size), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		plan, err := transfer.BuildLocalPlan([]string{dir})
		if err != nil {
			t.Fatal(err)
		}
		opts := transfer.StreamOptions{RemoteDir: filepath.Join(m.settings.DefaultRemote, "Letra F"), Password: "pw"}
		if _, err := archive.Upload(t.Context(), nil, plan, opts, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
		review := func() {
			m.openMux(ModalNone, nil, false)
			m.addMuxSource(muxVideo, []string{"local:" + videos})
			m.addMuxSource(muxSubs, []string{"local:" + subs})
			checked(t, m, m.checkMux())
			if m.mux.phase != muxReview {
				t.Fatalf("no pairs to review: %s", m.mux.err)
			}
		}

		review()
		if r := m.mux.review.rows; len(r[0].old) != 1 || len(r[1].old) != 1 || !strings.Contains(r[1].old[0].Path, "- 02 ") || len(r[2].old) != 0 {
			t.Fatalf("rows %+v", r)
		}
		says := func(english, portuguese string) {
			t.Helper()
			want := english
			if !inEnglish() {
				want = portuguese
			}
			if v := flat(m); !strings.Contains(v, want) {
				t.Errorf("it lacks %q:\n%s", want, screen(m))
			}
		}
		keys(m, "g")
		says("↻ In place of 2 older versions (8.0 KiB). The rest of the container stays", "↻ No lugar de 2 versões antigas (8.0 KiB). O resto do contêiner fica")
		says("↻ in place of [Old] Frieren - 01 (BD 720p)", "↻ no lugar de [Old] Frieren - 01 (BD 720p)")
		focused := &m.mux.review.rows[m.mux.cur] // as if merged before, when the old one was left there
		focused.exists = true
		says("exists already: only the old version is taken out", "já existe: só a versão antiga é retirada")
		focused.exists = false
		for _, size := range [][2]int{{42, 37}, {42, 21}, {36, 14}, {120, 35}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			for i := range m.mux.review.rows {
				m.mux.cur = i
				assertFits(t, m.View(), size[0], size[1], "review of an upgrade")
				if !strings.Contains(screen(m), "┃ ") {
					t.Fatalf("row %d out of view at %v:\n%s", i, size, screen(m))
				}
			}
		}
		m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
		keys(m, "g", " ") // only what is merged takes a place
		says("↻ In place of 1 older version (5.0 KiB)", "↻ No lugar de 1 versão antiga (5.0 KiB)")
		keys(m, "enter")
		if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || len(snap.Warnings) > 0 {
			t.Fatalf("job = %+v", snap)
		}
		has := func() (names []string) {
			t.Helper()
			idx, err := archive.Peek(t.Context(), filepath.Join(opts.RemoteDir, "Frieren.tar.enc"), archive.PeekOptions{Password: "pw"})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range idx.Entries {
				if !e.IsDir {
					names = append(names, filepath.Base(e.Path))
				}
			}
			slices.Sort(names)
			return names
		}
		want := []string{"Frieren - 02.mkv", "Frieren the Movie.mkv", "[Old] Frieren - 01 (BD 720p) [0A1B2C3D].mkv", "[Old] Frieren - NCOP1.mkv"}
		if got := has(); !slices.Equal(got, want) {
			t.Errorf("it has %q", got)
		}

		// Beside the old ones, when that is chosen, and only for that merge.
		m.openMux(ModalNone, nil, false)
		m.mux.setFocus(mfIfExists)
		says("If it exists: ‹ upgrade ›", "Se existir: ‹ atualizar ›")
		says("In place of the old episodes", "No lugar dos episódios antigos")
		assertFits(t, m.View(), 42, 37, "if it exists")
		keys(m, "right")
		review()
		if v := flat(m); m.mux.ifExists != archive.IfExistsAdd || strings.Contains(v, "↻") {
			t.Errorf("%q takes the place of something:\n%s", m.mux.ifExists, screen(m))
		}
		keys(m, "enter")
		if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone {
			t.Fatalf("job = %+v", snap)
		}
		if got, all := has(), slices.Insert(want, 0, "Frieren - 01.mkv"); !slices.Equal(got, all) {
			t.Errorf("added to, it has %q", got)
		}
		if m.mux.ifExists != archive.IfExistsUpgrade {
			t.Errorf("the next merge starts with %q", m.mux.ifExists)
		}
	})
}
