package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/atotto/clipboard"
	"github.com/aymanbagabas/go-osc52/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/host"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// jobKindPlay marks the Transfers entry of a playback session.
const jobKindPlay = "play"

// playProc is the part of *player.Process the TUI needs (fakes in tests).
type playProc interface {
	Done() <-chan struct{}
	Err() error
	HandedOff() bool
	Kill()
}

// playState is the live playback session (one at a time: P replaces it).
// Items are served by a tokenized local HTTP server that external players
// open by URL, with seeking and M3U playlists.
type playState struct {
	seq         int
	job         *TransferJob
	label       string
	focus       string
	after       bool
	loading     bool
	err         string
	warnings    []string
	sess        *player.Session
	likes       []alike // what the names of its items have in common
	launcher    player.Launcher
	launcherErr string
	proc        playProc
	procSeq     int
	launchErr   string
	cur         int
	returnModal ModalKind
	launchIdx   int                // item the last launch started from
	single      bool               // the player ignored the playlist: launch items alone
	shareAddrs  []player.ShareAddr // this device's addresses i cycles the shared URLs through (lan bind)
}

// playRequest describes what P should play.
type playRequest struct {
	targets []string
	focus   string           // origin of the item to start from (episode under the cursor)
	after   bool             // start from the item after focus instead (it was watched)
	label   string           // session label ("" = derived from targets)
	sizes   map[string]int64 // sizes already listed by the tab (skips probes)
	ret     ModalKind        // modal to return to on Esc
}

type msgPlayReady struct {
	seq        int
	sess       *player.Session
	warnings   []string
	indexes    map[string]*archive.ArchiveIndex
	shareAddrs []player.ShareAddr
	err        error
}

type msgPlayEnded struct{ seq int }

type msgPlayerExited struct {
	seq, procSeq int
	handedOff    bool
	err          error
}

// msgPlaylistIgnored: the player fetched the playlist but never asked for an
// episode (no M3U support).
type msgPlaylistIgnored struct{ seq, procSeq int }

// How long a playlist launch is watched (overridable in tests).
var (
	playlistGrace    = player.PlaylistGrace
	playlistWatchMax = 3 * time.Minute
)

