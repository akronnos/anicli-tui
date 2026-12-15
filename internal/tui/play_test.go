package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/player"
)

type fakePlayProc struct {
	done   chan struct{}
	killed atomic.Bool
	handed bool
}

func newFakePlayProc() *fakePlayProc { return &fakePlayProc{done: make(chan struct{})} }

func (f *fakePlayProc) Done() <-chan struct{} { return f.done }
func (f *fakePlayProc) Err() error            { return nil }
func (f *fakePlayProc) HandedOff() bool       { return f.handed }
func (f *fakePlayProc) Kill() {
	if f.killed.CompareAndSwap(false, true) {
		close(f.done)
	}
}

type launchCall struct{ url, mime, title string }

// cmdRunner runs a command tree (batches unwrapped) in the background and
// hands out its messages as they arrive; commands that block for good
// (tick chains, session waiters) simply never report.
type cmdRunner struct{ out chan tea.Msg }

func runCmd(cmd tea.Cmd) *cmdRunner {
	r := &cmdRunner{out: make(chan tea.Msg, 64)}
	r.run(cmd)
	return r
}

func (r *cmdRunner) run(c tea.Cmd) {
	if c == nil {
		return
	}
	go func() {
		msg := c()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				r.run(sub)
			}
			return
		}
		if msg != nil {
			select {
			case r.out <- msg:
			default:
			}
		}
	}()
}

// next returns the first message of type T within wait (others are dropped).
func next[T tea.Msg](r *cmdRunner, wait time.Duration) (T, bool) {
	deadline := time.After(wait)
	for {
		select {
		case msg := <-r.out:
			if v, ok := msg.(T); ok {
				return v, true
			}
		case <-deadline:
			var zero T
			return zero, false
		}
	}
}

func readyFrom(t *testing.T, cmd tea.Cmd) msgPlayReady {
	t.Helper()
	r, ok := next[msgPlayReady](runCmd(cmd), 2*time.Second)
	if !ok {
		t.Fatalf("no msgPlayReady produced")
	}
	return r
}

func pressKey(m *Model, r rune) tea.Cmd {
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	return cmd
}

func assertFits(t *testing.T, view string, w, h int, what string) {
	t.Helper()
	lines := strings.Split(ansi.Strip(view), "\n")
	if len(lines) > h {
		t.Fatalf("%s: height overflow at %dx%d: %d lines", what, w, h, len(lines))
	}
	for i, ln := range lines {
		if lw := ansi.StringWidth(ln); lw > w {
			t.Fatalf("%s: line %d is %d cols wide at %dx%d: %q", what, i, lw, w, h, ln)
		}
	}
}

