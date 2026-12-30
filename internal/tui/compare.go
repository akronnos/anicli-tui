package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/transfer"
)

// compareState is the window "Compare sources" (F): what each release of an
// anime offers, side by side, and which one a merge would take the video, the
// audio and the subtitles from.
type compareState struct {
	rows  []compareRow
	cur   int          // rows, then the search line, then what the search found
	want  int          // episodes the anime has, 0 when unknown
	pick  *releasePick // the releases of a row are being chosen
	alone bool         // it was opened on one item
	back  ModalKind    // where Esc leads, while a window opened from here is in front

	role   [muxRoles][]string // rows each thing comes from, by their ids
	picked bool               // roles were changed by hand: suggestions stop
	covers map[string]string  // what a row has of the video's episodes, once asked: see share

	in        textinput.Model
	typing    bool
	query     string // last one searched
	seasons   []int  // of what it was opened on, once known: releases of others come last
	searching bool
	searchErr string
	warnings  []string
	searched  []compare.Found // what the search found
	found     []compare.Found // with what SeaDex recommends before it

	opened    []string // what the window was opened on
	seaDex    *compare.SeaDex
	seaDexOf  string // the rows, by their ids, that it was asked for
	seaDexErr string
	asking    bool // SeaDex, right now

	seq       int // of the comparison: what older ones still read is dropped
	searchSeq int
	wantSeq   int
	ctx       context.Context
	cancel    context.CancelFunc
	slots     chan struct{}
	cache     map[string]compare.Source    // read in this session, by id
	rels      map[string][]compare.Release // what each target has, by target
	names     map[string]string            // and what it is called
}

type compareRow struct {
	target  string
	choice  *compare.Choice // what of the target it is; nil for all
	reading bool
	asks    bool // the target has several releases, and none was chosen
	src     compare.Source
}

// id tells a row from others: several may be of one target.
func (r compareRow) id() string { return compare.ID(r.target, r.parts()) }

func (r compareRow) parts() []string {
	if r.choice == nil {
		return nil
	}
	return r.choice.Targets
}

// from is what names its files.
func (r compareRow) from() []string {
	if p := r.parts(); len(p) > 0 {
		return p
	}
	return []string{r.target}
}

type msgCompareRead struct {
	seq     int
	src     compare.Source
	inspect int // the inspection that it was read for, 0 when it is for the comparison
}

// msgCompareWant says how many episodes the season has.
type msgCompareWant struct{ seq, wantSeq, episodes int }

// msgCompareSeaDex is what SeaDex recommends for the seasons of rows.
type msgCompareSeaDex struct {
	seq  int
	of   string
	says *compare.SeaDex
	err  error
}

type msgCompareFound struct {
	seq      int
	found    []compare.Found
	warnings []string
	err      error
}

// compareSlots is how many sources are read at once: each torrent starts its
// own client.
const compareSlots = 3

const compareTitle i18n.Text = "Compare sources"

func newCompareState() compareState {
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = 200
	return compareState{in: in, slots: make(chan struct{}, compareSlots), cache: make(map[string]compare.Source),
		rels: make(map[string][]compare.Release), names: make(map[string]string)}
}

// --- What is on the list ---

func (c *compareState) has(target string) bool {
	return slices.ContainsFunc(c.rows, func(r compareRow) bool { return r.target == target })
}

func (c *compareState) reading() int {
	n := 0
	for _, r := range c.rows {
		if r.reading {
			n++
		}
	}
	return n
}

// others are the releases found that aren't being compared yet.
func (c *compareState) others() []compare.Found {
	var out []compare.Found
	for _, f := range c.found {
		if !c.has(f.Target) {
			out = append(out, f)
		}
	}
	return out
}

// focus says what the cursor is on: a source, the search line (neither) or a
// release found.
func (c *compareState) focus() (row *compareRow, found *compare.Found) {
	if c.cur < len(c.rows) {
		return &c.rows[c.cur], nil
	}
	if i := c.cur - len(c.rows) - 1; i >= 0 {
		if others := c.others(); i < len(others) {
			return nil, &others[i]
		}
	}
	return nil, nil
}

func (c *compareState) move(delta int) {
	c.cur = min(max(0, c.cur+delta), len(c.rows)+len(c.others()))
}

// focusTargets are what names the files of what the cursor is on.
func (c *compareState) focusTargets() []string {
	row, found := c.focus()
	switch {
	case row != nil:
		return row.from()
	case found != nil:
		return []string{found.Target}
	}
	return nil
}

// suggest fills the roles with the best merge of what was read, until they
// are changed by hand.
func (c *compareState) suggest() {
	if c.picked {
		return
	}
	p := compare.Suggest(c.sources())
	c.role = [muxRoles][]string{}
	if p.Video < 0 {
		return
	}
	for r, from := range map[muxRole][]int{muxVideo: p.VideoFrom(), muxAudio: p.AudioFrom(), muxSubs: p.SubsFrom()} {
		for _, i := range from {
			c.role[r] = append(c.role[r], c.rows[i].id())
		}
	}
}