// startPlay resolves the request into a playback session and opens the
// configured player as soon as the server is ready.
func (m *Model) startPlay(req playRequest) tea.Cmd {
	var targets []string
	for _, t := range req.targets {
		if t = strings.TrimSpace(t); t != "" {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	pass := ""
	if player.NeedsFor(targets).Password {
		if pass = m.effectiveRemotePassword(""); pass == "" {
			m.setToast(i18n.T("The .tar.enc needs its password to be watched: 9 Settings › Default password, ANICLI_PASSWORD, or peek into the container (6 Rem.)"), true)
			return nil
		}
	}
	m.stopPlay()
	m.playSeq++
	label := strings.TrimSpace(req.label)
	if label == "" {
		label = m.playLabel(targets)
	}
	job, jobCtx := m.addJob(jobKindPlay, "▶ "+label)
	m.jobsMu.Lock()
	job.Running, job.uses = true, targets
	m.jobsMu.Unlock()
	job.Tracker.SetStage(transfer.StageScanning, i18n.T("Preparing playback…"))

	resolveLauncher := m.playLauncher
	if resolveLauncher == nil {
		resolveLauncher = player.ResolveLauncher
	}
	launcher, lerr := resolveLauncher(m.settings.PlayerCmd)
	m.play = playState{
		seq:         m.playSeq,
		job:         job,
		label:       label,
		focus:       req.focus,
		after:       req.after,
		loading:     true,
		launcher:    launcher,
		returnModal: req.ret,
	}
	if lerr != nil {
		m.play.launcherErr = lerr.Error()
		m.play.launcher = player.Launcher{Name: "none"}
	}
	m.modal = ModalPlay
	m.modalScroll = 0
	return m.cmdPlayResolve(m.playSeq, jobCtx, job, targets, pass, req.sizes)
}

func (m *Model) playLabel(targets []string) string {
	t := targets[0]
	label := m.nyaaTitleCache[t]
	if label == "" {
		_, label, _ = paths.FormatTargetDisplay(t)
	}
	label = nonEmptyStr(label, t)
	if len(targets) > 1 {
		label += fmt.Sprintf(" +%d", len(targets)-1)
	}
	return label
}

func (m *Model) cmdPlayResolve(seq int, ctx context.Context, job *TransferJob, targets []string, pass string, sizes map[string]int64) tea.Cmd {
	resolve, opts := m.resolver(pass, sizes)
	settings := m.settings
	tracker := job.Tracker
	opts.Tracker = tracker
	opts.OnStatus = func(s string) { tracker.SetStage(transfer.StageScanning, s) }
	lanAddrs := m.lanAddrsFunc()
	store := m.watch
	wg := &m.playWG
	wg.Add(1)
	return func() tea.Msg {
		var mu sync.Mutex
		found := make(map[string]*archive.ArchiveIndex)
		opts.OnIndex = func(t string, idx *archive.ArchiveIndex) {
			mu.Lock()
			found[t] = idx
			mu.Unlock()
		}
		lib, err := resolve(ctx, targets, opts)
		mu.Lock()
		indexes := found
		mu.Unlock()
		if err != nil {
			wg.Done()
			return msgPlayReady{seq: seq, err: err, indexes: indexes}
		}
		var addrs []player.ShareAddr
		shareIP := ""
		if settings.PlayerBind != "" {
			addrs = lanAddrs()
			if a, ok := player.PickShareAddr(addrs, settings.PlayerShareIP, settings.PlayerShareIface); ok {
				shareIP = a.IP
			}
		}
		sess, err := player.Serve(ctx, lib, player.ServeOptions{
			Bind:    settings.PlayerBind,
			Port:    settings.PlayerPort,
			ShareIP: shareIP,
			OnBytes: tracker.AddBytes,
			Watch:   store.Hook,

			CoverSongs: settings.SongCovers,
		})
		if err != nil {
			wg.Done()
			return msgPlayReady{seq: seq, err: err, indexes: indexes}
		}
		go func() {
			<-sess.Done()
			wg.Done()
		}()
		return msgPlayReady{seq: seq, sess: sess, warnings: lib.Warnings, indexes: indexes, shareAddrs: addrs}
	}
}

// resolver is what turns targets into files to play, and with what. pass
// opens containers; sizes are of files already listed.
func (m *Model) resolver(pass string, sizes map[string]int64) (func(context.Context, []string, player.ResolveOptions) (*player.Library, error), player.ResolveOptions) {
	resolve := m.playResolve
	if resolve == nil {
		resolve = player.Resolve
	}
	cache := make(map[string]*archive.ArchiveIndex, len(m.peekCache))
	for k, v := range m.peekCache {
		cache[k] = v
	}
	known := make(map[string]int64, len(sizes)+len(m.remoteEntries))
	for _, re := range m.remoteEntries {
		if re.Size > 0 {
			known[re.RemotePath] = re.Size
		}
	}
	for k, v := range sizes {
		known[k] = v
	}
	ro := transfer.ReencodeOptionsFromSettings(m.settings)
	return resolve, player.ResolveOptions{
		Client:          m.client,
		Password:        pass,
		IndexCache:      cache,
		KnownSizes:      known,
		RcloneBin:       m.settings.RcloneBin,
		RcloneFlags:     m.settings.RcloneFlags,
		NyaaBaseURL:     m.settings.NyaaBaseURL,
		TempDir:         ro.TempDir,
		FallbackTempDir: ro.FallbackTempDir,
	}
}

// keepIndexes remembers what containers were found to have.
func (m *Model) keepIndexes(found map[string]*archive.ArchiveIndex) {
	if len(found) > 0 && m.peekCache == nil {
		m.peekCache = make(map[string]*archive.ArchiveIndex)
	}
	for t, idx := range found {
		if idx != nil {
			m.peekCache[t] = idx
		}
	}
}

func (m *Model) onPlayReady(msg msgPlayReady) tea.Cmd {
	m.keepIndexes(msg.indexes)
	p := &m.play
	if msg.seq != p.seq || p.job == nil {
		if msg.sess != nil {
			msg.sess.Close() // superseded by a newer P or stopped while resolving
		}
		return nil
	}
	p.loading = false
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			m.finishPlayJob(p.job, transfer.StageCancelled, i18n.T("Cancelled##playback"))
			m.play = playState{}
			return nil
		}
		p.err = msg.err.Error()
		m.jobsMu.Lock()
		p.job.Running, p.job.Done = false, true
		m.jobsMu.Unlock()
		p.job.Tracker.SetError(msg.err)
		if m.modal != ModalPlay {
			m.setToast(i18n.F("Playback: %s", p.err), true)
		}
		return nil
	}
	p.sess = msg.sess
	p.warnings = msg.warnings
	if msg.sess.ShareIPSelectable() {
		p.shareAddrs = msg.shareAddrs
	}
	items := msg.sess.Items()
	titles := make([]string, len(items))
	for i, it := range items {
		titles[i] = it.Title
	}
	p.likes = alikePaths(titles)
	first := 0
	if p.focus != "" {
		if i := player.FocusIndex(items, p.focus); i >= 0 {
			first = i
			if p.after && i+1 < len(items) {
				first = i + 1
			} else if p.after {
				m.setToast(i18n.T("That was the last episode of the folder"), false)
			}
		}
	}
	m.focusPlay(first)
	p.job.Tracker.SetStage(transfer.StageStreaming, i18n.F("Serving %s · %s", nItens(len(items)), playScope(msg.sess)))
	cmds := []tea.Cmd{waitPlayEnded(p.seq, msg.sess)}
	if p.launcher.Enabled() {
		cmds = append(cmds, m.launchPlay(p.cur, true))
	} else if m.modal != ModalPlay {
		m.setToast(i18n.T("▶ Server ready: open 8 Transfers (Enter) to copy the URL"), false)
	}
	return tea.Batch(cmds...)
}

func waitPlayEnded(seq int, sess *player.Session) tea.Cmd {
	return func() tea.Msg {
		<-sess.Done()
		return msgPlayEnded{seq: seq}
	}
}

// playStats is the live server summary; narrow drops the word "connections"
// so the bytes served stay visible on 36-column phones.
func playStats(st player.Stats, speed float64, narrow bool) string {
	conns := i18n.F("⇄ %d connections", st.Active)
	switch {
	case narrow:
		conns = fmt.Sprintf("⇄ %d", st.Active)
	case st.Active == 1:
		conns = i18n.T("⇄ 1 connection")
	}
	out := i18n.F("%s · %s served", conns, transfer.FormatBytes(st.BytesServed))
	if st.Active > 0 && speed > 0 {
		out += " · " + transfer.FormatSpeed(speed)
	}
	return out
}

func playScope(sess *player.Session) string {
	if sess != nil && sess.Shared() {
		return i18n.T("local network")
	}
	return i18n.T("this device")
}

