package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// The mux window (M) merges the video of one source with the audio and
// subtitles of others. The sources usually sit in different tabs, so they are
// gathered one by one: M opens the window with the item in focus at hand,
// Enter gives it a role, and what was gathered stays while the user goes for
// the next one. The files are then found, paired and probed in the
// background, and the pairs shown for approval before the merge joins the
// transfer queue.

type muxRole int

const (
	muxVideo muxRole = iota
	muxAudio
	muxSubs
	muxRoles
)

// muxField is a row of the form.
type muxField int

const (
	mfPreset muxField = iota
	mfVideo
	mfAudio
	mfAudioLang
	mfAudioDelay
	mfAudioKeep
	mfAudioKeepLang
	mfAudioDefault
	mfSubs
	mfSubsLang
	mfSubsDelay
	mfSubsKeep
	mfSubsKeepLang
	mfSubsDefault
	mfJoint
	mfOutput
	mfDest
	mfForce
	mfRemote
	mfContainer
	mfUploadPass
	mfIfExists
	mfSourcePass
	mfTag
	mfCovers
	mfOST
	mfCheck
)

// tap is the key that a second tap on the row types: to choose for it, or for the
// button. The others are typed in.
func (f muxField) tap() string {
	if _, source := f.role(); source {
		return "enter"
	}
	switch f {
	case mfCheck:
		return "enter"
	case mfPreset, mfRemote:
		return "right"
	case mfOutput, mfIfExists, mfJoint, mfAudioKeep, mfSubsKeep, mfForce, mfCovers, mfOST:
		return " "
	}
	return ""
}

type muxPhase int

const (
	muxForm muxPhase = iota
	muxChecking
	muxReview
)

type muxState struct {
	phase muxPhase
	ret   ModalKind // window to go back to on Esc

	src  [muxRoles][]string
	last [muxRoles][]string // sources of the last merge started

	hand     []string // items the window was opened on
	handAt   int      // 0: all of them, n: only the nth
	handMark bool     // they are marked items (unmarked once used)
	handPeek bool     // they are marked files of the peeked container/torrent

	preset  string // name of the preset the form was filled with, "" for none
	details bool   // its rows are open, to be changed
	joint   bool   // one source for both audio and subtitles: src has it twice

	focus    muxField
	typing   bool // typing a source for the focused role
	naming   bool // typing the name to save the preset under
	typeIn   textinput.Model
	nameIn   textinput.Model
	in       map[muxField]*textinput.Model
	put      string         // what editAuto put into the container's field
	keep     [muxRoles]bool // also keep the video's own tracks
	stream   bool           // upload instead of saving
	force    bool
	ifExists archive.IfExists
	covers   bool
	ost      bool
	needPass bool // a source is inside a .tar.enc
	err      string

	seq    int
	cancel context.CancelFunc // ends the check that is running
	status *atomic.Pointer[string]
	hold   *muxHold // the checked plan, kept while only the output changes
	key    string   // sources hold was checked for
	review muxPlanView
	req    muxRequest
	cur    int

	home    homeChoice  // the containers with the anime of an upload that would make a new one
	match   *muxMatch   // the list of what to match by hand is open over the pairs
	matched []mux.Match // by hand in the last plan, for the next one
	again   bool        // the check is only of what was matched by hand

	picking bool // the track list is open over the pairs
	pickCur int
	picked  mux.Choice // tracks picked in the last plan, for the next one of the same sources
	pickKey string     // what picked belongs to
}

func newMuxState(stream bool) muxState {
	field := func(placeholder string, limit int) *textinput.Model {
		in := textinput.New()
		in.Prompt = ""
		in.Placeholder = placeholder
		in.CharLimit = limit
		return &in
	}
	pass := func() *textinput.Model {
		in := field("", 256)
		in.EchoMode = textinput.EchoPassword
		in.EchoCharacter = '•'
		return in
	}
	return muxState{
		stream: stream, ifExists: muxIfExists[0].value,
		typeIn: *field("", 1024),
		nameIn: *field("", 40),
		in: map[muxField]*textinput.Model{
			mfAudioLang:  field("", 80),
			mfAudioDelay: field(muxDelayAuto, 60),

			mfAudioKeepLang: field("", 80),
			mfAudioDefault:  field("", 20),
			mfSubsKeepLang:  field("", 80),
			mfSubsDefault:   field("", 20),
			mfSubsLang:      field("", 80),
			mfSubsDelay:     field(muxDelayAuto, 60),
			mfDest:          field("", 512),
			mfTag:           field("", 40),
			mfRemote:        field("gdrive:Animes", 256),
			mfContainer:     field("", 160),
			mfUploadPass:    pass(),
			mfSourcePass:    pass(),
		},
	}
}

// muxDelayAuto is what an empty delay field means: measured from the audio,
// as the hint under it says.
const muxDelayAuto = "auto"

func (s *muxState) empty() bool {
	return len(s.src[muxVideo])+len(s.src[muxAudio])+len(s.src[muxSubs]) == 0
}

func (s *muxState) targets() []string {
	return slices.Concat(s.src[muxVideo], s.src[muxAudio], s.src[muxSubs])
}

// fields lists the rows that apply, in order.
func (s *muxState) fields() []muxField {
	details := s.preset == "" || s.details
	out := []muxField{mfPreset, mfVideo}
	for _, r := range []muxRole{muxAudio, muxSubs} {
		f := muxRoleFields[r]
		has := len(s.src[r]) > 0
		if !s.joint || r == muxAudio {
			out = append(out, f.source)
		}
		if s.joint && has && r == muxAudio {
			out = append(out, f.delay) // one for both: the file is late as a whole
		}
		if details {
			out = append(out, f.lang)
		}
		if !s.joint && has {
			out = append(out, f.delay)
		}
		if details && (has || s.joint || s.preset != "") {
			out = append(out, f.keep)
			if s.keep[r] {
				out = append(out, f.keepLang)
			}
			out = append(out, f.def)
		}
	}
	if details {
		out = append(out, mfJoint)
	}
	out = append(out, mfOutput)
	if s.stream {
		out = append(out, mfRemote, mfContainer, mfUploadPass, mfIfExists)
	} else {
		out = append(out, mfDest, mfForce)
	}
	if s.needPass {
		out = append(out, mfSourcePass)
	}
	return append(out, mfTag, mfCovers, mfOST, mfCheck)
}

// muxRoleFields are the rows of the audio and of the subtitles.
var muxRoleFields = map[muxRole]struct{ source, lang, delay, keep, keepLang, def muxField }{
	muxAudio: {mfAudio, mfAudioLang, mfAudioDelay, mfAudioKeep, mfAudioKeepLang, mfAudioDefault},
	muxSubs:  {mfSubs, mfSubsLang, mfSubsDelay, mfSubsKeep, mfSubsKeepLang, mfSubsDefault},
}

// role returns the role f chooses the sources of.
func (f muxField) role() (muxRole, bool) {
	switch f {
	case mfVideo:
		return muxVideo, true
	case mfAudio:
		return muxAudio, true
	case mfSubs:
		return muxSubs, true
	}
	return 0, false
}

func (s *muxState) setFocus(f muxField) {
	s.focus = f
	for id, in := range s.in {
		if id == f {
			in.Focus()
			in.CursorEnd()
		} else {
			in.Blur()
		}
	}
}

func (s *muxState) moveFocus(delta int) {
	fields := s.fields()
	i := max(0, slices.Index(fields, s.focus))
	s.setFocus(fields[(i+delta+len(fields))%len(fields)])
}

// nextFocus goes to the first role without a source, or to the button when
// nothing more is needed nor at hand.
func (s *muxState) nextFocus(atHand bool) {
	focus := mfCheck
	complete := len(s.src[muxVideo]) > 0 && len(s.src[muxAudio])+len(s.src[muxSubs]) > 0
	if atHand || !complete {
		for _, f := range []muxField{mfSubs, mfAudio, mfVideo} {
			if r, _ := f.role(); len(s.src[r]) == 0 {
				focus = f
			}
		}
	}
	s.setFocus(focus)
}

// linked returns the roles that get the sources of role.
func (s *muxState) linked(role muxRole) []muxRole {
	if s.joint && role != muxVideo {
		return []muxRole{muxAudio, muxSubs}
	}
	return []muxRole{role}
}

// setJoint turns the single source for audio and subtitles on or off. What
// either of them had becomes the source of both.
func (s *muxState) setJoint(on bool) {
	s.joint = on
	if !on {
		return
	}
	var all []string
	for _, t := range slices.Concat(s.src[muxAudio], s.src[muxSubs]) {
		if !slices.Contains(all, t) {
			all = append(all, t)
		}
	}
	s.src[muxAudio], s.src[muxSubs] = all, slices.Clone(all)
	if s.in[mfAudioDelay].Value() == "" {
		s.in[mfAudioDelay].SetValue(s.in[mfSubsDelay].Value())
	}
}

// rules returns what the form takes from the sources, as a preset would.
func (s *muxState) rules() config.MuxPreset {
	tracks := func(r muxRole) config.MuxTracks {
		f := muxRoleFields[r]
		t := config.MuxTracks{Langs: muxList(s.in[f.lang]), Keep: s.keep[r], Default: strings.TrimSpace(s.in[f.def].Value())}
		if t.Keep {
			t.KeepLangs = muxList(s.in[f.keepLang])
		}
		return t
	}
	return config.MuxPreset{Name: s.preset, SameSource: s.joint, Audio: tracks(muxAudio), Subs: tracks(muxSubs)}
}

func muxList(in *textinput.Model) []string {
	return strings.FieldsFunc(in.Value(), isListSep)
}

// usePreset fills the form with p. The zero preset empties it.
func (s *muxState) usePreset(p config.MuxPreset) {
	s.preset, s.details = p.Name, false
	for r, t := range map[muxRole]config.MuxTracks{muxAudio: p.Audio, muxSubs: p.Subs} {
		f := muxRoleFields[r]
		s.in[f.lang].SetValue(strings.Join(t.Langs, ","))
		s.in[f.keepLang].SetValue(strings.Join(t.KeepLangs, ","))
		s.in[f.def].SetValue(t.Default)
		s.keep[r] = t.Keep
	}
	s.setJoint(p.SameSource)
	s.sourcesChanged()
}

// sourcesChanged updates what depends on the sources.
func (s *muxState) sourcesChanged() {
	s.err = ""
	s.needPass = player.NeedsFor(s.targets()).Password
	if !slices.Contains(s.fields(), s.focus) {
		s.setFocus(mfVideo)
	}
}