// row is the source with an id, nil when it isn't on the list.
func (c *compareState) row(id string) *compareRow {
	if i := slices.IndexFunc(c.rows, func(r compareRow) bool { return r.id() == id }); i >= 0 {
		return &c.rows[i]
	}
	return nil
}

// forget takes the marks off what isn't on the list any more.
func (c *compareState) forget() {
	for r := range c.role {
		c.role[r] = slices.DeleteFunc(c.role[r], func(id string) bool { return c.row(id) == nil })
	}
}

// marked reports whether something comes from a source.
func (c *compareState) marked() bool {
	return slices.ContainsFunc(c.role[:], func(ids []string) bool { return len(ids) > 0 })
}

// share is "12 of 13 ep" when a row that audio or subtitles come from doesn't
// have all the episodes of the video, "" when it does or nothing tells.
func (c *compareState) share(r compareRow) string {
	from := c.role[muxVideo]
	if len(from) == 0 || slices.Contains(from, r.id()) {
		return ""
	}
	key := strings.Join(from, "\n\n") + "\n\n\n" + r.id()
	text, known := c.covers[key]
	if !known {
		var videos []compare.Source
		for _, v := range c.videos() {
			videos = append(videos, v.src)
		}
		if has := r.src.Covers(videos...); has.Count() < len(has) {
			text = i18n.F("%d of %d ep", has.Count(), len(has))
		}
		if c.covers == nil {
			c.covers = make(map[string]string)
		}
		c.covers[key] = text
	}
	return text
}

// videos are the rows that the video comes from, the one with the most episodes
// first: it names the folder of a merge.
func (c *compareState) videos() []*compareRow {
	var out []*compareRow
	for _, id := range c.role[muxVideo] {
		if r := c.row(id); r != nil {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b *compareRow) int { return b.src.Count() - a.src.Count() })
	return out
}

// sources are what the rows have, read or not.
func (c *compareState) sources() []compare.Source {
	out := make([]compare.Source, len(c.rows))
	for i, r := range c.rows {
		out[i] = r.src
	}
	return out
}

// --- Opening ---

// openCompare compares targets. One alone is looked up on Nyaa and
// AnimeTosho too, for something to compare it with. Targets that are all in
// the current comparison already just show it again.
func (m *Model) openCompare(targets []string) tea.Cmd {
	c := &m.compare
	m.modal, m.modalScroll = ModalCompare, 0
	c.typing = false
	c.in.Blur()
	same := len(c.rows) > 0 && !slices.ContainsFunc(targets, func(t string) bool { return !c.has(t) })
	if same {
		if len(targets) == 1 {
			c.cur = slices.IndexFunc(c.rows, func(r compareRow) bool { return r.target == targets[0] })
			if c.rows[c.cur].asks && c.pick == nil {
				m.pickReleases(c.rows[c.cur])
			}
		}
		return m.askSeaDexAgain()
	}

	m.stopCompare()
	c.ctx, c.cancel = context.WithCancel(once.With(m.ctx, &once.Memory{})) // a release is opened without listing it again
	c.rows, c.cur, c.picked, c.role, c.covers = nil, 0, false, [muxRoles][]string{}, nil
	c.searched, c.found, c.warnings, c.searchErr, c.query, c.searching, c.seasons = nil, nil, nil, "", "", false, nil
	c.want, c.pick, c.alone = 0, nil, len(targets) == 1
	c.opened, c.seaDex, c.seaDexOf, c.seaDexErr, c.asking = targets, nil, "", "", false
	c.in.SetValue("")
	cmds := []tea.Cmd{m.cmdEpisodesOf(targets)}
	for _, t := range targets {
		cmds = append(cmds, m.addCompare(t))
		if c.in.Value() == "" {
			c.in.SetValue(compare.Name(t, m.compareTitleOf(t)))
			c.seasons = compare.SeasonsOf(t, m.compareTitleOf(t))
		}
	}
	switch {
	case len(targets) > 1:
	case c.in.Value() == "":
		m.typeCompareSearch()
	default:
		cmds = append(cmds, m.cmdCompareSearch(c.in.Value()))
	}
	return tea.Batch(append(cmds, m.cmdAskSeaDex())...) // what is compared may have been read before
}

// compareTitleOf is the title of a torrent seen before.
func (m *Model) compareTitleOf(target string) string {
	if paths.ParseTarget(target).Kind != paths.TargetNyaa {
		return ""
	}
	title, _, _ := strings.Cut(m.nyaaTitleCache[target], " › ") // "release › file"
	return title
}