// launchPlay opens the player at item idx; with playlist (and a player that
// understands M3U) the following items queue up after it.
func (m *Model) launchPlay(idx int, playlist bool) tea.Cmd {
	p := &m.play
	if p.sess == nil {
		return nil
	}
	items := p.sess.Items()
	if idx < 0 || idx >= len(items) {
		return nil
	}
	if !p.launcher.Enabled() {
		msg := i18n.T("No player is set: y copies the URL (9 Settings › External player)")
		if p.launcherErr != "" {
			msg = "Player: " + p.launcherErr
		}
		m.setToast(msg, true)
		return nil
	}
	if p.proc != nil {
		p.proc.Kill() // switching episodes: close the player opened before
		p.proc = nil
	}
	u, mime, isPlaylist := p.sess.LaunchFor(p.launcher, idx, playlist && !p.single)
	mark := p.sess.Mark()
	launch := m.playLaunch
	if launch == nil {
		launch = func(l player.Launcher, u, mime, title string) (playProc, error) {
			proc, err := l.Launch(u, mime, title, false)
			if err != nil {
				return nil, err
			}
			return proc, nil
		}
	}
	proc, err := launch(p.launcher, u, mime, items[idx].Title)
	if err != nil {
		p.launchErr = err.Error()
		m.setToast(p.launchErr, true)
		return nil
	}
	p.launchErr = ""
	p.proc = proc
	p.procSeq++
	p.launchIdx = idx
	m.setToast(fmt.Sprintf("▶ %s: %s", p.launcher.Label(), items[idx].Title), false)
	seq, procSeq, sess := p.seq, p.procSeq, p.sess
	waitExit := func() tea.Msg {
		<-proc.Done()
		return msgPlayerExited{seq: seq, procSeq: procSeq, handedOff: proc.HandedOff(), err: proc.Err()}
	}
	if !isPlaylist {
		return waitExit
	}
	grace, maxWait := playlistGrace, playlistWatchMax
	return tea.Batch(waitExit, func() tea.Msg {
		if sess.WatchPlaylist(context.Background(), mark, grace, maxWait) {
			return msgPlaylistIgnored{seq: seq, procSeq: procSeq}
		}
		return nil
	})
}

// onPlaylistIgnored opens the episode alone when the player could not read
// the playlist, and keeps launching single items for this session.
func (m *Model) onPlaylistIgnored(msg msgPlaylistIgnored) tea.Cmd {
	p := &m.play
	if msg.seq != p.seq || msg.procSeq != p.procSeq || p.sess == nil {
		return nil
	}
	p.single = true
	cmd := m.launchPlay(p.launchIdx, false)
	if p.launchErr == "" {
		m.setToast(i18n.T("This player doesn't open playlists: opening only the episode (Enter in list ▶ opens the next)"), false)
	}
	return cmd
}

func (m *Model) onPlayerExited(msg msgPlayerExited) {
	p := &m.play
	if msg.seq != p.seq || msg.procSeq != p.procSeq || p.sess == nil {
		return
	}
	p.proc = nil
	switch {
	case msg.err != nil:
		p.launchErr = fmt.Sprintf("%s: %v", p.launcher.Label(), msg.err)
		m.setToast(i18n.F("The player ended with an error (%s): y copies the URL", msg.err), true)
	case !msg.handedOff:
		m.setToast(i18n.T("Player closed · Enter plays again · x ends the server"), false)
	}
}

// stopPlay ends the current session: the server stops (players lose the
// connection), a player we launched is closed and torrent/rclone sources
// are released in the background (shutdown waits for them).
func (m *Model) stopPlay() {
	p := m.play
	if p.job == nil {
		return
	}
	m.play = playState{}
	if p.proc != nil {
		p.proc.Kill()
	}
	stage, msg := transfer.StageDone, i18n.T("Playback ended")
	if p.sess != nil {
		msg = i18n.F("Ended · %s served", transfer.FormatBytes(p.sess.Stats().BytesServed))
	} else if p.loading {
		stage, msg = transfer.StageCancelled, i18n.T("Cancelled##playback")
	}
	if p.job.Cancel != nil {
		p.job.Cancel() // Serve watches the job context and closes the session
	}
	m.finishPlayJob(p.job, stage, msg)
}

func (m *Model) finishPlayJob(j *TransferJob, stage transfer.Stage, msg string) {
	m.jobsMu.Lock()
	already := j.Done
	j.Running, j.Done = false, true
	m.jobsMu.Unlock()
	if !already {
		j.Tracker.SetStage(stage, msg)
	}
}

func (m *Model) closePlayModal() {
	ret := m.play.returnModal
	if ret == ModalPlay {
		ret = ModalNone
	}
	m.modal = ret
	if m.play.sess != nil {
		m.setToast(i18n.T("▶ Serving in the background · 8 Transfers (Enter opens it again, x stops)"), false)
	}
}

// focusedJob returns the job under the Transfers cursor.
func (m *Model) focusedJob() *TransferJob {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	if m.transfCur >= 0 && m.transfCur < len(m.jobs) {
		return m.jobs[m.transfCur]
	}
	return nil
}

// isPlaySession reports whether j is the live playback session.
func (m *Model) isPlaySession(j *TransferJob) bool {
	return j != nil && j.Kind == jobKindPlay && j == m.play.job
}

// focusPlay puts the cursor on item i, or on the last one that there is on the way
// to it: a player may begin there.
func (m *Model) focusPlay(i int) {
	p := &m.play
	if p.sess == nil {
		return
	}
	p.cur = max(0, min(i, len(p.sess.Items())-1))
	p.sess.Expect(p.cur)
}