// muxContainer is the name that the container of a merge gets by itself, or "" while
// it isn't known: a check finds out what the sources don't tell.
func (m *Model) muxContainer() string {
	s := &m.mux
	if name := m.oneContainer(s.src[muxVideo]).Name; name != "" {
		return name
	}
	if s.hold != nil && s.req.stream && s.req.to[0] == "" && slices.Equal(s.req.opts.Video, s.src[muxVideo]) {
		return containerNamed(s.review.target)
	}
	return ""
}

func (s *muxState) handTargets() []string {
	if s.handAt > 0 && s.handAt <= len(s.hand) {
		return s.hand[s.handAt-1 : s.handAt]
	}
	return s.hand
}

// --- Opening and closing ---

// muxHand returns what M puts at hand in the current tab: the marked items,
// or the one in focus.
func (m *Model) muxHand() (targets []string, marked bool) {
	marked = len(m.selected) > 0
	switch m.tab {
	case TabBrowser:
		targets = m.activeBrowserTargets()
	case TabSearch:
		switch m.searchSource {
		case searchNyaa:
			targets = m.activeNyaaTargets()
		case searchTosho:
			targets = m.activeToshoTargets()
		default:
			targets = m.activeSearchTargets()
		}
	case TabCatalog:
		targets = m.activeCatalogTargets()
	case TabMAL:
		targets = m.activeMALTargets()
	case TabLocal:
		targets = m.activeLocalTargets()
	case TabRemote:
		if marked {
			targets = m.selectedList()
		} else if m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			targets = []string{e.RemotePath}
			if e.IsArchive {
				targets[0] = paths.FormatRemotePartialTarget(e.RemotePath, "")
			}
		}
	case TabLists:
		if len(m.listPreview) > 0 {
			return muxSources(m.listPreview), false
		}
		targets = m.selectedList()
	default:
		targets = m.selectedList()
	}
	return muxSources(targets), marked
}

// muxSources drops what can't be a source: new folders of a custom layout
// and the root of World Cloud.
func muxSources(targets []string) []string {
	var out []string
	for _, t := range targets {
		root := strings.TrimSuffix(strings.TrimRight(t, "/"), "/0:")
		if t != "" && root != paths.WorldsubTargetPrefix && paths.ParseTarget(t).Kind != paths.TargetDir {
			out = append(out, t)
		}
	}
	return out
}

// muxFromPeek opens the window on the marked files of the peeked container or
// torrent, or on the row in focus.
func (m *Model) muxFromPeek() {
	if m.peekIndex == nil {
		return
	}
	sel, _ := m.peekSelectedPathsAndBytes()
	marked := len(sel) > 0
	if !marked && m.peekCur < len(m.peekRows) {
		sel = []string{m.peekRows[m.peekCur].Path}
	}
	m.openMux(ModalRemotePeek, m.peekTargets(sel), false)
	m.mux.handPeek = marked
}

func (m *Model) openMux(ret ModalKind, hand []string, marked bool) {
	s := &m.mux
	s.ret = ret
	s.hand, s.handAt, s.handMark, s.handPeek = hand, 0, marked, false
	s.typing, s.naming = false, false
	m.modal = ModalMux
	m.modalScroll = 0
	if s.phase != muxForm {
		return
	}
	if s.empty() {
		if p, ok := m.settings.FindMuxPreset(m.settings.MuxPreset); ok {
			s.usePreset(p)
		}
		s.in[mfDest].SetValue(m.settings.DownloadDir)
		s.in[mfTag].SetValue(m.settings.MuxTag)
		m.resetDestination(s.in[mfRemote])
		s.covers, s.ost = m.settings.IncludeCovers, m.settings.IncludeOST
	}
	s.in[mfUploadPass].Placeholder = i18n.T("Encryption password")
	if m.muxUploadPassword() != "" {
		s.in[mfUploadPass].Placeholder = i18n.T("(using env/default)")
	}
	s.in[mfSourcePass].Placeholder = i18n.T("Password of the containers")
	if m.effectiveRemotePassword("") != "" {
		s.in[mfSourcePass].Placeholder = i18n.T("(using session/env/default)")
	}
	s.sourcesChanged()
	s.nextFocus(len(hand) > 0)
}

// closeMux leaves the window. What was gathered stays, and so does a check
// in progress.
func (m *Model) closeMux() {
	s := &m.mux
	m.modal = ModalNone
	switch {
	case s.ret == ModalRemotePeek && m.peekIndex != nil:
		m.modal = ModalRemotePeek
	case s.ret == ModalCompare && len(m.compare.rows) > 0:
		m.modal = ModalCompare
	}
	switch {
	case s.phase == muxChecking:
		m.setToast(i18n.T("Checking in the background · M shows it"), false)
	case !s.empty():
		m.dropMuxPlan()
		m.setToast(i18n.T("Kept · M on the next item"), false)
	}
}

// dropMuxPlan closes the checked plan, and with it the torrents and
// containers it keeps open.
func (m *Model) dropMuxPlan() {
	if m.mux.hold != nil {
		m.mux.keepPicks()
		m.mux.hold.cancel()
		m.mux.hold = nil
	}
}

// keepPicks remembers the tracks picked in the checked plan, so that checking
// the same sources again does not silently undo them.
func (s *muxState) keepPicks() {
	s.picked, s.pickKey = s.hold.plan.Choice(), s.req.pickKey()
	s.matched = s.hold.plan.Matches()
}

// stopMux ends a check in progress and drops the plan.
func (m *Model) stopMux() {
	s := &m.mux
	s.seq++
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	m.dropMuxPlan()
	s.phase, s.picking, s.match, s.again = muxForm, false, nil, false
}

func (m *Model) muxUploadPassword() string {
	if p := m.mux.in[mfUploadPass].Value(); p != "" {
		return p
	}
	if p := os.Getenv(config.EnvPasswordVar); p != "" {
		return p
	}
	return m.settings.DefaultPassword
}

// --- Checking ---

// muxRequest is a filled form.
type muxRequest struct {
	opts       mux.Options
	key        string // identifies the sources: a plan made for them can be used again
	stream     bool
	dest       string
	force      bool
	upload     transfer.StreamOptions
	to         [2]string       // the fields of the container and the remote
	homes      archive.HomesOf // finds the containers with the anime
	ifExists   archive.IfExists
	tempRemote string
	space      func(ctx context.Context, remote string) (archive.Space, error)
}

// send is what the upload is asked for with.
func (r muxRequest) send() mux.StreamOptions {
	return mux.StreamOptions{StreamOptions: r.upload, IfExists: r.ifExists, TempRemote: r.tempRemote}
}

// readMuxForm validates the form. When something is missing it focuses that
// row, says so and returns false.
func (m *Model) readMuxForm() (req muxRequest, ok bool) {
	s := &m.mux
	missing := func(f muxField, msg string) (muxRequest, bool) {
		s.setFocus(f)
		s.err = msg // the toast can be cut on a narrow screen
		m.setToast(msg, true)
		return muxRequest{}, false
	}
	if len(s.src[muxVideo]) == 0 {
		return missing(mfVideo, i18n.T("The source of the video is missing"))
	}
	if len(s.src[muxAudio]) == 0 && len(s.src[muxSubs]) == 0 {
		return missing(mfAudio, i18n.T("The source of the audio/subtitles is missing"))
	}
	var delays [muxRoles][]time.Duration
	for _, r := range []muxRole{muxAudio, muxSubs} {
		f := muxRoleFields[r].delay
		if s.joint && r == muxSubs {
			delays[r] = delays[muxAudio]
			continue
		}
		if len(s.src[r]) == 0 {
			continue
		}
		for _, v := range strings.FieldsFunc(s.in[f].Value(), isListSep) {
			ms, err := strconv.Atoi(v)
			if err != nil {
				return missing(f, i18n.T("Delay in milliseconds, e.g. 500 or -500"))
			}
			delays[r] = append(delays[r], time.Duration(ms)*time.Millisecond)
		}
		if n, want := len(delays[r]), len(mux.Sources(s.src[r])); n > 1 && n != want {
			return missing(f, i18n.F("Use 1 delay, or %d (1 per source)", want))
		}
	}
	rules := s.rules()
	audio, subs := mux.PresetSources(rules, s.src[muxAudio], s.src[muxSubs])
	if s.preset == "" {
		// Without a source, the languages are about the video's own tracks.
		if len(audio.Targets) == 0 {
			audio.Langs = rules.Audio.Langs
		}
		if len(subs.Targets) == 0 {
			subs.Langs = rules.Subs.Langs
		}
	}
	audio.Delays, subs.Delays = delays[muxAudio], delays[muxSubs]

	set := m.settings
	reenc := transfer.ReencodeOptionsFromSettings(set)
	catalogNow := slices.Clone(m.allCatalogEntries())
	req = muxRequest{
		stream:     s.stream,
		dest:       transfer.ExpandLocalPath(nonEmptyStr(strings.TrimSpace(s.in[mfDest].Value()), set.DownloadDir)),
		force:      s.force && !s.stream,
		ifExists:   s.ifExists,
		tempRemote: set.TempRemote,
		space:      m.spaceFn(),
		opts: mux.Options{
			Video:         slices.Clone(s.src[muxVideo]),
			Audio:         audio,
			Subs:          subs,
			FFmpegBin:     reenc.Bin,
			Threads:       set.Threads,
			ChunkSizeMB:   set.ChunkSizeMB,
			RAMBufferMB:   set.RAMBufferMB,
			Catalog:       catalogNow,
			IncludeCovers: s.covers,
			IncludeOST:    s.ost,
			OSTFormat:     set.OSTFormat,
			Tag:           strings.TrimSpace(s.in[mfTag].Value()),
			Sync:          true,
			Older:         backup.OlderAmong(catalogNow),
			Resolve: player.ResolveOptions{
				Client:          m.client,
				RcloneBin:       set.RcloneBin,
				RcloneFlags:     set.RcloneFlags,
				NyaaBaseURL:     set.NyaaBaseURL,
				TempDir:         reenc.TempDir,
				FallbackTempDir: reenc.FallbackTempDir,
				IndexCache:      make(map[string]*archive.ArchiveIndex, len(m.peekCache)),
				KnownSizes:      make(map[string]int64, len(m.remoteEntries)),
			},
		},
		homes: m.homesAmong(),
		upload: transfer.StreamOptions{
			Password:       m.muxUploadPassword(),
			Threads:        set.Threads,
			ChunkSizeMB:    set.ChunkSizeMB,
			RAMBufferMB:    set.RAMBufferMB,
			DriveChunkSize: set.DriveChunkSize,
			RcloneBin:      set.RcloneBin,
			RcloneFlags:    set.RcloneFlags,
		},
	}
	m.muxTo(&req)
	for k, v := range m.peekCache {
		req.opts.Resolve.IndexCache[k] = v
	}
	for _, e := range m.remoteEntries {
		if e.Size > 0 {
			req.opts.Resolve.KnownSizes[e.RemotePath] = e.Size
		}
	}
	if s.needPass {
		typed := s.in[mfSourcePass].Value()
		pass := m.effectiveRemotePassword(typed)
		if pass == "" {
			return missing(mfSourcePass, i18n.T("The password of the .tar.enc sources is missing"))
		}
		if typed != "" {
			m.remotePass = typed
		}
		req.opts.Resolve.Password = pass
	}
	if s.stream {
		if req.upload.RemoteDir == "" {
			return missing(mfRemote, i18n.T("The destination is missing (e.g. gdrive:Animes)"))
		}
		if req.upload.Password == "" {
			return missing(mfUploadPass, i18n.T("The password of the upload is missing"))
		}
		if err := req.upload.Check(); err != nil {
			return missing(mfRemote, err.Error())
		}
	}
	o := req.opts
	req.key = fmt.Sprintf("%q %q %q %q %v %q", o.Video, o.Audio.Targets, o.Subs.Targets, o.Resolve.Password, o.IncludeCovers, o.Resolve.TempDir)
	return req, true
}