// cmdEpisodesOf finds out how many episodes there should be: of the season of
// the first target that comes from the clouds. The catalog only knows the
// anime's first season, so others are looked up.
func (m *Model) cmdEpisodesOf(targets []string) tea.Cmd {
	c := &m.compare
	for _, t := range targets {
		p := paths.ParseTarget(t).AnitsuPath
		if p == "" {
			continue
		}
		var e catalog.Entry
		at := ""
		for f, found := range catalog.MatchFolders(m.allCatalogEntries(), []string{p}) {
			if len(f) > len(at) {
				e, at = found, f
			}
		}
		if at == "" {
			return nil
		}
		folder := seasons.Folder(e, p)
		if folder == "" || seasons.IsAnime(e, folder) {
			if e.Episodes != nil {
				c.want = int(*e.Episodes)
			}
			return nil
		}
		if !seasons.Asks(e, folder) {
			return nil // extras
		}
		seq, wantSeq, ctx := c.seq, c.wantSeq, c.ctx
		return func() tea.Msg {
			known, err := seasons.Lookup(ctx, e, []string{folder})
			if err != nil || known[folder].Episodes == 0 {
				return nil // unknown: only what the sources have is shown
			}
			return msgCompareWant{seq: seq, wantSeq: wantSeq, episodes: known[folder].Episodes}
		}
	}
	return nil
}

// stopCompare gives up on what is still being read.
func (m *Model) stopCompare() {
	c := &m.compare
	c.seq++
	c.searchSeq++
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
}

func (m *Model) closeCompare() {
	m.goBack()
	if n := m.compare.reading(); n > 0 {
		m.setToast(i18n.T("Reading in the background · F shows it"), false)
	}
}

// --- Reading ---

// addCompare puts target on the list and reads it, unless it was read before.
func (m *Model) addCompare(target string) tea.Cmd {
	c := &m.compare
	if c.has(target) {
		return nil
	}
	row := compareRow{target: target}
	src, known := c.cache[target]
	several := !known && compare.Several(c.rels[target])
	c.seaDex.Mark(&src)
	row.src, row.reading = src, !known && !several
	c.rows = append(c.rows, row)
	c.suggest()
	switch {
	case known:
		return nil
	case several:
		return m.severalIn(len(c.rows) - 1)
	}
	return m.cmdCompareRead(row)
}

// severalIn is for a row whose target has more than one release. Those of a
// single season are all compared; of several, some have to be chosen.
func (m *Model) severalIn(i int) tea.Cmd {
	c := &m.compare
	row := &c.rows[i]
	if rels := c.rels[row.target]; compareAll(rels) {
		return m.compareOnly(row.target, rels)
	}
	row.asks = true
	if c.alone && c.cur == i && !c.typing && m.modal == ModalCompare {
		m.pickReleases(*row)
	}
	return nil
}

// compareReader is what reads one source, with what it needs to open any.
func (m *Model) compareReader() func(ctx context.Context, target string, choice *compare.Choice, split bool) compare.Source {
	read := m.compareRead
	if read == nil {
		read = compare.Read
	}
	opts := compare.Options{FFmpegBin: transfer.ReencodeOptionsFromSettings(m.settings).Bin, Resolve: m.resolveOptions()}
	return func(ctx context.Context, target string, choice *compare.Choice, split bool) compare.Source {
		opts := opts
		opts.Choice, opts.Split = choice, split
		return read(ctx, target, opts)
	}
}

// resolveOptions is what it takes to open a source to look at it.
func (m *Model) resolveOptions() player.ResolveOptions {
	reenc := transfer.ReencodeOptionsFromSettings(m.settings)
	opts := player.ResolveOptions{
		Client:          m.client,
		Password:        m.effectiveRemotePassword(""),
		RcloneBin:       m.settings.RcloneBin,
		RcloneFlags:     m.settings.RcloneFlags,
		NyaaBaseURL:     m.settings.NyaaBaseURL,
		TempDir:         reenc.TempDir,
		FallbackTempDir: reenc.FallbackTempDir,
		IndexCache:      make(map[string]*archive.ArchiveIndex, len(m.peekCache)),
		KnownSizes:      make(map[string]int64, len(m.remoteEntries)),
	}
	maps.Copy(opts.IndexCache, m.peekCache)
	for _, e := range m.remoteEntries {
		if e.Size > 0 {
			opts.KnownSizes[e.RemotePath] = e.Size
		}
	}
	return opts
}

func (m *Model) cmdCompareRead(row compareRow) tea.Cmd {
	c := &m.compare
	seq, ctx, slots, read := c.seq, c.ctx, c.slots, m.compareReader()
	target, choice := row.target, row.choice
	split := c.rels[target] == nil // else what to read of it was chosen
	wg := &m.playWG                // leaving waits for the torrent's session to be closed
	wg.Add(1)
	return func() tea.Msg {
		defer wg.Done()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			return nil
		}
		src := read(ctx, target, choice, split)
		if ctx.Err() != nil {
			return nil
		}
		return msgCompareRead{seq: seq, src: src}
	}
}