func TestPlayKeyServesSiblingsFromFocusedEpisodeLaunchesAndStops(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 35})
	m.applyListing(&anitsu.DirectoryListing{
		Path: "Animes/Letra F/Frieren",
		Files: []anitsu.FileInfo{
			{Name: "Extras", IsDirectory: true},
			{Name: "Frieren - 02 [1080p].mkv", Size: 2000},
			{Name: "Frieren - 01 [1080p].mkv", Size: 1000},
			{Name: "Frieren - 10 [1080p].mkv", Size: 3000},
			{Name: "leia-me.txt", Size: 10},
			{Name: "cover.jpg", Size: 10},
		},
	})
	for i, f := range m.visFiles {
		if f.Name == "Frieren - 02 [1080p].mkv" {
			m.browserCur = i
		}
	}

	data := map[string][]byte{}
	var gotTargets []string
	var gotSizes map[string]int64
	m.playResolve = func(ctx context.Context, targets []string, opts player.ResolveOptions) (*player.Library, error) {
		gotTargets, gotSizes = targets, opts.KnownSizes
		lib := &player.Library{}
		for i, tg := range targets {
			b := bytes.Repeat([]byte{byte('a' + i)}, int(opts.KnownSizes[tg]))
			data[tg] = b
			name := tg[strings.LastIndex(tg, "/")+1:]
			lib.Items = append(lib.Items, player.Item{
				Name: name, Title: name, Size: int64(len(b)), Badge: "[Anitsu]", Origin: tg,
				OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(b[off:])), nil
				},
			})
		}
		return lib, nil
	}
	m.playLauncher = func(string) (player.Launcher, error) {
		return player.Launcher{Name: "mpv", Path: "/fake/mpv", Playlists: true}, nil
	}
	var calls []launchCall
	var procs []*fakePlayProc
	m.playLaunch = func(_ player.Launcher, u, mime, title string) (playProc, error) {
		calls = append(calls, launchCall{u, mime, title})
		p := newFakePlayProc()
		procs = append(procs, p)
		return p, nil
	}
	var clip bytes.Buffer
	m.clipOut = &clip

	cmd := pressKey(m, 'P')
	if m.modal != ModalPlay || !m.play.loading || cmd == nil {
		t.Fatalf("P must open the play modal and start resolving (modal=%d loading=%v)", m.modal, m.play.loading)
	}
	if !m.isAnimating() {
		t.Fatalf("resolving must animate the spinner")
	}
	assertFits(t, m.View(), 120, 35, "loading modal")

	ready := readyFrom(t, cmd)
	if ready.err != nil || ready.sess == nil {
		t.Fatalf("expected a ready session, got %#v", ready)
	}
	wantTargets := []string{
		"Animes/Letra F/Frieren/Frieren - 01 [1080p].mkv",
		"Animes/Letra F/Frieren/Frieren - 02 [1080p].mkv",
		"Animes/Letra F/Frieren/Frieren - 10 [1080p].mkv",
	}
	if strings.Join(gotTargets, "|") != strings.Join(wantTargets, "|") {
		t.Fatalf("P on an episode must play its video siblings in order, got %q", gotTargets)
	}
	if gotSizes[wantTargets[2]] != 3000 {
		t.Fatalf("listed sizes must be passed to skip probes: %v", gotSizes)
	}

	m.Update(ready)
	if m.play.sess == nil || m.play.loading || m.play.cur != 1 {
		t.Fatalf("session must start at the focused episode: cur=%d loading=%v", m.play.cur, m.play.loading)
	}
	if len(calls) != 1 {
		t.Fatalf("player must launch once the server is ready, got %d launches", len(calls))
	}
	if calls[0].url != m.play.sess.PlaylistURL(1) || calls[0].mime != "audio/x-mpegurl" || !strings.Contains(calls[0].url, "start=2") {
		t.Fatalf("expected the playlist from episode 02, got %+v", calls[0])
	}
	if m.isAnimating() {
		t.Fatalf("a serving session must not keep the fast tick (battery)")
	}

	resp, err := http.Get(m.play.sess.ItemURL(1))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(body, data[wantTargets[1]]) {
		t.Fatalf("served bytes mismatch for the focused episode")
	}

	for _, dim := range [][2]int{{36, 14}, {48, 16}, {36, 60}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		view := m.View()
		assertFits(t, view, dim[0], dim[1], "play modal")
		if !strings.Contains(ansi.Strip(view), "▶") {
			t.Fatalf("play modal must show the ▶ session at %dx%d", dim[0], dim[1])
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 35})

	// Episode switch: o opens only the focused item (no playlist) and
	// closes the player we launched before.
	pressKey(m, 'j')
	if m.play.cur != 2 {
		t.Fatalf("j must move the cursor, cur=%d", m.play.cur)
	}
	pressKey(m, 'o')
	if len(calls) != 2 || calls[1].url != m.play.sess.ItemURL(2) || calls[1].mime != "video/x-matroska" {
		t.Fatalf("o must open only the focused item, got %+v", calls)
	}
	if !procs[0].killed.Load() {
		t.Fatalf("switching episodes must close the previous player")
	}

	// y copies the item URL through OSC 52.
	toast, _ := next[msgToast](runCmd(pressKey(m, 'y')), 2*time.Second)
	if !strings.Contains(toast.text, "copiada") {
		t.Fatalf("expected copy toast, got %#v", toast)
	}
	enc := base64.StdEncoding.EncodeToString([]byte(m.play.sess.ShareItemURL(2)))
	if !strings.Contains(clip.String(), "]52;c;"+enc) {
		t.Fatalf("OSC 52 clipboard sequence missing: %q", clip.String())
	}

	// Esc keeps serving in the background; Transferências shows the session.
	pressKey(m, 'q')
	if m.modal != ModalNone || m.play.sess == nil {
		t.Fatalf("Esc/q must hide the modal and keep serving")
	}
	m.tab = TabTransfers
	m.transfCur = 0
	for _, dim := range [][2]int{{36, 14}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		view := ansi.Strip(m.View())
		assertFits(t, m.View(), dim[0], dim[1], "transfers with play job")
		if !strings.Contains(view, "Play") || !strings.Contains(view, "servidos") {
			t.Fatalf("Transferências must show the live play card at %dx%d:\n%s", dim[0], dim[1], view)
		}
	}
	// Space does not pause a playback job; Enter reopens its window.
	m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	if m.play.sess == nil {
		t.Fatalf("space must not stop the session")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalPlay {
		t.Fatalf("Enter on the play job must reopen the play modal")
	}

	// x stops: server closed, player closed, job finished.
	sess, job := m.play.sess, m.play.job
	pressKey(m, 'x')
	if m.play.job != nil || !job.Done || !procs[1].killed.Load() {
		t.Fatalf("x must stop the session (job done=%v, player killed=%v)", job.Done, procs[1].killed.Load())
	}
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("server still running after x")
	}
	done := make(chan struct{})
	go func() { m.shutdown(2 * time.Second); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("shutdown did not return")
	}
}