func isListSep(r rune) bool { return r == ',' || r == ' ' || r == ';' }

// pickKey identifies what picked tracks depend on: asking for other ones
// starts the choice over.
func (r muxRequest) pickKey() string {
	o := r.opts
	return fmt.Sprintf("%q %q %q %s %s", o.Video, o.Audio.Targets, o.Subs.Targets, o.Audio.Rules(), o.Subs.Rules())
}

// muxHold keeps a checked plan alive: the torrents, containers and temporary
// files behind it last until its context ends, and then for as long as
// something still uses it.
type muxHold struct {
	plan   *mux.Plan
	ctx    context.Context
	cancel context.CancelFunc
	inUse  sync.Mutex
	closed chan struct{}
}

func newMuxHold(ctx context.Context, cancel context.CancelFunc, plan *mux.Plan, onClosed func()) *muxHold {
	h := &muxHold{plan: plan, ctx: ctx, cancel: cancel, closed: make(chan struct{})}
	context.AfterFunc(ctx, func() {
		h.inUse.Lock()
		defer h.inUse.Unlock()
		plan.Close()
		close(h.closed)
		onClosed()
	})
	return h
}

// use runs fn with the plan open, or not at all once it is closing.
func (h *muxHold) use(fn func()) error {
	h.inUse.Lock()
	defer h.inUse.Unlock()
	if err := h.ctx.Err(); err != nil {
		return err
	}
	fn()
	return nil
}

type msgMuxChecked struct {
	seq     int
	req     muxRequest
	hold    *muxHold
	view    muxPlanView
	indexes map[string]*archive.ArchiveIndex
	err     error

	at      string // the row to go to
	stopped bool   // the check of what was matched by hand
}

// checkMux finds, pairs and probes the sources in the background. A plan
// already checked for the same sources is reused: only how the tracks are
// chosen or where the result goes changed.
func (m *Model) checkMux() tea.Cmd {
	req, ok := m.readMuxForm()
	if !ok {
		return nil
	}
	s := &m.mux
	s.err = ""
	s.seq++
	seq := s.seq
	status := new(atomic.Pointer[string])
	first := i18n.T("Looking for the files…")
	status.Store(&first)
	s.status = status
	s.phase = muxChecking
	s.req = req
	m.modalScroll = 0

	hold := s.hold
	s.hold = nil
	if hold != nil && s.key != req.key {
		s.matched = hold.plan.Matches()
		hold.cancel()
		hold = nil
	}
	if hold != nil {
		s.cancel = hold.cancel
		return func() tea.Msg {
			var view muxPlanView
			var err error
			uerr := hold.use(func() {
				hold.plan.SetTag(req.opts.Tag)
				hold.plan.SetOST(req.opts.IncludeOST, req.opts.OSTFormat)
				if err = hold.plan.Retrack(req.opts.Audio, req.opts.Subs); err == nil {
					hold.plan.FindOST(hold.ctx, func(t string) { status.Store(&t) })
					view = newMuxPlanView(hold.ctx, hold.plan, req)
				}
			})
			if err = errors.Join(err, uerr); err != nil {
				hold.cancel()
				return msgMuxChecked{seq: seq, err: err}
			}
			return msgMuxChecked{seq: seq, req: req, hold: hold, view: view}
		}
	}

	ctx, cancel := context.WithCancel(m.ctx)
	s.cancel = cancel
	picked, again := s.picked, s.pickKey == req.pickKey()
	req.opts.Matches = s.matched
	prepare := m.muxPrepare
	if prepare == nil {
		prepare = mux.Prepare
	}
	wg := &m.muxWG
	wg.Add(1) // until the plan is closed
	return func() tea.Msg {
		var mu sync.Mutex
		indexes := make(map[string]*archive.ArchiveIndex)
		opts := req.opts
		opts.OnStatus = func(t string) { status.Store(&t) }
		opts.Resolve.OnIndex = func(t string, idx *archive.ArchiveIndex) {
			mu.Lock()
			defer mu.Unlock()
			indexes[t] = idx
		}
		plan, err := prepare(ctx, opts)
		if err != nil {
			cancel()
			wg.Done()
			return msgMuxChecked{seq: seq, err: err}
		}
		h := newMuxHold(ctx, cancel, plan, wg.Done)
		var view muxPlanView
		uerr := h.use(func() {
			if err = plan.Analyze(ctx); err == nil {
				if again {
					plan.SetChoice(picked)
				}
				plan.FindOST(ctx, opts.OnStatus)
				view = newMuxPlanView(ctx, plan, req)
			}
		})
		if err = errors.Join(err, uerr); err != nil {
			cancel()
			return msgMuxChecked{seq: seq, err: err}
		}
		return msgMuxChecked{seq: seq, req: req, hold: h, view: view, indexes: indexes}
	}
}

func (m *Model) onMuxChecked(msg msgMuxChecked) {
	if len(msg.indexes) > 0 && m.peekCache == nil {
		m.peekCache = make(map[string]*archive.ArchiveIndex)
	}
	for t, idx := range msg.indexes {
		if idx != nil {
			m.peekCache[t] = idx
		}
	}
	s := &m.mux
	if msg.seq != s.seq {
		if msg.hold != nil {
			msg.hold.cancel() // cancelled or replaced meanwhile
		}
		return
	}
	s.cancel = nil
	hidden := m.modal != ModalMux
	if msg.err != nil {
		s.phase = muxForm
		s.err = msg.err.Error()
		m.modalScroll = 0
		if hidden {
			m.setToast(i18n.F("Merge: %s", s.err), true)
		}
		return
	}
	s.phase, s.picking, s.match, s.again = muxReview, false, nil, false
	s.hold, s.key, s.review, s.req = msg.hold, msg.req.key, msg.view, msg.req
	if msg.stopped {
		s.in[mfContainer].SetValue(msg.req.to[0])
		s.in[mfRemote].SetValue(msg.req.to[1])
	}
	if s.home.at(s.in[mfContainer], s.in[mfRemote]) < 0 { // else the key goes on to the next one, or back
		s.home.homes = msg.view.homes
	}
	s.cur = max(0, slices.IndexFunc(s.review.rows, func(r muxRow) bool { return msg.at != "" && r.id == msg.at }))
	if msg.stopped {
		m.setToast(i18n.T("Check cancelled"), false)
	} else if hidden {
		m.setToast(i18n.F("Merge checked (%s) · M shows it", nEpisodes(len(s.review.chosen()))), false)
	}
	if !hidden {
		m.modalScroll = 0
	}
}

func nEpisodes(n int) string {
	if n == 1 {
		return i18n.T("1 episode")
	}
	return i18n.F("%d episodes", n)
}

// --- What a plan will do ---

type muxRow struct {
	job    *mux.Job // nil for a file left out for lack of a pair
	id     string   // of its video, or of the file that was left out
	video  bool     // what was left out is a video
	file   string   // the name of either
	name   string
	ep     string // "S01E05", shown first: narrow screens cut the name
	reason string // why it is left out or can't be merged
	from   []muxFrom
	tracks string
	sync   string // delays measured from the audio
	notes  []string
	aside  []string              // what is only good to know
	exists bool                  // already saved by an earlier merge
	old    []crypto.TarEntryMeta // what it takes the place of in the container
	off    bool                  // unmarked by the user, or left out for a different cut
	unread bool                  // matched by hand after the check
	missed bool                  // something of it couldn't be read: r tries again
	byHand bool
}

func (r *muxRow) usable() bool { return r.job != nil && r.reason == "" }

// muxFrom is a file that an episode is merged from.
type muxFrom struct {
	role muxRole
	file string
}

func (f muxFrom) String() string { return f.label() + f.file }

// label is what the file is taken for, as said before its name.
func (f muxFrom) label() string {
	switch f.role {
	case muxAudio:
		return i18n.F("audio: %s", "")
	case muxSubs:
		return i18n.F("subtitles: %s", "")
	}
	return i18n.F("video: %s", "")
}

// muxLack is what the sources don't have, as told above the episodes.
type muxLack struct {
	says string
	some bool // others have it, which makes it a warning
}

type muxPlanView struct {
	rows     []muxRow
	tracks   [2][]mux.TrackGroup // by transfer.MuxTrackKind
	target   string              // folder or container the result goes to
	warnings []string
	lacks    []muxLack

	// Of the container that is already on the remote, if any.
	uploadedTo string                             // UploadTarget when it was looked for
	homes      []archive.Home                     // others that have the anime, if that one isn't there
	uploaded   *archive.ArchiveIndex              // what it has, when it is added to
	old        map[*mux.Job][]crypto.TarEntryMeta // of that, what gives way to each episode
	lost       int                                // files only it has, when it is replaced
	skipped    bool                               // as it is there, nothing is sent

	remotes *archive.UploadRoom // what the remotes of an upload have free
	told    bool                // the window keeps the row in focus on screen, no longer why it may not fit
}

// chosen returns the episodes that will be merged.
func (v *muxPlanView) chosen() []*mux.Job {
	var out []*mux.Job
	for i := range v.rows {
		if r := &v.rows[i]; r.usable() && !r.off {
			out = append(out, r.job)
		}
	}
	return out
}