func (m *Model) handleCompareRead(msg msgCompareRead) tea.Cmd {
	c := &m.compare
	id := msg.src.ID()
	if msg.src.OK() {
		c.cache[id] = msg.src
	}
	if len(msg.src.Releases) > 0 {
		c.rels[msg.src.Target], c.names[msg.src.Target] = msg.src.Releases, msg.src.Badge+" "+msg.src.Label
	}
	if msg.inspect != 0 {
		m.showInspection(msg)
		return nil
	}
	if msg.seq != c.seq {
		return nil
	}
	var cmd tea.Cmd
	if i := slices.IndexFunc(c.rows, func(r compareRow) bool { return r.id() == id }); i >= 0 {
		c.rows[i].src, c.rows[i].reading = msg.src, false
		c.seaDex.Mark(&c.rows[i].src)
		c.covers = nil
		if msg.src.Asks() {
			cmd = m.severalIn(i)
		} else if i == 0 {
			cmd = m.searchItsSeasons(msg.src)
		}
	}
	c.suggest()
	if c.reading() == 0 && !m.overCompare() {
		ready := i18n.T("Comparison ready · F shows it")
		if slices.ContainsFunc(c.rows, func(r compareRow) bool { return r.asks }) {
			ready = i18n.T("Several releases · F chooses which to compare")
		}
		m.setToast(ready, false)
	}
	return tea.Batch(cmd, m.cmdAskSeaDex())
}

// cmdInspectTorrent reads one episode of a torrent for the inspect window.
func (m *Model) cmdInspectTorrent(seq int, target string) tea.Cmd {
	ctx, read, wg := m.ctx, m.compareReader(), &m.playWG
	wg.Add(1)
	return func() tea.Msg {
		defer wg.Done()
		src := read(ctx, target, nil, false)
		if src.Err != "" {
			return msgInspectDone{seq: seq, target: target, err: errors.New(src.Err)}
		}
		return msgInspectDone{seq: seq, target: src.Sample, info: src.Info}
	}
}

// --- Searching ---

func (m *Model) typeCompareSearch() {
	c := &m.compare
	c.typing, c.cur = true, len(c.rows)
	c.in.Focus()
	c.in.CursorEnd()
}

func (m *Model) cmdCompareSearch(query string) tea.Cmd {
	c := &m.compare
	c.searchSeq++
	if c.query != query { // else what is there stays until there is more
		c.searched, c.found = nil, c.seaDex.First(nil)
	}
	c.query, c.searching, c.searchErr, c.warnings = query, true, "", nil
	if c.ctx == nil {
		c.ctx, c.cancel = context.WithCancel(m.ctx)
	}
	if c.seaDexErr != "" { // it is asked again after the search
		c.seaDexOf, c.seaDexErr = "", ""
	}
	seq, ctx, search := c.searchSeq, c.ctx, m.compareSearch
	if search == nil {
		search = compare.Search
	}
	opts := compare.SearchOptions{NyaaBaseURL: m.settings.NyaaBaseURL, Seasons: c.seasons}
	return func() tea.Msg {
		found, warnings, err := search(ctx, query, opts)
		return msgCompareFound{seq: seq, found: found, warnings: warnings, err: err}
	}
}

// searchItsSeasons searches again, once src, which the window was opened on, was
// read and tells the seasons that its name didn't.
func (m *Model) searchItsSeasons(src compare.Source) tea.Cmd {
	c := &m.compare
	if !c.alone || c.query == "" || len(c.seasons) > 0 || !src.OK() {
		return nil
	}
	if c.seasons = src.Stated(); len(c.seasons) == 0 && m.isFirstSeason(src) {
		c.seasons = []int{1}
	}
	if len(c.seasons) == 0 {
		return nil
	}
	return m.cmdCompareSearch(c.query)
}

// isFirstSeason reports whether src is, on Anitsu, the anime that the catalog has:
// its first season.
func (m *Model) isFirstSeason(src compare.Source) bool {
	p := paths.ParseTarget(src.Target).AnitsuPath
	if _, _, world := paths.SplitWorldsubPath(p); world || p == "" || len(src.Files) == 0 { // World Cloud has an entry for each season
		return false
	}
	dir := path.Dir(src.Files[0].Path)
	for _, e := range catalog.MatchFolders(m.allCatalogEntries(), []string{dir}) {
		folder := seasons.Folder(e, dir)
		return folder == "" || seasons.IsAnime(e, folder)
	}
	return false
}