func TestPlayAndroidGetsPlaylistAndFallsBackToEpisodeWithoutM3U(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "")
	prevGrace, prevMax := playlistGrace, playlistWatchMax
	playlistGrace, playlistWatchMax = 150*time.Millisecond, 5*time.Second
	t.Cleanup(func() { playlistGrace, playlistWatchMax = prevGrace, prevMax })

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.settings.DefaultPassword = ""
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 28})

	// Encrypted entries need the password before anything starts.
	m.tab = TabLists
	m.listPreview = []string{"remote:gdrive:Backup/Show.tar.enc|Show/Season 1"}
	pressKey(m, 'P')
	if m.modal == ModalPlay || m.play.job != nil {
		t.Fatalf("P without a .tar.enc password must not start a session")
	}
	if !m.statusIsErr || !strings.Contains(m.statusMsg, "Senha") {
		t.Fatalf("expected a password error toast, got %q", m.statusMsg)
	}

	m.playResolve = func(ctx context.Context, targets []string, opts player.ResolveOptions) (*player.Library, error) {
		lib := &player.Library{}
		for _, n := range []string{"a.mkv", "b.mkv", "c.mkv"} {
			lib.Items = append(lib.Items, player.Item{Name: n, Title: n, Size: 1, Origin: n,
				OpenAt: func(context.Context, int64) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("x")), nil }})
		}
		return lib, nil
	}
	m.playLauncher = func(string) (player.Launcher, error) { // shaped like androidLauncher()
		return player.Launcher{Name: "android", Path: "/fake/am", Detach: true, Playlists: true, ItemType: true}, nil
	}
	var calls []launchCall
	var procs []*fakePlayProc
	m.playLaunch = func(_ player.Launcher, u, mime, title string) (playProc, error) {
		calls = append(calls, launchCall{u, mime, title})
		p := newFakePlayProc()
		p.handed = true // am returns at once
		procs = append(procs, p)
		return p, nil
	}
	m.clipOut = io.Discard
	m.tab = TabLists
	m.listPreview = []string{"Animes/Letra S/Show"}
	ready := readyFrom(t, pressKey(m, 'P'))
	_, after := m.Update(ready)
	sess := m.play.sess
	// The intent carries the playlist, typed as the episode's video so it
	// reaches the same video players as a single episode.
	if len(calls) != 1 || calls[0].url != sess.PlaylistURL(0) || calls[0].mime != "video/x-matroska" {
		t.Fatalf("Android must get the playlist announced as video, got %+v", calls)
	}
	run := runCmd(after)
	// The intent hand-off returning is not the end of playback.
	procs[0].Kill()
	if msg, ok := next[msgPlayerExited](run, time.Second); ok {
		m.Update(msg)
	}
	if m.play.sess == nil || m.statusIsErr {
		t.Fatalf("a handed-off player must keep the session serving (toast %q)", m.statusMsg)
	}

	// A player without M3U support fetches the playlist and never asks for
	// an episode: the episode then opens alone.
	resp, err := http.Get(sess.PlaylistURL(0))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	ignored, ok := next[msgPlaylistIgnored](run, 3*time.Second)
	if !ok {
		t.Fatalf("a fetched playlist with no episode request must trigger the fallback")
	}
	m.Update(ignored)
	if len(calls) != 2 || calls[1].url != sess.ItemURL(0) || calls[1].mime != "video/x-matroska" {
		t.Fatalf("fallback must open the episode alone, got %+v", calls)
	}
	if !strings.Contains(m.statusMsg, "playlist") {
		t.Fatalf("fallback must explain itself, toast %q", m.statusMsg)
	}
	// Later launches in this session skip the playlist too.
	m.play.cur = 1
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(calls) != 3 || calls[2].url != sess.ItemURL(1) {
		t.Fatalf("after a fallback Enter must open single episodes, got %+v", calls)
	}

	// Quitting asks first and names the playback (the first q only hides
	// the play modal, like other list modals).
	pressKey(m, 'q')
	if m.modal != ModalNone {
		t.Fatalf("q must hide the play modal first, got modal=%d", m.modal)
	}
	pressKey(m, 'q')
	if m.modal != ModalConfirm || !strings.Contains(strings.Join(m.confirm.lines, " "), "reprodução") {
		t.Fatalf("quit must confirm stopping the playback, got modal=%d lines=%q", m.modal, m.confirm.lines)
	}
	m.cancelAllJobs()
	m.shutdown(2 * time.Second)
}