// givesWay tells what the episodes that will be merged take the place of.
func (v *muxPlanView) givesWay() string {
	seen, size := make(map[string]bool), int64(0)
	for i := range v.rows {
		if r := &v.rows[i]; r.usable() && !r.off {
			for _, e := range r.old {
				if !seen[e.Path] {
					seen[e.Path] = true
					size += e.Size
				}
			}
		}
	}
	switch n := len(seen); n {
	case 0:
		return ""
	case 1:
		return i18n.F("In place of 1 older version (%s). The rest of the container stays", transfer.FormatBytes(size))
	default:
		return i18n.F("In place of %d older versions (%s). The rest of the container stays", n, transfer.FormatBytes(size))
	}
}

// newMuxPlanView keeps the marks of the rows of an earlier view of the plan.
func newMuxPlanView(ctx context.Context, plan *mux.Plan, req muxRequest, was ...muxRow) muxPlanView {
	v := muxPlanView{target: req.dest, warnings: slices.Clone(plan.Warnings), rows: was}
	if req.stream {
		v.checkUploaded(ctx, plan, req)
	}
	v.setRows(plan, req)
	return v
}

// checkUploaded looks for the container on the remote, to say what the upload
// will do to it.
func (v *muxPlanView) checkUploaded(ctx context.Context, plan *mux.Plan, req muxRequest) {
	ctx = once.With(ctx, &once.Memory{}) // the same folders are looked at for all of it
	v.uploadedTo = plan.UploadTarget(req.upload)
	warn := func(w string) { v.warnings = append(v.warnings, w) }
	found, err := plan.FindUploaded(ctx, req.upload)
	if err != nil {
		warn(err.Error())
	}
	if found != nil && req.ifExists == archive.IfExistsSkip {
		v.skipped = true
		warn(i18n.F("Exists on the remote already, nothing will be sent: %s", found.RemotePath))
		return
	}
	asked := make(chan *archive.UploadRoom, 1)
	go func() {
		r := plan.AskRoom(ctx, found, req.send(), req.space)
		r.AskOthers()
		asked <- r
	}()
	defer func() { v.remotes = <-asked }()
	if found == nil {
		if err == nil {
			v.homes = plan.FindHomes(ctx, req.upload, req.homes)
		}
		return
	}
	c, err := plan.CompareUploaded(ctx, *found, req.upload)
	if req.ifExists == archive.IfExistsReplace {
		w := i18n.F("Exists on the remote already and will be replaced: %s", found.RemotePath)
		if err == nil && len(c.Lost) > 0 {
			v.lost = len(c.Lost)
			w += i18n.F(". Only it has %d file(s), which are lost", v.lost)
		}
		warn(w)
		return
	}
	if err != nil {
		warn(err.Error())
		return
	}
	v.uploaded = c.Index
	if req.ifExists == archive.IfExistsUpgrade {
		var why string
		if v.old, why = plan.Outdated(ctx, v.uploaded); why != "" {
			warn(why)
		}
	}
	warn(i18n.F("Exists on the remote already; what is missing will be added: %s", found.RemotePath))
}

// setRows lists what plan does with each episode, keeping the user's marks.
func (v *muxPlanView) setRows(plan *mux.Plan, req muxRequest) {
	off := make(map[*mux.Job]bool)
	for _, r := range v.rows {
		if !r.unread && !r.missed || r.off { // what checking finds out may leave it out
			off[r.job] = r.off
		}
	}
	// An episode whose sync changes partway starts unmarked: no delay fits
	// all of it. The user's marks stay.
	isOff := func(j *mux.Job) bool {
		if was, ok := off[j]; ok {
			return was
		}
		return j.DifferentCut() != ""
	}
	v.rows = nil
	if req.stream {
		v.target = plan.UploadTarget(req.upload) // may follow the tracks too
	}
	for kind := range v.tracks {
		v.tracks[kind] = plan.TrackGroups(transfer.MuxTrackKind(kind))
	}
	some := make(map[int]bool) // the episodes that lack what others have
	for _, l := range plan.Lacks() {
		v.lacks = append(v.lacks, muxLack{l.Tell(plan.Episodes(l.Jobs)), !l.Everywhere()})
		for _, i := range l.Jobs {
			some[i] = some[i] || !l.Everywhere()
		}
	}
	for i, p := range plan.Pairs() {
		j := plan.Jobs[i]
		r := muxRow{job: j, id: j.ID(), file: p.Video, unread: !j.Checked(), missed: j.Missed(), byHand: plan.ByHand(j.ID()), name: p.Rel, ep: p.Episode, tracks: j.Tracks(), sync: j.Sync(), notes: j.Notes(), aside: j.Remarks(), off: isOff(j), from: []muxFrom{{muxVideo, p.Video}}}
		for _, a := range p.Audio {
			r.from = append(r.from, muxFrom{muxAudio, a})
		}
		for _, sub := range p.Subs {
			r.from = append(r.from, muxFrom{muxSubs, sub})
		}
		if some[i] {
			r.aside = append(j.Lacks(), r.aside...)
		}
		if j.Err != nil {
			r.reason = j.Err.Error()
		}
		if req.stream {
			// Another choice of tracks may name the container differently.
			if v.uploaded != nil && v.uploadedTo == v.target {
				r.exists, r.old = j.UploadedAs(v.uploaded) != "", v.old[j]
			}
		} else {
			dst, exists := j.Destination(req.dest)
			r.name = path.Join(path.Dir(p.Rel), lastSeg(strings.ReplaceAll(dst, "\\", "/")))
			r.exists = exists
		}
		v.rows = append(v.rows, r)
	}
	for _, u := range plan.Unpaired {
		v.rows = append(v.rows, muxRow{id: u.ID, video: u.Video, file: u.Name, name: u.Name, ep: u.Episode, reason: u.Reason})
	}
}

// muxTrackRow is a row of the track list.
type muxTrackRow struct {
	kind transfer.MuxTrackKind
	mux.TrackGroup
}

func (v *muxPlanView) trackRows() []muxTrackRow {
	var out []muxTrackRow
	for kind, groups := range v.tracks {
		for _, g := range groups {
			out = append(out, muxTrackRow{transfer.MuxTrackKind(kind), g})
		}
	}
	return out
}

// muxSpace tells whether what the marked episodes take fits: in the temporary
// folder and on the remotes for an upload, or else where they go. need is about
// how much is still to be sent, or written there.
func (m *Model) muxSpace() (need int64, warning string, err error) {
	s := &m.mux
	if s.hold == nil || m.room.seen == nil || s.review.skipped {
		return 0, "", nil // the job looks for itself
	}
	plan := s.hold.plan
	all := plan.Jobs
	plan.Jobs = s.review.chosen()
	defer func() { plan.Jobs = all }()
	if !s.req.stream {
		opts := mux.DownloadOptions{DestDir: s.req.dest, Force: s.req.force}
		warning, err = plan.CheckDownload(m.room.seen.room, opts)
		return plan.DownloadBytes(opts), warning, err
	}
	warning, err = plan.CheckSpace(m.room.seen.room, s.req.tempRemote, s.review.uploaded, s.review.remotes)
	return plan.UploadBytes(s.review.uploaded), warning, err
}

// muxOST says what goes along of the OST with the marked episodes.
func (m *Model) muxOST() string {
	s := &m.mux
	if s.hold == nil || s.review.skipped {
		return ""
	}
	plan := s.hold.plan
	all := plan.Jobs
	plan.Jobs = s.review.chosen()
	defer func() { plan.Jobs = all }()
	if s.req.stream {
		return plan.AboutOST(plan.SongsToSend(s.review.uploaded))
	}
	return plan.AboutOST(plan.SongsToSave(s.req.dest))
}

// muxFits says that need bytes fit, once muxSpace found nothing against it.
func (m *Model) muxFits(need int64) (string, lipgloss.Style) {
	here := m.room.seen.room
	remotes := m.mux.review.remotes
	if !m.mux.req.stream || remotes == nil {
		fits := roomSeen{room: here, need: need, upTo: true, about: true}
		return fits.line()
	}
	about := i18n.F("it takes about %s", transfer.FormatBytes(need))
	var room []string
	if here.Bytes >= 0 {
		room = append(room, i18n.F("here there is room for %s (temporary files)", transfer.FormatBytes(here.Bytes)))
	}
	if remote, free := remotes.Free(); free >= 0 {
		room = append(room, i18n.F("on %s there are %s free", remote, transfer.FormatBytes(free)))
	}
	if len(room) == 0 {
		return i18n.F("? Unknown free space: %s", about), styleMuted
	}
	return i18n.F("✓ It fits: %s; %s", about, strings.Join(room, i18n.T(", and "))), styleGreen
}

// startMux queues the merge of the marked episodes and empties the form.
func (m *Model) startMux() {
	s := &m.mux
	jobs := s.review.chosen()
	if s.hold == nil || len(jobs) == 0 {
		m.setToast(i18n.T("No episode to merge"), true)
		return
	}
	if _, _, err := m.muxSpace(); err != nil {
		s.review.told = false
		m.setToast(err.Error(), true)
		return
	}
	hold, req := s.hold, s.req
	s.keepPicks()
	s.hold = nil
	hold.plan.Jobs = jobs

	root, _, _ := strings.Cut(jobs[0].Rel, "/")
	label := "↓ Mux " + root
	if req.stream {
		label = "↑ Mux " + nonEmptyStr(req.upload.ContainerName, root)
	}
	job := m.enqueueJob("mux", label, func(ctx context.Context, j *TransferJob) {
		// The next job in the queue gets the disk and the network this one
		// was using.
		defer func() {
			hold.cancel()
			<-hold.closed
		}()
		var err error
		if uerr := hold.use(func() { err = runMux(ctx, hold.plan, req, j.Tracker) }); uerr != nil {
			err = uerr
		}
		if err == nil && req.stream {
			m.noteReplaced(j, hold.plan.Replaced())
		}
		if err != nil {
			if st := j.Tracker.Snapshot().Stage; st != transfer.StageError && st != transfer.StageCancelled {
				j.Tracker.SetError(err)
			}
		}
	})
	// A job taken off the queue never runs: its plan is closed here.
	m.jobsMu.Lock()
	job.uses = slices.Concat(s.src[:]...)
	cancel := job.Cancel
	job.Cancel = func() {
		cancel()
		hold.cancel()
	}
	m.jobsMu.Unlock()

	if m.settings.MuxUpload != req.stream || m.settings.MuxTag != req.opts.Tag {
		m.settings.MuxUpload, m.settings.MuxTag = req.stream, req.opts.Tag
		m.saveSettings("")
	}
	s.last = s.src
	s.src = [muxRoles][]string{}
	s.hand = nil
	s.phase = muxForm
	s.review = muxPlanView{}
	s.force, s.ifExists, s.put = false, muxIfExists[0].value, ""
	for _, f := range []muxField{mfAudioDelay, mfSubsDelay, mfContainer} { // they belong to these sources
		s.in[f].SetValue("")
	}
	s.sourcesChanged()
	m.modal = ModalNone
	m.tab = TabTransfers
}