func (m *Model) handleCompareFound(msg msgCompareFound) tea.Cmd {
	c := &m.compare
	if msg.seq != c.searchSeq {
		return nil
	}
	c.searching = false
	switch {
	case msg.err != nil && len(c.searched) > 0: // the first search found something
	case msg.err != nil:
		c.searchErr = strings.ReplaceAll(msg.err.Error(), "\n", " · ") // of both sites
	default:
		c.searched, c.warnings = msg.found, msg.warnings
		m.listFound()
	}
	return m.cmdAskSeaDex()
}

// cmdAskSeaDex asks SeaDex about the seasons that the window was opened on, once
// their files are known, and the search has told what needn't be looked up.
func (m *Model) cmdAskSeaDex() tea.Cmd {
	c := &m.compare
	var of []compare.Source
	var ids []string
	for _, r := range c.rows {
		if !slices.Contains(c.opened, r.target) {
			continue
		}
		if r.reading || r.asks {
			return nil
		}
		if r.src.OK() {
			of, ids = append(of, r.src), append(ids, r.id())
		}
	}
	key := strings.Join(ids, "\n\n")
	if c.searching || c.asking || key == "" || key == c.seaDexOf || c.ctx == nil {
		return nil
	}
	c.asking, c.seaDexErr = true, ""
	seq, ctx, entries, found := c.seq, c.ctx, m.backupEntries(), c.searched
	missing := !m.catLoaded // as when aniCLI has just opened, or is used without a login
	opts := compare.SearchOptions{NyaaBaseURL: m.settings.NyaaBaseURL}
	return func() tea.Msg {
		known := entries()
		if missing {
			cat, err := catalog.LoadOrFetch(ctx, false, nil)
			if err != nil {
				return msgCompareSeaDex{seq: seq, of: key, err: err}
			}
			known = catalog.MergeEntries(cat, known)
		}
		says, err := compare.AskSeaDex(ctx, of, known)
		says.LookUp(ctx, found, opts)
		return msgCompareSeaDex{seq: seq, of: key, says: says, err: err}
	}
}

// askSeaDexAgain is for when the window opens again and SeaDex didn't answer the
// last time.
func (m *Model) askSeaDexAgain() tea.Cmd {
	if m.compare.seaDexErr == "" {
		return nil
	}
	m.compare.seaDexOf = ""
	return m.cmdAskSeaDex()
}

func (m *Model) handleCompareSeaDex(msg msgCompareSeaDex) tea.Cmd {
	c := &m.compare
	if msg.seq != c.seq {
		return nil
	}
	c.asking, c.seaDexOf, c.seaDex = false, msg.of, msg.says
	if msg.err != nil {
		c.seaDexErr = i18n.F("SeaDex couldn't be asked what it recommends: %s", msg.err)
	}
	for i := range c.rows {
		c.seaDex.Mark(&c.rows[i].src)
	}
	c.suggest()
	c.covers = nil
	m.listFound()
	return m.cmdAskSeaDex() // others may have been chosen meanwhile
}

// listFound shows what was found, and before it what SeaDex recommends.
func (m *Model) listFound() {
	c := &m.compare
	_, on := c.focus()
	c.found = c.seaDex.First(c.searched)
	for _, f := range c.found {
		if f.Seeders != compare.Unknown { // else the title is ours
			m.cacheNyaaTitle(f.Target, f.Title)
		}
	}
	if on != nil { // stays on the same release
		if i := slices.IndexFunc(c.others(), func(f compare.Found) bool { return f.Target == on.Target }); i >= 0 {
			c.cur = len(c.rows) + 1 + i
		}
	}
	c.move(0)
}

// --- Keys ---