func (m *Model) handlePlayModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := &m.play
	n := 0
	if p.sess != nil {
		n = len(p.sess.Items())
	}
	switch msg.String() {
	case "esc", "q":
		m.closePlayModal()
	case "x", "delete":
		if p.job != nil {
			label, ret := p.label, p.returnModal
			m.stopPlay()
			m.modal = ret
			m.setToast(i18n.F("Playback ended: %s", label), false)
		} else {
			m.modal = ModalNone
		}
	case "t":
		m.modal = ModalNone
		m.tab = TabTransfers
	case "up", "k":
		m.focusPlay(p.cur - 1)
	case "down", "j":
		m.focusPlay(p.cur + 1)
	case "pgup":
		m.focusPlay(p.cur - 8)
	case "pgdown":
		m.focusPlay(p.cur + 8)
	case "g", "home":
		m.focusPlay(0)
	case "G", "end":
		m.focusPlay(n - 1)
	case "enter", "P", "l", "right":
		return m, m.launchPlay(p.cur, true)
	case "o":
		return m, m.launchPlay(p.cur, false)
	case "b":
		if n > 0 {
			m.toggleWatched([]listedFile{{it: p.sess.Items()[p.cur]}}, 0, nil)
		}
	case "y":
		if n > 0 {
			return m, m.cmdCopy(p.sess.ShareItemURL(p.cur), i18n.T("URL of the episode"))
		}
	case "Y":
		if n > 0 {
			return m, m.cmdCopy(p.sess.SharePlaylistURL(p.cur), i18n.T("URL of the playlist"))
		}
	case "i":
		if p.sess != nil {
			m.cycleShareIP()
		}
	case "I":
		if n > 0 {
			it := p.sess.Items()[p.cur]
			details := []string{
				i18n.T("Title:"), it.Title,
				"", i18n.T("Source:"), it.Badge + " " + it.Origin,
				"", i18n.T("Size:"), transfer.FormatBytes(it.Size),
				"", "URL:", p.sess.ShareItemURL(p.cur),
				"", i18n.T("Playlist (from here on):"), p.sess.SharePlaylistURL(p.cur),
				"", i18n.T("Page (browser, TV):"), p.sess.IndexURL(),
			}
			if p.sess.ShareIPSelectable() && len(p.shareAddrs) > 0 {
				details = append(details, "", i18n.T("IPs of this device (i changes that of the URLs):"))
				cur := player.ShareAddrIndex(p.shareAddrs, p.sess.ShareIP(), "")
				for i, a := range p.shareAddrs {
					mark := "○ "
					if i == cur {
						mark = "● "
					}
					details = append(details, mark+a.String())
				}
			}
			m.openFullDetailsModal(i18n.T("Playback — item in focus"), details)
		}
	}
	return m, nil
}

// playKeys says what can be done with what is playing.
func (m *Model) playKeys() [][2]string {
	p := &m.play
	if p.sess == nil || p.loading || p.err != "" {
		return nil
	}
	out := [][2]string{{"Enter", i18n.T("plays from this one on")}, {"o", i18n.T("plays just this one")}, {"b", i18n.T("marks as watched")},
		{"y", i18n.T("copies its URL")}, {"Y", i18n.T("copies the URL of the playlist")}}
	if p.sess.ShareIPSelectable() {
		out = append(out, [2]string{"i", i18n.T("changes the IP of the link")})
	}
	return append(out, [][2]string{{"I", i18n.T("shows all the addresses")}, {"t", i18n.T("shows the transfers")}, {"x", i18n.T("ends the playback")}}...)
}

func (m *Model) lanAddrsFunc() func() []player.ShareAddr {
	if m.playLANAddrs != nil {
		return m.playLANAddrs
	}
	return player.LANAddrs
}

// cycleShareIP points the URLs for other devices (y/Y, I, the ▶ list) at the
// next address of this device, for a TV or phone that reaches it over
// another network than the default route (Tailscale, Wi-Fi beside a VPN,
// WSL or Docker bridges), and remembers the choice for the next sessions.
func (m *Model) cycleShareIP() {
	p := &m.play
	if !p.sess.ShareIPSelectable() {
		m.setToast(i18n.T("The IP is only chosen in local network mode: 9 Settings › Who can reach the player"), true)
		return
	}
	addrs := m.lanAddrsFunc()() // refreshed: a VPN may have come up meanwhile
	if len(addrs) == 0 {
		m.setToast(i18n.T("No network address was found on this device"), true)
		return
	}
	p.shareAddrs = addrs
	cur := player.ShareAddrIndex(addrs, p.sess.ShareIP(), "")
	if len(addrs) == 1 && cur == 0 {
		m.setToast(i18n.F("Only IP of this device: %s", addrs[0].String()), false)
		return
	}
	m.useShareAddr(addrs, (cur+1)%len(addrs))
}

// useShareAddr makes addrs[i] the address of the shared URLs: in the live
// session now and in the next ones (the first, default-route address is
// saved as auto).
func (m *Model) useShareAddr(addrs []player.ShareAddr, i int) {
	a := addrs[i]
	if p := &m.play; p.sess != nil && p.sess.SetShareIP(a.IP) {
		p.shareAddrs = addrs
	}
	inLibrary := false
	if l := &m.library; l.srv != nil && l.srv.SetShareIP(a.IP) {
		l.addrs, inLibrary = addrs, true
	}
	msg := i18n.F("IP of the link: %s", a.String())
	if i == 0 {
		m.settings.PlayerShareIP, m.settings.PlayerShareIface = "", ""
		msg += i18n.T(" · default")
	} else {
		m.settings.PlayerShareIP, m.settings.PlayerShareIface = a.IP, a.Iface
	}
	if inLibrary && m.modal == ModalLibrary {
		msg += i18n.T(" · change it in the app too")
	} else if m.settings.PlayerBind == "" && !inLibrary {
		msg += i18n.T(" (counts in local network mode)")
	} else if m.play.sess != nil {
		msg += i18n.T(" · y copies")
	}
	m.saveSettings(msg)
}