func runMux(ctx context.Context, plan *mux.Plan, req muxRequest, tracker *transfer.Tracker) error {
	if req.stream {
		opts := req.send()
		opts.Tracker = tracker
		_, err := plan.Stream(ctx, opts)
		return err
	}
	res, err := plan.Download(ctx, mux.DownloadOptions{DestDir: req.dest, Force: req.force, Tracker: tracker})
	if err == nil && len(res.Failed) > 0 {
		f := res.Failed[0]
		err = i18n.Errorf("%d of %d not merged: %s: %w", len(res.Failed), len(plan.Jobs), path.Base(f.Name), f.Err)
	}
	return err
}

// --- Keys ---

func (m *Model) handleMuxKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.mux
	switch s.phase {
	case muxChecking:
		switch msg.String() {
		case "esc", "q":
			m.closeMux()
		case "x", "delete":
			if s.again { // it answers with the matches as they were
				s.cancel()
				return m, nil
			}
			m.stopMux()
			m.setToast(i18n.T("Check cancelled"), false)
		}
		return m, nil
	case muxReview:
		return m, m.handleMuxListKey(msg.String())
	}
	if s.typing || s.naming {
		return m, m.handleMuxTyping(msg)
	}

	key := msg.String()
	switch key {
	case "esc":
		m.closeMux()
		return m, nil
	case "tab", "down":
		s.moveFocus(1)
		return m, nil
	case "shift+tab", "up":
		s.moveFocus(-1)
		return m, nil
	}
	if role, ok := s.focus.role(); ok {
		m.handleMuxSourceKey(role, key)
		return m, nil
	}
	if key == "enter" {
		return m, m.checkMux()
	}
	if in := s.in[s.focus]; in != nil {
		if s.focus == mfRemote && (key == "left" || key == "right") && cycleRemote(in, key, m.destinations()) {
			return m, nil
		}
		if s.focus == mfContainer && key == editKey && editAuto(in, m.muxContainer(), &s.put) {
			return m, nil
		}
		prev := *in
		next, cmd := in.Update(msg)
		if (s.focus == mfAudioDelay || s.focus == mfSubsDelay) && !reDelay.MatchString(next.Value()) {
			next = prev
		}
		*in = next
		return m, cmd
	}
	if s.focus == mfPreset && m.handleMuxPresetKey(key) {
		return m, nil
	}
	if len(s.hand) > 0 && (key == "v" || key == "a" || key == "l") {
		m.handleMuxSourceKey(muxVideo, key)
		return m, nil
	}
	switch key {
	case "j":
		s.moveFocus(1)
	case "k":
		s.moveFocus(-1)
	case "q":
		m.closeMux()
	case " ", "left", "right", "h", "l":
		switch s.focus {
		case mfAudioKeep:
			s.keep[muxAudio] = !s.keep[muxAudio]
		case mfSubsKeep:
			s.keep[muxSubs] = !s.keep[muxSubs]
		case mfJoint:
			s.setJoint(!s.joint)
			s.sourcesChanged()
		case mfOutput:
			s.stream = !s.stream
		case mfForce:
			s.force = !s.force
		case mfIfExists:
			step := 1
			if key == "left" || key == "h" {
				step = -1
			}
			s.ifExists = muxIfExists.next(s.ifExists, step)
		case mfCovers:
			s.covers = !s.covers
		case mfOST:
			s.ost = !s.ost
		case mfCheck:
			if key == " " {
				return m, m.checkMux()
			}
		}
	}
	return m, nil
}

// handleMuxPresetKey handles the keys of the preset row, and reports whether
// key was one.
func (m *Model) handleMuxPresetKey(key string) bool {
	s := &m.mux
	switch key {
	case "left", "right":
		list := append([]config.MuxPreset{{}}, m.settings.AllMuxPresets()...)
		i := max(0, slices.IndexFunc(list, func(p config.MuxPreset) bool { return strings.EqualFold(p.Name, s.preset) }))
		step := 1
		if key == "left" {
			step = len(list) - 1
		}
		s.usePreset(list[(i+step)%len(list)])
		m.settings.MuxPreset = s.preset
		m.saveSettings("")
	case " ", "e":
		s.details = s.preset != "" && !s.details
	case "s":
		s.naming = true
		s.nameIn.SetValue(s.preset)
		s.nameIn.CursorEnd()
		s.nameIn.Focus()
	case "x", "delete":
		if !m.settings.DeleteMuxPreset(s.preset) {
			m.setToast(i18n.T("Only saved ones can be deleted"), true)
			break
		}
		name := s.preset
		p, _ := m.settings.FindMuxPreset(name) // one that comes with the program is back as it was
		s.usePreset(p)
		m.settings.MuxPreset = s.preset
		m.saveSettings(i18n.F("Preset deleted: %s", name))
	default:
		return false
	}
	return true
}

// muxKeys says what can be done on the row in focus of the form, or with the pairs.
func (m *Model) muxKeys() [][2]string {
	s := &m.mux
	if s.phase == muxReview && s.match != nil {
		return s.match.keys()
	}
	if s.phase == muxReview && !s.picking {
		var out [][2]string
		if slices.ContainsFunc(s.review.rows, func(r muxRow) bool { return r.usable() }) {
			does := i18n.T("merges")
			switch {
			case s.review.unread() > 0:
				does = i18n.T("checks what was matched by hand")
			case s.req.stream:
				does = i18n.T("sends")
			}
			out = [][2]string{{"Enter", does}, {i18n.T("Space"), i18n.T("takes this one, or leaves it")}, {"a", i18n.T("takes all, or none")}}
		}
		if slices.ContainsFunc(s.review.rows, func(r muxRow) bool { return r.job != nil }) {
			out = append(out, [2]string{"t", i18n.T("chooses the tracks")})
		}
		if s.review.missed() > 0 {
			out = append(out, [2]string{"r", i18n.T("reads again what couldn't be read")})
		}
		if _, does := s.homeOffer(); does != "" {
			out = append(out, [2]string{homeLetter, does})
		}
		if len(s.review.rows) > 0 {
			out = append(out, [2]string{"m", i18n.T("matches this one by hand")})
		}
		return out
	}
	if s.phase != muxForm || s.typing || s.naming || s.in[s.focus] != nil {
		return nil
	}
	of, isSource := s.focus.role()
	var out [][2]string
	add := func(key, what string) { out = append(out, [2]string{key, what}) }
	switch {
	case isSource && len(s.hand) > 0:
		add("Enter", i18n.T("uses what is in hand"))
		add("+", i18n.T("adds a path typed by hand"))
	case isSource:
		add("Enter", i18n.T("adds a path typed by hand"))
	case s.focus == mfPreset:
		add("←→", i18n.T("changes the preset"))
		add(i18n.T("Space"), i18n.T("shows what it takes, to change it"))
		add("s", i18n.T("saves a preset"))
		add("x", i18n.T("deletes the preset"))
		add("Enter", i18n.T("checks the matches"))
	case s.focus == mfCheck:
		add("Enter", i18n.T("checks the matches"))
	default:
		add(i18n.T("Space"), i18n.T("changes it"))
		add("Enter", i18n.T("checks the matches"))
	}
	if len(s.hand) > 0 {
		add("v", i18n.T("takes the video from what is in hand"))
		add("a", i18n.T("takes the audio from what is in hand"))
		add("l", i18n.T("takes the subtitles from what is in hand"))
	}
	if isSource && len(s.hand) > 1 {
		add("←→", i18n.T("picks one of those in hand"))
	}
	if isSource && len(s.src[of]) > 0 {
		add("x", i18n.T("takes the last source off"))
	}
	if isSource && s.empty() && len(s.last[muxVideo]) > 0 {
		add("r", i18n.T("repeats the last sources"))
	}
	return out
}

// saveMuxPreset saves what the form takes from the sources as a preset.
func (m *Model) saveMuxPreset(name string) {
	s := &m.mux
	if name = strings.TrimSpace(name); name == "" {
		return
	}
	p := s.rules()
	p.Name = name
	m.settings.SetMuxPreset(p)
	m.settings.MuxPreset = name
	s.preset, s.details = name, false
	s.sourcesChanged()
	m.saveSettings(i18n.F("Preset saved: %s", name))
}

// reDelay matches the start of a list of delays: "500" or "0, -500".
var reDelay = regexp.MustCompile(`^(?:-?\d*[,; ]+)*-?\d*$`)

// handleMuxSourceKey handles the keys of a role's row.
func (m *Model) handleMuxSourceKey(role muxRole, key string) {
	s := &m.mux
	switch key {
	case "enter", " ":
		if len(s.hand) == 0 {
			s.startTyping()
			return
		}
		m.useMuxHand(role)
	case "v", "a", "l": // straight to a role, wherever the focus is
		f := map[string]muxField{"v": mfVideo, "a": mfAudio, "l": mfSubs}[key]
		if f == mfSubs && s.joint {
			f = mfAudio
		}
		s.setFocus(f)
		role, _ = f.role()
		m.handleMuxSourceKey(role, "enter")
	case "+":
		s.startTyping()
	case "x", "delete", "backspace": // the last one added
		if groups := mux.Sources(s.src[role]); len(groups) > 0 {
			for _, r := range s.linked(role) {
				s.src[r] = slices.Concat(groups[:len(groups)-1]...)
			}
		}
		s.sourcesChanged()
	case "left":
		if n := len(s.hand); n > 1 {
			s.handAt = (s.handAt + n) % (n + 1)
		}
	case "right":
		if n := len(s.hand); n > 1 {
			s.handAt = (s.handAt + 1) % (n + 1)
		}
	case "r":
		if s.empty() {
			for r := range s.src {
				s.src[r] = slices.Clone(s.last[r])
			}
			s.setJoint(s.joint)
			s.sourcesChanged()
			if !s.empty() {
				s.setFocus(mfCheck)
			}
		}
	case "j":
		s.moveFocus(1)
	case "k":
		s.moveFocus(-1)
	case "q":
		m.closeMux()
	}
}

func (s *muxState) startTyping() {
	s.typing = true
	s.typeIn.SetValue("")
	s.typeIn.Focus()
}