func (m *Model) handleCompareKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	c := &m.compare
	key := msg.String()
	if c.pick != nil {
		return m.handleReleasePickKey(key)
	}
	if c.typing {
		switch key {
		case "esc":
			c.typing = false
			c.in.Blur()
			c.in.SetValue(nonEmptyStr(c.query, c.in.Value()))
			if len(c.rows) == 0 && c.query == "" {
				m.closeCompare()
			}
		case "enter":
			q := strings.TrimSpace(c.in.Value())
			if q == "" {
				return m, nil
			}
			c.typing = false
			c.in.Blur()
			return m, m.cmdCompareSearch(q)
		default:
			var cmd tea.Cmd
			c.in, cmd = c.in.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	row, found := c.focus()
	switch key {
	case "esc", "q", "F":
		m.closeCompare()
	case "up", "k":
		c.move(-1)
	case "down", "j":
		c.move(1)
	case "pgup":
		c.move(-5)
	case "pgdown":
		c.move(5)
	case "g":
		c.cur = 0
	case "G":
		c.move(len(c.rows) + len(c.found))
	case "f", "/":
		m.typeCompareSearch()
	case "v", "a", "l":
		if row == nil {
			m.setToast(i18n.T("Choose one of the compared sources"), true)
			return m, nil
		}
		m.toggleCompareRole(map[string]muxRole{"v": muxVideo, "a": muxAudio, "l": muxSubs}[key], row)
	case "enter", " ":
		switch {
		case found != nil:
			cmd := m.addCompare(found.Target)
			c.cur++ // stays on the releases, at the next one
			c.move(0)
			return m, cmd
		case row == nil:
			m.typeCompareSearch()
		case row.asks:
			m.pickReleases(*row)
		case key == "enter":
			m.muxFromCompare()
		}
	case "e":
		switch {
		case row == nil:
			m.setToast(i18n.T("Choose one of the compared sources"), true)
		case len(c.rels[row.target]) < 2:
			m.setToast(i18n.T("This source has a single release"), false)
		default:
			m.pickReleases(*row)
		}
	case "x", "delete":
		if row != nil {
			c.rows = slices.Delete(c.rows, c.cur, c.cur+1)
			c.forget()
			c.suggest()
			c.move(0)
		}
	case "r":
		switch {
		case row != nil && row.src.Err != "" && !row.reading:
			row.reading, row.src = true, compare.Source{}
			return m, m.cmdCompareRead(*row)
		case row == nil && c.query != "" && !c.searching:
			return m, m.cmdCompareSearch(c.query)
		}
	case "i":
		if row != nil && row.src.OK() {
			m.inspectSource(row.target, row.src)
		}
	case "o", "right":
		switch {
		case row != nil:
			return m, m.openRelease(m.releaseName(*row), row.from())
		case found != nil:
			return m, m.openRelease(found.Title, []string{found.Target})
		}
	case "d", "s", "P":
		if ts := c.focusTargets(); key != "P" && areLoose(ts) {
			m.tellLoose()
		} else if len(ts) > 0 {
			cmd, _ := m.dispatchTargetAction(key, ts, false, false)
			return m, cmd
		}
	}
	return m, nil
}

// compareKeys says what can be done with the source, or the release, in focus.
func (m *Model) compareKeys() [][2]string {
	c := &m.compare
	row, found := c.focus()
	if c.pick != nil {
		return c.pick.keys()
	}
	if c.typing || row == nil && found == nil {
		return nil
	}
	use := [][2]string{{"o", i18n.T("lists its files")}, {"d", i18n.T("downloads")}, {"s", i18n.T("sends")}, {"P", i18n.T("watches")}}
	search := [2]string{"f", i18n.T("searches for others")}
	if found != nil {
		return slices.Concat([][2]string{{"Enter", i18n.T("compares it too")}}, use, [][2]string{search})
	}
	var out [][2]string
	switch {
	case row.asks:
		out = [][2]string{{"Enter", i18n.T("chooses among its releases")}}
	case row.src.Err != "":
		out = [][2]string{{"r", i18n.T("reads again")}, {"Enter", i18n.T("merges what was chosen")}}
	case row.src.OK():
		out = [][2]string{{"Enter", i18n.T("merges what was chosen")}, {"v", i18n.T("the video comes from this one")}, {"a", i18n.T("the audio comes from this one")},
			{"l", i18n.T("the subtitles come from this one")}, {"i", i18n.T("inspects the video")}}
	}
	if len(c.rels[row.target]) > 1 && !row.asks {
		out = append(out, [2]string{"e", i18n.T("chooses among its releases")})
	}
	return slices.Concat(out, use, [][2]string{{"x", i18n.T("takes it off")}, search})
}

// toggleCompareRole marks a source for a role, or takes the mark off. It takes the
// place of those that have some of its episodes, and completes those that don't.
func (m *Model) toggleCompareRole(role muxRole, row *compareRow) {
	c := &m.compare
	if !row.src.OK() {
		m.setToast(i18n.T("This source wasn't read yet"), true)
		return
	}
	c.picked = true
	id := row.id()
	if at := slices.Index(c.role[role], id); at >= 0 {
		c.role[role] = slices.Delete(c.role[role], at, at+1)
		return
	}
	srcs := c.sources()
	at := func(id string) int { return slices.IndexFunc(c.rows, func(r compareRow) bool { return r.id() == id }) }
	stay := slices.DeleteFunc(c.role[role], func(o string) bool {
		i := at(o)
		return i < 0 || !compare.Apart(srcs, i, at(id))
	})
	c.role[role] = append(stay, id)
}

// muxFromCompare opens the merge window with the sources picked here.
func (m *Model) muxFromCompare() {
	c, s := &m.compare, &m.mux
	videos := c.videos()
	from := make(map[muxRole][]*compareRow)
	for _, role := range []muxRole{muxAudio, muxSubs} {
		for _, id := range c.role[role] {
			if r := c.row(id); r != nil && !slices.Contains(videos, r) { // the video's own tracks stay anyway
				from[role] = append(from[role], r)
			}
		}
	}
	switch {
	case len(videos) == 0:
		m.setToast(i18n.T("Mark where the video (v), the audio (a) and the subtitles (l) come from"), true)
		return
	case len(from) == 0:
		m.setToast(i18n.T("Mark the audio (a) or the subtitles (l) of another source"), true)
		return
	case s.phase == muxChecking:
		m.setToast(i18n.T("Another merge is being checked · M shows it"), true)
		return
	}
	m.stopMux()
	m.openMux(ModalCompare, nil, false)
	targets := func(rows []*compareRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.from()...)
		}
		return out
	}
	audio, subs := targets(from[muxAudio]), targets(from[muxSubs])
	if s.joint && !slices.Equal(audio, subs) {
		s.setJoint(false)
	}
	s.src = [muxRoles][]string{muxVideo: targets(videos), muxAudio: audio, muxSubs: subs}
	for role, rows := range from {
		for _, r := range rows {
			if !slices.ContainsFunc(videos, func(v *compareRow) bool {
				return slices.ContainsFunc(rows, func(o *compareRow) bool { return compare.Fits(v.src, o.src, r.src) })
			}) {
				m.setToast(i18n.T("Different editions: the episodes probably don't match"), true)
			}
		}
		// Of a source picked for its Portuguese, only that is taken, next to what
		// the video has. Languages already chosen in the form stand.
		lang := s.in[muxRoleFields[role].lang]
		if s.preset == "" && lang.Value() == "" && !slices.ContainsFunc(rows, func(r *compareRow) bool {
			a, l := r.src.Portuguese()
			return role == muxAudio && !a || role == muxSubs && !l
		}) {
			lang.SetValue("por")
			s.keep[role] = true
		}
	}
	s.sourcesChanged()
	s.nextFocus(false)
}