// shareIPLine is the ▶ window line naming the address in the shared URLs;
// the interface name goes first when space runs out.
func shareIPLine(addrs []player.ShareAddr, ip string, w int) string {
	label := ip
	if i := player.ShareAddrIndex(addrs, ip, ""); i >= 0 {
		label = addrs[i].String()
	}
	suffix := ""
	if len(addrs) > 1 {
		suffix = i18n.T(" · i changes")
	}
	if line := i18n.F("IP of the link: %s%s", label, suffix); ansi.StringWidth(line) <= w {
		return line
	}
	if line := "IP " + label + suffix; ansi.StringWidth(line) <= w {
		return line
	}
	return truncW("IP "+ip+suffix, w)
}

// cmdCopy puts s on the clipboard through OSC 52 (Termux and most terminal
// emulators, also over SSH) and, off Termux, the system clipboard tool.
func (m *Model) cmdCopy(s, what string) tea.Cmd {
	out := m.clipOut
	if out == nil {
		out = m.termOut // the same writer as the frames: no interleaving
	}
	if out == nil {
		out = os.Stdout
	}
	seq := osc52.New(s)
	if os.Getenv("TMUX") != "" {
		seq = seq.Tmux()
	} else if strings.HasPrefix(os.Getenv("TERM"), "screen") {
		seq = seq.Screen()
	}
	_, _ = seq.WriteTo(out)
	if host.Termux() || m.clipOut != nil {
		// termux-clipboard-set blocks without the Termux:API app; OSC 52 suffices.
		return func() tea.Msg { return msgToast{text: i18n.F("%s copied", what)} }
	}
	return func() tea.Msg {
		done := make(chan error, 1)
		go func() { done <- clipboard.WriteAll(s) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return msgToast{text: i18n.F("%s copied", what)}
	}
}

// --- Rendering ---

func (m *Model) viewPlayModal(w, h, boxW, innerW int) string {
	p := &m.play
	if p.job == nil {
		return m.renderScrollableModal(w, h, boxW, i18n.T("▶ Watch"), []string{styleMuted.Render(i18n.T("Nothing is playing."))}, i18n.T("[Esc] Close"), -1)
	}
	title := "▶ " + truncW(p.label, max(8, innerW-4))
	var lines []string
	wrapInto := func(st func(...string) string, text string, maxLines int) {
		for i, wl := range wrapStyled(text, innerW) {
			if maxLines > 0 && i >= maxLines {
				break
			}
			lines = append(lines, st(wl))
		}
	}
	if p.launcherErr != "" {
		wrapInto(styleRed.Render, glyphErr+" Player: "+p.launcherErr, 0)
	}
	switch {
	case p.loading:
		snap := p.job.Tracker.Snapshot()
		wrapInto(styleCyan.Render, m.spin()+" "+nonEmptyStr(snap.Message, i18n.T("Preparing…")), 0)
		wrapInto(styleDim.Render, i18n.T("The player opens as soon as the local server is ready."), 0)
		return m.renderScrollableModal(w, h, boxW, title, lines, i18n.T("[x] Cancel · [Esc] Hide"), -1)
	case p.err != "":
		wrapInto(styleRed.Render, glyphErr+" "+p.err, 0)
		for _, wmsg := range p.warnings {
			wrapInto(styleAmber.Render, wmsg, 0)
		}
		return m.renderScrollableModal(w, h, boxW, title, lines, i18n.T("[Esc] Close"), -1)
	case p.sess == nil:
		return m.renderScrollableModal(w, h, boxW, title, []string{styleMuted.Render(i18n.T("Session ended."))}, i18n.T("[Esc] Close"), -1)
	}

	sess := p.sess
	items := sess.Items()
	st := sess.Stats()
	snap := p.job.Tracker.Snapshot()
	wrapInto(styleCyan.Render, fmt.Sprintf("%s · %s · %s", p.launcher.Label(), nItens(len(items)), playScope(sess)), 0)
	wrapInto(styleMuted.Render, playStats(st, snap.SpeedBPS, innerW < 40), 0)
	if sess.ShareIPSelectable() {
		lines = append(lines, tapKey("i", styleMuted.Render(shareIPLine(p.shareAddrs, sess.ShareIP(), innerW))))
	}
	if st.Source != "" {
		wrapInto(styleDim.Render, st.Source, 0)
	}
	if st.Trouble != "" {
		wrapInto(styleRed.Render, glyphErr+" "+st.Trouble, 0)
	}
	if p.launchErr != "" {
		wrapInto(styleRed.Render, glyphErr+" "+p.launchErr, 0)
	}
	for _, wmsg := range p.warnings {
		wrapInto(styleAmber.Render, "⚠ "+wmsg, 0)
	}
	lines = append(lines, "")

	keep := inView{first: -1, top: p.cur == 0}
	numW := len(fmt.Sprint(len(items)))
	rowW := max(10, innerW-2)
	for i, it := range items {
		markRaw, mark := glyphUnchecked, styleDim.Render(glyphUnchecked)
		if i == st.LastItem {
			markRaw, mark = "▶", styleGreen.Render("▶")
		} else if m.watch.Watched(it) {
			markRaw, mark = glyphOK, styleGreen.Render(glyphOK)
		}
		sizeStr := transfer.FormatBytes(it.Size)
		num := fmt.Sprintf("%0*d", numW, i+1)
		row := tapRow(i, "enter")
		if i == p.cur {
			keep.first = len(lines)
			full := fmt.Sprintf("%s %s %s · %s", markRaw, num, it.Title, sizeStr)
			for _, wl := range wrapName(full, rowW) {
				lines = append(lines, row+styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(wl))
			}
			for ui, ul := range strings.Split(wrapHard(sess.ShareItemURL(i), rowW-2), "\n") {
				if ui >= 3 {
					break
				}
				lines = append(lines, styleAccent.Render("┃ ")+styleRowFocusedMuted.Width(rowW).Render("  "+ul))
			}
			keep.last = len(lines) - 1
			continue
		}
		nameMax := max(8, innerW-len(sizeStr)-numW-9)
		text := fmt.Sprintf("%s %s · %s", num, shortName(it.Title, p.likes[i], nameMax), sizeStr)
		lines = append(lines, row+"  "+mark+" "+styleRowNormal.Render(truncW(text, max(8, innerW-4))))
	}

	hint := i18n.T("Ent:▶ o:Just it y/Y:URL x:Stop b:✓ Esc")
	switch {
	case innerW >= 74 && len(p.shareAddrs) > 1:
		hint = i18n.T("Enter:▶ from here · o:Just it · y/Y:URL/playlist · i:IP · b:Seen · x:Stop · Esc")
	case innerW >= 66:
		hint = i18n.T("Enter:▶ from here · o:Just it · y/Y:URL/playlist · b:Seen · x:Stop · Esc")
	case innerW >= 56:
		hint = i18n.T("Enter:▶ from here · o:Just it · y/Y:URL · b:Seen · x:Stop · Esc")
	}
	return m.renderListModal(w, h, boxW, title, lines, hint, keep)
}

// playJobCard renders a Transfers card for a playback job (live server
// stats instead of a progress bar with no total).
func (m *Model) playJobCard(j *TransferJob, focused bool, w int, compact bool) []string {
	snap := j.Tracker.Snapshot()
	live := m.isPlaySession(j) && m.play.sess != nil
	isErr := snap.Stage == transfer.StageError
	isDone := snap.Stage == transfer.StageDone || snap.Stage == transfer.StageCancelled
	badge := "[" + compactStageBadge(snap.Stage) + "]"
	sc := stageColor(isDone, isErr, false, false)
	if live {
		badge, sc = "[▶ Play]", colorGreen
	}
	stageSt := lipgloss.NewStyle().Bold(true).Foreground(sc)
	labelW := max(4, w-3-ansi.StringWidth(badge))
	var title string
	if focused {
		hl := styleRowFocused
		title = styleAccent.Background(colorHighlight).Render(glyphFocusBar) + hl.Render(" ") +
			stageSt.Background(colorHighlight).Render(badge) +
			hl.Render(" "+padRightW(j.Label, labelW))
	} else {
		title = "  " + stageSt.Render(badge) + " " + styleRowNormal.Render(truncW(j.Label, labelW))
	}
	card := []string{truncW(title, w)}
	most := 6 // lines one message may take
	if compact {
		most = 1
		if focused {
			most = 3
		}
	}
	say := func(st lipgloss.Style, text string) {
		card = append(card, cardLines(st, text, w, most)...)
	}

	switch {
	case live:
		sess := m.play.sess
		st := sess.Stats()
		say(styleCyan, playStats(st, snap.SpeedBPS, w < 48))
		say(styleMuted, fmt.Sprintf("%s · %s · %s", nItens(len(sess.Items())), m.play.launcher.Label(), playScope(sess)))
		if st.Trouble != "" {
			say(styleRed, glyphErr+" "+st.Trouble)
		}
		if compact {
			return card
		}
		if st.LastItem >= 0 && st.LastItem < len(sess.Items()) {
			card = append(card, styleDim.Render(truncW("   » "+sess.Items()[st.LastItem].Title, w)))
		}
		if st.Source != "" {
			say(styleDim, st.Source)
		}
		say(styleDim, i18n.T("Enter opens the list and the URLs · x stops"))
	case m.isPlaySession(j) && m.play.loading:
		say(styleAmber, m.spin()+" "+nonEmptyStr(snap.Message, i18n.T("Preparing…")))
	case isErr && snap.Err != nil:
		say(styleRed, glyphErr+" "+snap.Err.Error())
	default:
		say(styleMuted, nonEmptyStr(snap.Message, i18n.T("Ended")))
		if !compact {
			say(styleDim, i18n.F("Time %s", transfer.FormatElapsed(snap.Elapsed)))
		}
	}
	if compact {
		return card
	}
	return append(card, "")
}

// miniPlayBar is the one-line footer summary while a session serves.
func (m *Model) miniPlayBar(w int, j *TransferJob, queued int) string {
	snap := j.Tracker.Snapshot()
	head := " ▶ "
	stats := i18n.T("preparing")
	label, labelColor := strings.TrimSpace(strings.TrimPrefix(j.Label, "▶")), colorMuted
	if m.isPlaySession(j) && m.play.sess != nil {
		st := m.play.sess.Stats()
		if st.Trouble != "" {
			label, labelColor = glyphErr+" "+st.Trouble, colorRed
		}
		stats = fmt.Sprintf("⇄%d %s", st.Active, transfer.FormatBytes(st.BytesServed))
		if st.Active > 0 && snap.SpeedBPS > 0 {
			stats += " " + transfer.FormatSpeed(snap.SpeedBPS)
		}
	} else if m.isPlaySession(j) && m.play.loading {
		head = " ▶" + m.spin() + " "
	}
	if queued > 0 {
		stats += fmt.Sprintf(" +%d", queued)
	}
	bg := lipgloss.NewStyle().Background(colorSurface)
	headR := lipgloss.NewStyle().Foreground(colorGreen).Background(colorSurface).Render(head)
	statsR := bg.Foreground(colorText).Render(stats + " ")
	used := ansi.StringWidth(headR) + ansi.StringWidth(statsR)
	txt := headR + statsR + bg.Foreground(labelColor).Render(truncW(label, max(4, w-used-1)))
	if pad := w - ansi.StringWidth(txt); pad > 0 {
		txt += bg.Render(strings.Repeat(" ", pad))
	}
	return truncW(txt, w)
}

// playInspectorFields fills the inspector panel for a playback job.
func (m *Model) playInspectorFields(d *inspectorData, j *TransferJob) {
	snap := j.Tracker.Snapshot()
	d.title = j.Label
	d.progress = -1
	if !m.isPlaySession(j) || m.play.sess == nil {
		d.kind = strings.ToUpper(compactStageBadge(snap.Stage))
		d.kindColor = colorDim
		if snap.Err != nil {
			d.note, d.noteErr = []string{snap.Err.Error()}, true
		} else if snap.Message != "" {
			d.note = []string{snap.Message}
		}
		return
	}
	sess := m.play.sess
	st := sess.Stats()
	d.kind = i18n.T("▶ PLAYBACK")
	d.kindColor = colorGreen
	d.fields = append(d.fields,
		[2]string{i18n.T("Items"), fmt.Sprint(len(sess.Items()))},
		[2]string{i18n.T("Player"), m.play.launcher.Label()},
		[2]string{i18n.T("Access"), playScope(sess)},
		[2]string{i18n.T("Connections"), fmt.Sprint(st.Active)},
		[2]string{i18n.T("Served"), transfer.FormatBytes(st.BytesServed)},
		[2]string{i18n.T("Time"), transfer.FormatElapsed(st.Uptime)},
	)
	if st.Active > 0 && snap.SpeedBPS > 0 {
		d.fields = append(d.fields, [2]string{i18n.T("Speed"), transfer.FormatSpeed(snap.SpeedBPS)})
	}
	idx := m.play.cur
	if st.LastItem >= 0 {
		idx = st.LastItem
	}
	if idx >= 0 && idx < len(sess.Items()) {
		d.path = sess.ShareItemURL(idx)
		d.note = append(d.note, "» "+sess.Items()[idx].Title)
	}
	if st.Source != "" {
		d.note = append(d.note, st.Source)
	}
	if st.Trouble != "" {
		d.note = append(d.note, glyphErr+" "+st.Trouble)
	}
}

// --- Tab helpers: what P plays from each list ---

// sameMediaKind keeps a playlist homogeneous: videos with videos, audio
// (OST) with audio.
func sameMediaKind(a, b string) bool {
	return (player.IsVideo(a) && player.IsVideo(b)) || (player.IsAudio(a) && player.IsAudio(b))
}

// playFromBrowser: a media file plays with its siblings from that episode on;
// folders and marked items play whole.
func (m *Model) playFromBrowser() tea.Cmd {
	if len(m.selected) > 0 {
		return m.startPlay(playRequest{targets: m.selectedList()})
	}
	if len(m.visFiles) == 0 || m.browserCur >= len(m.visFiles) {
		return nil
	}
	f := m.visFiles[m.browserCur]
	rp := paths.JoinRemote(m.curPath, f.Name)
	if rp == paths.WorldsubTargetPrefix+"/0:" || rp == paths.WorldsubTargetPrefix {
		m.setToast(i18n.T("Press Enter to open World Cloud"), false)
		return nil
	}
	if f.IsDirectory || !player.IsMedia(f.Name) {
		if !f.IsDirectory {
			m.setToast(i18n.T("It isn't a video or audio file"), true)
			return nil
		}
		return m.startPlay(playRequest{targets: []string{rp}, label: f.Name})
	}
	var targets []string
	sizes := make(map[string]int64)
	for _, s := range m.visFiles {
		if s.IsDirectory || !sameMediaKind(s.Name, f.Name) {
			continue
		}
		sp := paths.JoinRemote(m.curPath, s.Name)
		targets = append(targets, sp)
		sizes[sp] = s.Size
	}
	return m.startPlay(playRequest{targets: targets, focus: rp, label: path.Base(strings.TrimRight(m.curPath, "/")), sizes: sizes})
}

func (m *Model) playFromLocal() tea.Cmd {
	if len(m.selected) > 0 {
		return m.startPlay(playRequest{targets: m.selectedList()})
	}
	if len(m.localVis) == 0 || m.localCur >= len(m.localVis) {
		return nil
	}
	e := m.localVis[m.localCur]
	if e.IsDir {
		return m.startPlay(playRequest{targets: []string{paths.FormatLocalTarget(e.Path)}, label: e.Name})
	}
	if !player.IsMedia(e.Name) {
		m.setToast(i18n.T("It isn't a video or audio file"), true)
		return nil
	}
	var targets []string
	for _, s := range m.localVis {
		if !s.IsDir && sameMediaKind(s.Name, e.Name) {
			targets = append(targets, paths.FormatLocalTarget(s.Path))
		}
	}
	label := path.Base(strings.ReplaceAll(strings.TrimRight(m.localDir, "/\\"), "\\", "/"))
	return m.startPlay(playRequest{targets: targets, focus: e.Path, label: nonEmptyStr(label, e.Name)})
}

func (m *Model) playFromRemote() tea.Cmd {
	if len(m.selected) > 0 {
		return m.startPlay(playRequest{targets: m.selectedList()})
	}
	if len(m.remoteVis) == 0 || m.remoteCur >= len(m.remoteVis) {
		return nil
	}
	e := m.remoteVis[m.remoteCur]
	switch {
	case e.IsArchive:
		if m.effectiveRemotePassword("") == "" {
			cmd := m.openRemotePeekModal(e)
			m.setToast(i18n.T("Give the password of the .tar.enc to watch"), false)
			return cmd
		}
		return m.startPlay(playRequest{
			targets: []string{paths.FormatRemotePartialTarget(e.RemotePath, "")},
			label:   strings.TrimSuffix(e.Name, ".tar.enc"),
			sizes:   map[string]int64{e.RemotePath: e.Size},
		})
	case e.IsDir:
		return m.startPlay(playRequest{targets: []string{e.RemotePath}, label: e.Name})
	case player.IsMedia(e.Name):
		var targets []string
		sizes := make(map[string]int64)
		for _, s := range m.remoteVis {
			if !s.IsDir && !s.IsArchive && sameMediaKind(s.Name, e.Name) {
				targets = append(targets, s.RemotePath)
				sizes[s.RemotePath] = s.Size
			}
		}
		_, dirName := archive.SplitRemoteParent(strings.TrimRight(nonEmptyStr(m.remoteDir, m.settings.DefaultRemote), "/"))
		return m.startPlay(playRequest{targets: targets, focus: e.RemotePath, label: nonEmptyStr(dirName, e.Name), sizes: sizes})
	}
	m.setToast(i18n.T("Choose a video, a folder or a .tar.enc container"), true)
	return nil
}

// playFromPeek plays entries of the peeked container/torrent: marked rows,
// a folder, or the focused file with its siblings from it onward.
func (m *Model) playFromPeek() tea.Cmd {
	if m.peekIndex == nil {
		return nil
	}
	mk := func(p string) string {
		if m.peekIsTorrent {
			t := paths.FormatNyaaTarget(m.nyaaPeekSource, p)
			m.cacheNyaaTitle(t, m.peekName)
			return t
		}
		return paths.FormatRemotePartialTarget(m.peekTarget, p)
	}
	label := strings.TrimSuffix(m.peekName, ".tar.enc")
	req := playRequest{label: label, ret: ModalRemotePeek}
	if sel, _ := m.peekSelectedPathsAndBytes(); len(sel) > 0 {
		for _, p := range sel {
			req.targets = append(req.targets, mk(p))
		}
		return m.startPlay(req)
	}
	if len(m.peekRows) == 0 || m.peekCur >= len(m.peekRows) {
		req.targets = []string{mk(m.peekCurDir)}
		return m.startPlay(req)
	}
	row := m.peekRows[m.peekCur]
	if row.IsDir {
		req.targets = []string{mk(row.Path)}
		req.label = label + " › " + strings.TrimSpace(row.Label)
		return m.startPlay(req)
	}
	if !player.IsMedia(row.Path) {
		m.setToast(i18n.T("It isn't a video or audio file"), true)
		return nil
	}
	for _, r := range m.peekRows {
		if !r.IsDir && sameMediaKind(r.Path, row.Path) {
			req.targets = append(req.targets, mk(r.Path))
		}
	}
	req.focus = mk(row.Path)
	return m.startPlay(req)
}

// --- Settings rows ---

func (m *Model) playerSettingValue() string {
	spec := strings.TrimSpace(m.settings.PlayerCmd)
	if spec != "" && !strings.EqualFold(spec, "auto") {
		return spec
	}
	if m.playAutoLabel == "" {
		resolve := m.playLauncher
		if resolve == nil {
			resolve = player.ResolveLauncher
		}
		if l, err := resolve(""); err == nil && l.Enabled() {
			m.playAutoLabel = l.Label()
		} else {
			m.playAutoLabel = i18n.T("none found")
		}
	}
	return "auto (" + m.playAutoLabel + ")"
}

func playerBindLabel(bind string) string {
	switch strings.TrimSpace(bind) {
	case "":
		return i18n.T("Only this device")
	case "lan":
		return i18n.T("Local network (TV/phone)")
	}
	return bind
}

// shareIPSettingLabel is the settings value of the shared URLs' address.
func shareIPSettingLabel(ip, iface string) string {
	if ip == "" && iface == "" {
		return i18n.T("auto (default route)")
	}
	return player.ShareAddr{IP: ip, Iface: iface}.String()
}

// cycleShareIPSetting moves the saved address to the next one of this
// device (after the last, back to auto); a live lan session follows.
func (m *Model) cycleShareIPSetting() {
	addrs := m.lanAddrsFunc()()
	if len(addrs) == 0 {
		m.setToast(i18n.T("No network address was found on this device"), true)
		return
	}
	cur := 0
	if m.settings.PlayerShareIP != "" || m.settings.PlayerShareIface != "" {
		cur = player.ShareAddrIndex(addrs, m.settings.PlayerShareIP, m.settings.PlayerShareIface) // -1: gone, next is auto
	}
	m.useShareAddr(addrs, (cur+1)%len(addrs))
}

func playerPortLabel(port int) string {
	if port <= 0 {
		return i18n.T("random")
	}
	return fmt.Sprint(port)
}