func (m *Model) handleMuxTyping(msg tea.KeyMsg) tea.Cmd {
	s := &m.mux
	if s.naming {
		switch msg.String() {
		case "esc":
			s.naming = false
			return nil
		case "enter":
			s.naming = false
			m.saveMuxPreset(s.nameIn.Value())
			return nil
		}
		var cmd tea.Cmd
		s.nameIn, cmd = s.nameIn.Update(msg)
		return cmd
	}
	switch msg.String() {
	case "esc":
		s.typing = false
		return nil
	case "enter":
		s.typing = false
		if t := muxSources([]string{paths.NormalizeTargetLine(s.typeIn.Value())}); len(t) > 0 {
			role, _ := s.focus.role()
			m.addMuxSource(role, t)
		}
		return nil
	}
	var cmd tea.Cmd
	s.typeIn, cmd = s.typeIn.Update(msg)
	return cmd
}

// useMuxHand gives what is at hand to role, or takes it back when role
// already has it.
func (m *Model) useMuxHand(role muxRole) {
	s := &m.mux
	hand := s.handTargets()
	has := func(t string) bool { return slices.Contains(s.src[role], t) }
	if !slices.ContainsFunc(hand, func(t string) bool { return !has(t) }) {
		for _, r := range s.linked(role) {
			s.src[r] = slices.DeleteFunc(slices.Clone(s.src[r]), func(t string) bool { return slices.Contains(hand, t) })
		}
		s.sourcesChanged()
		return
	}
	if !m.addMuxSource(role, hand) {
		return
	}
	// Used marks would otherwise be at hand again for the next source.
	if s.handMark {
		for _, t := range hand {
			delete(m.selected, t)
		}
	}
	if s.handPeek {
		m.peekSelected = make(map[string]bool)
	}
}

// addMuxSource adds targets to role and moves on to the next row.
func (m *Model) addMuxSource(role muxRole, targets []string) bool {
	s := &m.mux
	if role == muxVideo {
		for _, r := range []muxRole{muxAudio, muxSubs} {
			s.src[r] = slices.DeleteFunc(slices.Clone(s.src[r]), func(t string) bool { return slices.Contains(targets, t) })
		}
	} else if slices.ContainsFunc(targets, func(t string) bool { return slices.Contains(s.src[muxVideo], t) }) {
		m.setToast(i18n.T("That is the source of the video already"), true)
		return false
	}
	for _, r := range s.linked(role) {
		for _, t := range targets {
			if !slices.Contains(s.src[r], t) {
				s.src[r] = append(slices.Clone(s.src[r]), t)
			}
		}
	}
	s.sourcesChanged()
	if role == muxVideo || s.joint || (s.preset != "" && !s.details) {
		s.nextFocus(false)
	} else {
		s.moveFocus(1) // to its languages
	}
	return true
}

// handleMuxListKey handles the keys of the pairs, or of the track list that
// is open over them.
func (m *Model) handleMuxListKey(key string) tea.Cmd {
	switch {
	case m.mux.match != nil:
		m.handleMuxMatchKey(key)
	case m.mux.picking:
		m.handleMuxPickKey(key)
	default:
		return m.handleMuxReviewKey(key)
	}
	return nil
}

func (m *Model) handleMuxReviewKey(key string) tea.Cmd {
	s := &m.mux
	n := len(s.review.rows)
	s.review.told = true
	switch key {
	case "esc", "backspace", "left", "h", "q":
		s.phase = muxForm
		s.setFocus(mfCheck)
		m.modalScroll = 0
	case "up", "k":
		s.cur = max(0, s.cur-1)
	case "down", "j":
		s.cur = min(max(0, n-1), s.cur+1)
	case "pgup":
		s.cur = max(0, s.cur-8)
	case "pgdown":
		s.cur = min(max(0, n-1), s.cur+8)
	case "g", "home":
		s.cur = 0
	case "G", "end":
		s.cur = max(0, n-1)
	case " ":
		switch {
		case s.cur >= n:
		case s.review.rows[s.cur].usable():
			s.review.rows[s.cur].off = !s.review.rows[s.cur].off
		case s.review.rows[s.cur].job == nil:
			m.matchByHand()
		}
	case "m", "M":
		m.matchByHand()
	case "a":
		off := len(s.review.chosen()) > 0
		for i := range s.review.rows {
			s.review.rows[i].off = off
		}
	case homeLetter, homeKey:
		return m.muxHome()
	case "r":
		if s.hold != nil && s.review.missed() > 0 {
			return m.readMissed()
		}
	case "t":
		if len(s.review.trackRows()) > 0 {
			s.picking, s.pickCur, m.modalScroll = true, 0, 0
		}
	case "enter":
		if s.hold != nil && s.review.unread() > 0 {
			return m.checkByHand()
		}
		if len(s.review.chosen()) == 0 && s.cur < n && s.review.rows[s.cur].job == nil {
			m.matchByHand()
			return nil
		}
		if n := m.mux.review.lost; n > 0 {
			m.openConfirm(confirmState{
				title:    i18n.T("Replace the container?"),
				lines:    []string{i18n.F("%d file(s) are only in the container that is on the remote, and are lost.", n)},
				yesLabel: i18n.T("Replace"),
				danger:   true,
				onYes: func() tea.Cmd {
					m.startMux()
					return nil
				},
			})
			return nil
		}
		m.startMux()
	}
	return nil
}

// handleMuxPickKey handles the list of tracks, where each one is put in or
// left out of every episode at once.
func (m *Model) handleMuxPickKey(key string) {
	s := &m.mux
	rows := s.review.trackRows()
	last := max(0, len(rows)-1)
	change := func(fn func(p *mux.Plan, r muxTrackRow)) {
		if s.hold == nil || s.pickCur >= len(rows) {
			return
		}
		_ = s.hold.use(func() {
			fn(s.hold.plan, rows[s.pickCur])
			s.review.setRows(s.hold.plan, s.req)
		})
	}
	switch key {
	case "esc", "backspace", "left", "h", "q", "enter", "t":
		s.picking, m.modalScroll = false, 0
	case "up", "k":
		s.pickCur = max(0, s.pickCur-1)
	case "down", "j":
		s.pickCur = min(last, s.pickCur+1)
	case "pgup":
		s.pickCur = max(0, s.pickCur-8)
	case "pgdown":
		s.pickCur = min(last, s.pickCur+8)
	case "g", "home":
		s.pickCur = 0
	case "G", "end":
		s.pickCur = last
	case " ", "x":
		change(func(p *mux.Plan, r muxTrackRow) { p.ToggleTrack(r.kind, r.TrackID) })
	case "d", "p":
		change(func(p *mux.Plan, r muxTrackRow) { p.SetDefaultTrack(r.kind, r.TrackID) })
	}
}

// --- Rendering ---

// muxChip is the header reminder that sources were gathered.
func (m *Model) muxChip(w int) string {
	s := &m.mux
	state := ""
	switch {
	case s.phase == muxChecking:
		state = m.spin()
	case s.phase == muxReview:
		state = glyphOK
	case s.empty():
		return ""
	default:
		for r := range s.src {
			if len(s.src[r]) > 0 {
				state += [muxRoles]string{"V", "A", "L"}[r]
			}
		}
	}
	name := " mux "
	if w < 46 {
		name = " M:"
	}
	return lipgloss.NewStyle().Bold(true).Foreground(colorText).Background(colorAccentDim).Render(name + state + " ")
}

// muxLabel names a source, with enough of its path to tell a season folder's
// anime.
func (m *Model) muxLabel(t string) string {
	badge, name, _ := paths.FormatTargetDisplay(t)
	pt := paths.ParseTarget(t)
	switch {
	case pt.Kind == paths.TargetNyaa:
		name = m.targetName(t)
	case pt.Kind != paths.TargetRemotePartial:
		full := strings.TrimRight(strings.ReplaceAll(nonEmptyStr(pt.LocalPath, pt.AnitsuPath), "\\", "/"), "/")
		if parent := path.Base(path.Dir(full)); parent != "." && parent != "/" {
			name = parent + "/" + path.Base(full)
		}
	}
	return badge + " " + name
}

func (m *Model) viewMuxModal(w, h, boxW, innerW int) string {
	switch m.mux.phase {
	case muxChecking:
		return m.viewMuxChecking(w, h, boxW, innerW)
	case muxReview:
		if m.mux.picking {
			return m.viewMuxPick(w, h, boxW, innerW)
		}
		return m.viewMuxReview(w, h, boxW, innerW)
	}
	return m.viewMuxForm(w, h, boxW, innerW)
}

const muxTitle i18n.Text = "Join tracks (mux)"

// wrapped renders prose in st, in at most maxLines lines (0: all) of innerW.
func wrapped(st lipgloss.Style, text string, innerW, maxLines int) []string {
	out := strings.Split(wrapWords(text, innerW), "\n")
	if maxLines > 0 {
		out = capLines(out, maxLines, innerW)
	}
	for i, l := range out {
		out[i] = st.Render(l)
	}
	return out
}