// --- Drawing ---

// reRoleKeys finds the keys at the start of the text that tells what they do.
var reRoleKeys = regexp.MustCompile(`^v, a( \S+ )l\b`)

func (m *Model) viewCompareModal(w, h, boxW, innerW int) string {
	c := &m.compare
	if c.pick != nil {
		return m.viewReleasePick(w, h, boxW, innerW)
	}
	var lines []string
	keep := inView{first: -1, top: c.cur == 0 && !c.typing}
	at := func() { keep.first, keep.last = len(lines), len(lines) }
	srcs := c.sources()
	best := compare.Best(srcs)
	for i, r := range c.rows {
		label := fmt.Sprintf("%d. %s", i+1, m.compareLabel(r, false))
		if i == c.cur { // whole: nothing else shows it
			at()
			lines = append(lines, tapRow(i, "enter")+styleAccent.Render("› "+label))
		} else {
			lines = append(lines, tapRow(i, "enter")+styleRowNormal.Render("  "+truncW(label, innerW-2)))
		}
		lines = append(lines, m.compareCard(r, i == best, compare.EditionNote(srcs, i))...)
		if n := len(c.rels[r.target]); i == c.cur && n > 1 && !r.asks {
			what := i18n.F("e Releases (%d)", n)
			if rels := c.rels[r.target]; !compare.Several(rels) { // one, with several seasons
				what = i18n.F("e Seasons (%d)", n)
			}
			lines = append(lines, "    "+tapKey("e", styleDim.Render(what)))
		}
		if i == c.cur && !c.typing {
			keep.last = len(lines) - 1
		}
		lines = append(lines, rowsEnd)
	}
	if why := compare.Nothing(srcs); why != "" && c.reading() == 0 && !c.picked {
		lines = append(lines, styleMuted.Render(why), "")
	} else if best >= 0 {
		says := i18n.T("v, a and l say which source the video, the audio and the subtitles come from. Enter opens the mux with them.")
		if at := reRoleKeys.FindStringSubmatch(says); at != nil { // on a phone, the edge has no room for them
			says = tapKey("v", "v") + ", " + tapKey("a", "a") + at[1] + tapKey("l", "l") + says[len(at[0]):]
		}
		lines = append(lines, styleMuted.Render(says), "")
	}

	head, search := i18n.T("Search Nyaa and AnimeTosho: "), tapRow(len(c.rows), "enter")
	switch {
	case c.typing:
		c.in.Width = max(12, innerW-3)
		at()
		lines = append(lines, styleAccent.Render("› "+strings.TrimSpace(head)), "  "+inputView(c.in)) // no row: it has the focus
	case c.cur == len(c.rows):
		at()
		lines = append(lines, search+styleAccent.Render("› "+head+c.in.Value()))
	default:
		lines = append(lines, search+styleCyan.Render("  "+head+c.in.Value()))
	}
	others := c.others()
	switch {
	case c.searching:
		lines = append(lines, styleCyan.Render("  "+m.spin())+styleMuted.Render(i18n.T(" Searching…")))
	case c.searchErr != "":
		lines = append(lines, styleRed.Render("  "+glyphErr+" "+c.searchErr))
	case c.asking && len(c.found) == 0:
		lines = append(lines, styleCyan.Render("  "+m.spin())+styleMuted.Render(i18n.T(" Asking SeaDex…")))
	case c.query != "" && len(c.found) == 0:
		lines = append(lines, styleMuted.Render(i18n.T("  Nothing found.")))
	case len(others) > 0:
		lines = append(lines, styleDim.Render(i18n.T("  Enter puts a release into the comparison.")))
	}
	warnings := c.warnings
	if c.seaDexErr != "" {
		warnings = append(slices.Clone(warnings), c.seaDexErr)
	}
	for _, warn := range warnings {
		lines = append(lines, styleAmber.Render("  "+warn))
	}
	if c.seaDex != nil {
		for _, note := range c.seaDex.Notes {
			lines = append(lines, styleMuted.Render("  "+note))
		}
	}
	for i, f := range others {
		if c.cur == len(c.rows)+1+i {
			at()
			keep.last++ // its summary
			lines = append(lines, tapRow(len(c.rows)+1+i, "enter")+styleAccent.Render("› "+f.Title))
		} else {
			lines = append(lines, tapRow(len(c.rows)+1+i, "enter")+styleRowNormal.Render("  "+truncW(f.Title, innerW-2)))
		}
		lines = append(lines, styleDim.Render("    "+f.Summary()))
	}

	row, found := c.focus()
	hint := i18n.T("↵ Search · Esc")
	switch {
	case c.typing:
		hint = i18n.T("↵ Search · Esc Back")
	case found != nil:
		hint = i18n.T("↵ Compare · o Open · d Download · s Stream · f Search · Esc")
	case row != nil:
		hint = i18n.T("↵ Mux · o Open · v/a/l Use · d Download · s Stream · i Look · x Remove · f Search · Esc")
		switch {
		case row.asks:
			hint = i18n.T("↵ Choose · o Open · x Remove · f Search · Esc")
		case row.src.Err != "":
			hint = i18n.T("r Reread · o Open · x Remove · f Search · Esc")
		}
	}
	return m.renderListModal(w, h, boxW, i18n.T(compareTitle), lines, hint, keep)
}