func (m *Model) viewMuxForm(w, h, boxW, innerW int) string {
	s := &m.mux
	var lines []string
	if s.err != "" {
		lines = append(append(lines, wrapped(styleRed, glyphErr+" "+s.err, innerW, 6)...), "")
	}

	// What Enter would use.
	hand := s.handTargets()
	of, isSource := s.focus.role()
	tips := func(text string) string { // of keys that only sources have
		if isSource {
			text = tapHint(text)
		}
		return styleDim.Render(text)
	}
	switch {
	case len(hand) == 1:
		head := styleCyan.Render(i18n.T("In hand:"))
		if len(s.hand) > 1 {
			text := i18n.F("In hand ‹%d/%d›:", s.handAt, len(s.hand))
			if head = styleCyan.Render(text); isSource {
				head = tapSides(styleCyan, text, 0)
			}
		}
		lines = append(lines, head)
		lines = append(lines, wrapped(styleRowNormal, m.muxLabel(hand[0]), innerW, 3)...)
	case len(hand) > 1:
		lines = append(lines, styleCyan.Render(i18n.F("In hand: %d marked", len(hand))),
			tips(i18n.T("←→ picks just one")))
	case s.ret == ModalCompare:
		lines = append(lines, wrapped(styleDim, i18n.T("Sources chosen in the comparison. Esc goes back to it."), innerW, 0)...)
	default:
		lines = append(lines, wrapped(styleDim, i18n.T("Open with M on an item of another tab to use it as a source, or type one with +."), innerW, 0)...)
		if s.empty() && len(s.last[muxVideo]) > 0 {
			lines = append(lines, tips(i18n.T("r repeats the last sources")))
		}
	}
	lines = append(lines, "")

	keep := inView{first: -1, top: s.focus == s.fields()[0]}
	add := func(f muxField, text string) {
		st, mark := styleMuted, "  "
		if f == s.focus {
			st, mark = styleAccent, "› "
			keep.first, keep.last = len(lines), len(lines)
		}
		tap := f.tap()
		if f == mfContainer && canEditAuto(*s.in[f], m.muxContainer()) {
			tap = editKey
		}
		lines = append(lines, tapRow(int(f), tap)+st.Render(mark+text))
	}
	check := func(on bool, text string) string {
		if on {
			return "[✓] " + text
		}
		return "[ ] " + text
	}
	inline := func(f muxField, text string) {
		in := s.in[f]
		in.Width = max(6, innerW-ansi.StringWidth(text)-3)
		add(f, text)
		lines[len(lines)-1] += inputView(*in)
	}
	below := func(f muxField, text string) {
		in := s.in[f]
		in.Width = max(12, innerW-3)
		add(f, text)
		lines = append(lines, "  "+inputView(*in))
	}
	source := func(f muxField, name, none string) {
		role, _ := f.role()
		add(f, name)
		src := mux.Sources(s.src[role])
		if len(src) == 0 {
			lines = append(lines, styleDim.Render("  – "+none))
		}
		perItem := 1
		if f == s.focus {
			perItem = 3
		}
		for i, group := range src {
			if i == 5 && len(src) > 6 {
				lines = append(lines, styleMuted.Render(i18n.F("    and %d more", len(src)-i)))
				break
			}
			label, tail := m.muxLabel(group[0]), ""
			if len(group) > 1 {
				tail = fmt.Sprintf(" +%d", len(group)-1)
			}
			if len(src) > 1 && role != muxVideo {
				label = fmt.Sprintf("%d. %s", i+1, label) // the order of the delays
			}
			if perItem == 1 {
				label = truncW(label, innerW-4-len(tail))
			}
			label += tail
			for li, l := range capLines(wrapName(label, innerW-4), perItem, innerW-4) {
				mark := "    "
				if li == 0 {
					mark = styleGreen.Render("  " + glyphOK + " ")
				}
				lines = append(lines, mark+styleRowNormal.Render(l))
			}
		}
		if f == s.focus && s.typing {
			s.typeIn.Width = max(12, innerW-5)
			lines = append(lines, styleAccent.Render("  + ")+inputView(s.typeIn))
			keep.first = len(lines) - 1
		}
	}

	for _, f := range s.fields() {
		switch f {
		case mfPreset:
			name := i18n.T("none##tracks")
			rules := s.rules()
			if s.preset != "" {
				name = s.preset
				if saved, ok := m.settings.FindMuxPreset(s.preset); ok && !saved.Equal(rules) {
					name += "*" // changed since
				}
			}
			if s.naming {
				s.nameIn.Width = max(6, innerW-16)
				add(f, i18n.T("Save as: "))
				lines[len(lines)-1] += inputView(s.nameIn)
			} else {
				add(f, i18n.F("Preset: ‹ %s ›", name))
			}
			if s.preset != "" && !s.details {
				for _, l := range wrapped(styleDim, mux.DescribePreset(rules), innerW-2, 0) {
					lines = append(lines, "  "+l)
				}
			}
			lines = append(lines, "")
		case mfVideo:
			source(f, i18n.T("Video"), i18n.T("choose the source"))
		case mfAudio:
			if s.joint {
				source(f, i18n.T("Audio and subtitles"), i18n.T("choose the source"))
			} else {
				source(f, i18n.T("Audio"), i18n.T("the video's own##audio"))
			}
		case mfSubs:
			source(f, i18n.T("Subtitles"), i18n.T("the video's own##subtitles"))
		case mfAudioLang, mfSubsLang:
			if s.joint {
				title := i18n.T("Audio")
				if f == mfSubsLang {
					title = i18n.T("Subtitles")
				}
				lines = append(lines, styleMuted.Render("  "+title))
			}
			inline(f, i18n.T("  Languages: "))
		case mfAudioKeepLang, mfSubsKeepLang:
			inline(f, i18n.T("    From the video: "))
		case mfAudioDefault, mfSubsDefault:
			inline(f, i18n.T("  Default: "))
		case mfJoint:
			add(f, check(s.joint, i18n.T("Same source for both")))
		case mfAudioDelay, mfSubsDelay:
			role := muxAudio
			if f == mfSubsDelay {
				role = muxSubs
			}
			label := i18n.T("  Delay (ms): ")
			hint := i18n.T("    Empty: measured by the audio, per episode. 0: none")
			if n := len(mux.Sources(s.src[role])); n > 1 {
				label = i18n.T("  Delays (ms): ")
				hint = i18n.F("    Empty: measured by the audio, per episode. Or 1 for all, or %d (1 per source); 0: none", n)
			}
			inline(f, label)
			if s.focus == f {
				lines = append(lines, wrapStyled(styleDim.Render(hint), innerW)...)
			}
		case mfAudioKeep:
			add(f, "  "+check(s.keep[muxAudio], i18n.T("Keep the video's##audio")))
		case mfSubsKeep:
			add(f, "  "+check(s.keep[muxSubs], i18n.T("Keep the video's##subtitles")))
		case mfOutput:
			lines = append(lines, rowsEnd)
			out := i18n.T("save to a folder")
			if s.stream {
				out = i18n.T("send .tar.enc")
			}
			add(f, i18n.F("Output: ‹ %s ›", out))
		case mfDest:
			below(f, i18n.T("Folder:"))
		case mfForce:
			add(f, check(s.force, i18n.T("Do merged ones again")))
		case mfRemote:
			below(f, m.destinationLabel())
			if hint := m.destinationHint(*s.in[f]); s.focus == f && hint != "" {
				lines = append(lines, styleDim.Render("    "+hint))
			}
		case mfContainer:
			auto := m.muxContainer()
			label := containerLabel(*s.in[f], auto)
			add(f, label)
			if s.focus == f {
				lines[len(lines)-1] += editHint(*s.in[f], auto, label, innerW)
			}
			s.in[f].Width = max(12, innerW-3)
			for _, l := range containerView(*s.in[f], auto) {
				lines = append(lines, "  "+l)
			}
		case mfUploadPass:
			below(f, i18n.T("Password of the upload:"))
		case mfIfExists:
			row, hint := muxIfExists.row(s.ifExists)
			add(f, row)
			if s.focus == f {
				lines = append(lines, styleDim.Render("    "+hint))
			}
		case mfSourcePass:
			below(f, i18n.T("Password of the .tar.enc sources:"))
		case mfTag:
			inline(f, i18n.T("Tag in the name: "))
		case mfCovers:
			add(f, check(s.covers, i18n.T("Include covers")))
		case mfOST:
			ost := i18n.T("Include the OST")
			if format := m.ostFormat(); format != "" {
				ost = i18n.F("Include the OST in %s", format)
			}
			add(f, check(s.ost, ost))
			if s.focus == f && m.isPublicOnlyMode() {
				lines = append(lines, wrapStyled(styleDim.Render("    "+i18n.T("It comes from Anitsu, and needs a login there")), innerW)...)
			}
		case mfCheck:
			lines = append(lines, rowsEnd)
			add(f, i18n.T("▶ Check the matches"))
		}
		if f == s.focus {
			keep.last = len(lines) - 1
		}
	}

	wide := innerW >= 56
	hint := i18n.T("↵ Check · ↑↓ · Esc")
	switch {
	case s.typing:
		hint = i18n.T("↵ Add · Esc Cancel")
	case isSource && len(hand) > 0 && wide:
		hint = i18n.T("Enter Add up · v/a/l Video/audio/subs · + Type · Esc")
	case isSource && len(hand) > 0:
		hint = i18n.T("↵ Use · v/a/l · + · Esc")
	case isSource && len(s.src[of]) > 0:
		hint = i18n.T("↵ Type · x Remove · Esc")
	case isSource:
		hint = i18n.T("↵ Type · Esc")
	case s.naming:
		hint = i18n.T("↵ Save · Esc Cancel")
	case s.focus == mfPreset && wide:
		hint = i18n.T("←→ Change · Space Adjust · s Save · x Delete · Esc")
	case s.focus == mfPreset:
		hint = i18n.T("←→ · ␣ Adjust · s Save · Esc")
	case s.focus == mfCheck && len(hand) > 0:
		hint = i18n.T("↵ Check · v/a/l Use · Esc")
	case s.focus == mfOutput, s.focus == mfAudioKeep, s.focus == mfSubsKeep, s.focus == mfJoint, s.focus == mfForce, s.focus == mfIfExists, s.focus == mfCovers, s.focus == mfOST:
		hint = i18n.T("␣ Change · ↵ Check · Esc")
	}
	return m.renderListModal(w, h, boxW, i18n.T(muxTitle), lines, hint, keep)
}

func (m *Model) viewMuxChecking(w, h, boxW, innerW int) string {
	s := &m.mux
	status := ""
	if s.status != nil {
		if p := s.status.Load(); p != nil {
			status = *p
		}
	}
	lines := wrapped(styleCyan, m.spin()+" "+status, innerW, 3)
	lines = append(lines, "")
	note := i18n.T("Only the headers are read now. You check the matches before anything is merged.")
	if player.NeedsFor(s.targets()).Torrent {
		note += i18n.T(" Torrents may take a few minutes to find peers.")
	}
	lines = append(lines, wrapped(styleDim, note, innerW, 0)...)
	return m.renderScrollableModal(w, h, boxW, i18n.T(muxTitle), lines, i18n.T("x Cancel · Esc Hide"), -1)
}

func (m *Model) viewMuxReview(w, h, boxW, innerW int) string {
	s := &m.mux
	if s.match != nil {
		return m.viewMuxMatch(w, h, boxW, innerW)
	}
	v := &s.review
	jobs := v.chosen()
	total, usable := 0, 0
	var size int64
	for i := range v.rows {
		if v.rows[i].job != nil {
			total++
		}
		if v.rows[i].usable() {
			usable++
		}
	}
	for _, j := range jobs {
		size += j.Size()
	}

	lines := wrapped(styleCyan, i18n.F("%d of %s · reads %s", len(jobs), nEpisodes(total), transfer.FormatBytes(size)), innerW, 0)
	switch {
	case total == 0:
		lines = wrapped(styleRed, i18n.T("No episode has a match"), innerW, 0)
	case usable == 0:
		lines = wrapped(styleRed, i18n.T("No match can be merged"), innerW, 0)
	}
	if usable > 0 {
		lines = append(lines, wrapped(styleMuted, "→ "+v.target, innerW, 0)...)
		says, does := s.homeOffer()
		if says != "" {
			lines = append(lines, wrapped(styleAmber, "! "+says, innerW, 0)...)
		}
		if does != "" {
			for _, l := range wrapped(styleMuted, homeLetter+" "+does, innerW, 0) {
				lines = append(lines, tapKey(homeLetter, l))
			}
		}
		if ost := m.muxOST(); ost != "" {
			lines = append(lines, wrapped(styleMuted, "♪ "+ost, innerW, 0)...)
		}
		if old := v.givesWay(); old != "" {
			lines = append(lines, wrapped(styleAmber, "↻ "+old, innerW, 0)...)
		}
	}
	for _, warn := range v.warnings {
		lines = append(lines, wrapped(styleAmber, "⚠ "+warn, innerW, 6)...)
	}
	for _, l := range v.lacks {
		if l.some {
			lines = append(lines, wrapped(styleAmber, "⚠ "+l.says, innerW, 6)...)
		} else {
			lines = append(lines, wrapped(styleMuted, "· "+l.says, innerW, 6)...)
		}
	}
	unread := v.unread()
	if unread > 0 {
		lines = append(lines, wrapped(styleAmber, "? "+i18n.N(unread, "matched by hand: Enter checks it", "matched by hand: Enter checks them"), innerW, 0)...)
	}
	if n := v.missed(); n > 0 {
		for _, l := range wrapped(styleAmber, "⚠ "+i18n.N(n, "episode couldn't be read in full: r tries again", "episodes couldn't be read in full: r tries again"), innerW, 0) {
			lines = append(lines, tapKey("r", l))
		}
	}
	space := inView{first: -1}
	tells := func(st lipgloss.Style, text string) {
		space.first, space.top = len(lines), true
		lines = append(lines, wrapped(st, text, innerW, 0)...)
		space.last = len(lines) - 1
	}
	switch need, warn, err := m.muxSpace(); {
	case err != nil:
		tells(styleRed, glyphErr+" "+err.Error())
	case warn != "":
		tells(styleAmber, "⚠ "+warn)
	case need > 0:
		text, st := m.muxFits(need)
		lines = append(lines, wrapped(st, text, innerW, 0)...)
	}
	lines = append(lines, "")

	keep := inView{first: -1, top: s.cur == 0}
	rowW := max(10, innerW-2)
	leftOut := false
	for i := range v.rows {
		r := &v.rows[i]
		if r.job == nil && !leftOut {
			leftOut = true
			if i > 0 {
				lines = append(lines, rowsEnd)
			}
			lines = append(lines, styleAmber.Render(truncW(i18n.F("Without a match, left out (%d):", len(v.rows)-i), innerW)))
		}
		mark, markSt := glyphChecked, styleGreen
		switch {
		case r.job == nil:
			mark, markSt = "–", styleDim
		case r.reason != "":
			mark, markSt = glyphErr, styleRed
		case r.off:
			mark, markSt = glyphUnchecked, styleDim
		case r.unread:
			mark, markSt = "?", styleAmber
		}
		if i != s.cur {
			name := path.Base(r.name)
			if r.ep != "" {
				name = r.ep + " · " + name
			}
			tail := ""
			switch {
			case len(r.notes) > 0 && r.reason == "":
				tail = " ⚠"
			case r.exists && !s.req.force:
				tail = i18n.T(" (exists already)")
			}
			st := styleRowNormal
			if !r.usable() || r.off {
				st = styleMuted
			}
			lines = append(lines, tapRow(i, " ")+"  "+markSt.Render(mark)+" "+st.Render(truncW(name, max(8, innerW-4-ansi.StringWidth(tail))))+styleAmber.Render(tail))
			continue
		}

		// The marks and labels are in a column of their own, and the names of
		// the files whole after it: their ends tell which episodes they are.
		keep.first = len(lines)
		textW := rowW - 2
		row := func(text string) {
			lines = append(lines, tapRow(i, " ")+styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(text))
		}
		block := func(st lipgloss.Style, mark string, text []string) {
			st = st.Background(colorHighlight)
			for li, l := range text {
				if li > 0 || mark == "" {
					mark = " "
				}
				row(st.Render(mark + " " + l))
			}
		}
		prose := func(text string, maxLines int) []string {
			return capLines(strings.Split(wrapWords(text, textW), "\n"), maxLines, textW)
		}
		dir, name := path.Split(r.name)
		if ansi.StringWidth(r.name) <= textW {
			dir, name = "", r.name
		}
		block(styleRowFocused, mark, wrapName(name, textW))
		if dir != "" {
			block(styleMuted, "", []string{truncLeft(dir, textW)})
		}
		for _, f := range r.from {
			label, text := f.label(), styleRowNormal.Background(colorHighlight)
			room := rowW - ansi.StringWidth(label)
			if ansi.StringWidth(f.file) <= room {
				row(styleRowFocusedMuted.Render(label) + text.Render(f.file))
				continue
			}
			dir, name := path.Split(f.file)
			row(styleRowFocusedMuted.Render(label) + styleMuted.Background(colorHighlight).Render(truncLeft(dir, room)))
			block(text, "", wrapName(name, textW))
		}
		switch {
		case r.reason != "":
			block(styleRed, "", prose(r.reason, 12))
			if r.job == nil {
				block(styleRowFocusedMuted, "", prose(i18n.T("m matches it by hand"), 2))
			}
		case r.unread:
			block(styleAmber, "", prose(i18n.T("matched by hand, still to be checked"), 2))
		default:
			block(styleRowNormal, "=", capLines(wrapParts(r.tracks, textW), 12, textW))
			if r.byHand {
				block(styleRowFocusedMuted, "", prose(i18n.T("matched by hand"), 1))
			}
			if r.sync != "" {
				block(styleRowFocusedMuted, "≈", prose(i18n.F("sync by the audio: %s", r.sync), 6))
			}
		}
		for _, n := range r.notes {
			block(styleAmber, "⚠", prose(n, 8))
		}
		if r.reason == "" { // which says it already
			for _, n := range r.aside {
				block(styleRowFocusedMuted, "·", prose(n, 8))
			}
		}
		if r.exists {
			what := i18n.T("exists already: will be skipped")
			switch {
			case s.req.force:
				what = i18n.T("exists already: will be done again")
			case len(r.old) > 0:
				what = i18n.T("exists already: only the old version is taken out")
			}
			block(styleAmber, "", prose(what, 2))
		}
		for _, e := range r.old {
			block(styleAmber, "↻", wrapName(i18n.F("in place of %s", path.Base(e.Path)), textW))
		}
		keep.last = len(lines) - 1
	}

	if space.first >= 0 && !v.told {
		keep = space
	}

	verb := i18n.T("Merge")
	switch {
	case unread > 0:
		verb = i18n.T("Check")
	case s.req.stream:
		verb = i18n.T("Send")
	}
	hint := i18n.T("Esc Back to the sources")
	if left := s.cur < len(v.rows) && v.rows[s.cur].job == nil; left && usable > 0 {
		hint = i18n.F("↵ %s · m Match · Esc", verb)
	} else if left {
		hint = i18n.T("m Match · Esc Back to the sources")
	} else if s.cur < len(v.rows) && v.rows[s.cur].missed {
		hint = i18n.T("r Read again · Esc Back to the sources")
		if usable > 0 {
			hint = i18n.F("↵ %s · r Again · Esc", verb)
		}
	} else if usable > 0 {
		hint = i18n.F("↵ %s · ␣ · t Tracks · Esc", verb)
		if innerW >= 56 {
			hint = i18n.F("Enter %s · Space Take/leave · a All · t Tracks · Esc", verb)
		}
	} else if total > 0 {
		hint = i18n.T("t Tracks · Esc Back to the sources")
	}
	return m.renderListModal(w, h, boxW, i18n.T("Check the matches"), lines, hint, keep)
}

// viewMuxPick lists every track the sources offer. A mark counts for all the
// episodes that have the track.
func (m *Model) viewMuxPick(w, h, boxW, innerW int) string {
	s := &m.mux
	rows := s.review.trackRows()
	total := 0
	for i := range s.review.rows {
		if s.review.rows[i].job != nil {
			total++
		}
	}
	lines := wrapped(styleDim, i18n.F("For all the episodes. %s is the default track.", glyphStar), innerW, 0)
	keep := inView{first: -1, top: s.pickCur == 0}
	for i, r := range rows {
		if i == 0 || rows[i-1].kind != r.kind {
			name := i18n.T("Audio")
			if r.kind == transfer.MuxSubtitle {
				name = i18n.T("Subtitles")
			}
			lines = append(lines, rowsEnd, styleCyan.Render(name))
		}
		if i == 0 || rows[i-1].kind != r.kind || rows[i-1].Source != r.Source {
			lines = append(lines, rowsEnd+styleMuted.Render(truncW("  "+m.muxTrackSource(r), innerW)))
		}
		mark, markSt := glyphUnchecked, styleDim
		if r.On {
			mark, markSt = glyphChecked, styleGreen
		}
		tail := ""
		if r.On && r.Default {
			tail = " " + glyphStar
		}
		if r.Episodes < total {
			tail += fmt.Sprintf(" %d/%d ep.", r.Episodes, total)
		}
		name := r.String()
		if i != s.pickCur {
			st := styleRowNormal
			if !r.On {
				st = styleMuted
			}
			lines = append(lines, tapRow(i, " ")+"    "+markSt.Render(mark)+" "+st.Render(truncW(name, max(8, innerW-6-ansi.StringWidth(tail))))+styleAmber.Render(tail))
			continue
		}
		keep.first = len(lines)
		rowW := max(10, innerW-4)
		for li, l := range strings.Split(wrapWords(mark+" "+name+tail, rowW), "\n") {
			if li == 4 {
				break
			}
			lines = append(lines, tapRow(i, " ")+styleAccent.Render("  ┃ ")+styleRowFocused.Width(rowW).Render(l))
		}
		keep.last = len(lines) - 1
	}
	hint := i18n.T("␣ Change · d Default · Esc")
	if innerW >= 56 {
		hint = i18n.T("Space Take/leave · d Default · Enter/Esc Back to the matches")
	}
	return m.renderListModal(w, h, boxW, i18n.T("Choose the tracks"), lines, hint, keep)
}

// muxTrackSource names the source of a track as the form does.
func (m *Model) muxTrackSource(r muxTrackRow) string {
	src := m.mux.req.opts.Audio.Targets
	if r.kind == transfer.MuxSubtitle {
		src = m.mux.req.opts.Subs.Targets
	}
	if groups := mux.Sources(src); r.Source > 0 && r.Source <= len(groups) {
		label := m.muxLabel(groups[r.Source-1][0])
		if n := len(groups[r.Source-1]); n > 1 {
			label += fmt.Sprintf(" +%d", n-1)
		}
		return label
	}
	return i18n.T("From the video itself")
}