// compareCard describes one source under its name.
func (m *Model) compareCard(r compareRow, best bool, edition string) []string {
	switch {
	case r.reading:
		return []string{styleCyan.Render("    "+m.spin()) + styleMuted.Render(i18n.T(" Reading an episode…"))}
	case r.asks:
		return []string{styleAmber.Render("    " + severalLine(m.compare.rels[r.target])), styleDim.Render("    " + i18n.T("Enter chooses which to compare"))}
	case r.src.Err != "":
		return []string{styleRed.Render("    " + glyphErr + " " + r.src.Err)}
	}
	s := r.src
	score := fmt.Sprintf("    %d/100 (%s)", s.Info.Score.Total, s.Info.Score.Grade)
	if best {
		score += " ★"
	}
	out := []string{
		styleAmber.Render(score) + styleDim.Render(" · "+m.compareEpisodes(s, edition != "")),
		styleMuted.Render("    " + s.VideoLine() + " · " + transfer.FormatBytes(s.PerEpisode()) + "/ep"),
		styleMuted.Render(i18n.F("    Audio: %s", s.AudioLine())),
		styleMuted.Render(i18n.F("    Subs: %s", s.SubsLine())),
	}
	if s.Says != nil {
		out = slices.Insert(out, 1, styleCyan.Render("    "+s.Says.String()))
	}
	if edition != "" {
		out = slices.Insert(out, 1, styleAmber.Render("    ≠ "+edition))
	}
	switch n := len(s.Seasons); {
	case n == 1:
		out = slices.Insert(out, 0, styleMuted.Render("    "+s.Seasons[0]))
	case n > 1:
		out = slices.Insert(out, 0, styleMuted.Render("    "+i18n.F("%d seasons##of a release", n)))
	}
	var from []string
	for role, name := range [muxRoles]string{i18n.T("video"), i18n.T("audio"), i18n.T("subtitles")} {
		if slices.Contains(m.compare.role[role], r.id()) {
			from = append(from, name)
		}
	}
	if len(from) > 0 {
		line := i18n.F("    ✓ Mux: %s from here", strings.Join(from, ", "))
		if share := m.compare.share(r); share != "" {
			line += " (" + share + ")"
		}
		out = append(out, styleGreen.Render(line))
	}
	return out
}

// compareEpisodes is "10 de 12 ep, 24 min" when some are missing. Another
// edition has its own count.
func (m *Model) compareEpisodes(s compare.Source, other bool) string {
	n := s.Count()
	out := fmt.Sprintf("%d ep", n)
	if want := m.compare.want; n < want && !other {
		out = i18n.F("%d of %d ep", n, want)
	}
	if min := s.Minutes(); min > 0 {
		out += fmt.Sprintf(", %d min", min)
	}
	return out
}
