package tui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/termimg"
)

// ---------------------------------------------------------------------------
// Cover art: the focused anime's poster, drawn with half-block characters in
// the details panel (wide), beside the preview text (narrow 9:20 phones) and
// full size in the V viewer. Artwork is resolved from the item itself (catalog
// entry, MAL picture, local image/cover.jpg) or by matching its name against
// the catalog (remote .tar.enc, Nyaa releases, local folders), fetched off the
// UI goroutine and kept in a small LRU of pre-shrunk images.
// ---------------------------------------------------------------------------

const (
	coverMaxSide     = 256                   // prepared image size kept in memory
	coverCacheCap    = 32                    // covers kept decoded (≈6 MB of posters, ≤8.4 MB)
	coverDebounce    = 90 * time.Millisecond // scrolling fast must not fetch every cover
	coverRetryAfter  = 2 * time.Minute       // failed covers are retried when refocused
	coverMaxFileSize = 32 << 20              // local image files
	coverRenderCap   = 6                     // rendered sizes kept per cover
	posterW, posterH = 225, 318              // MAL poster shape, for placeholders

	// Narrow-screen card: smaller covers are unrecognizable mosaics (a
	// 5-row cover is 7×10 pixels), bigger ones crowd out the list.
	coverCardMinRows = 7
	coverCardMaxRows = 12
	coverCardMinH    = 22 // terminal rows that fit a coverCardMinRows card
)

// coverBg matches colorBg so transparent PNG covers blend into the panels.
var coverBg = color.RGBA{0x0E, 0x10, 0x18, 0xff}

// bucketFolderRe matches the Anitsu-style alphabetical buckets ("0-9",
// "Letra A"…): folders that hold many animes and have no cover of their own.
var bucketFolderRe = regexp.MustCompile(`(?i)^(0-9|letra [a-z#])$`)

// localCoverNames are the artwork files probed in local folders, in order:
// aniCLI's own cover.*, then Jellyfin/Kodi/Plex conventions and PT-BR "capa".
var localCoverNames = []string{
	"cover.jpg", "cover.jpeg", "cover.png", "cover.gif",
	"folder.jpg", "folder.jpeg", "folder.png",
	"poster.jpg", "poster.jpeg", "poster.png",
	"capa.jpg", "capa.jpeg", "capa.png",
}

var errNoCover = errors.New("nenhuma capa encontrada para este item")

// coverRef identifies the artwork of the focused item and how to fetch it.
type coverRef struct {
	key    string        // cache identity ("" = the item has no cover source)
	title  string        // caption
	entry  catalog.Entry // catalog entry with Image (Anitsu / World Cloud)
	url    string        // artwork URL without catalog entry (MAL main_picture)
	file   string        // local image file
	dirs   []string      // local folders probed for cover.jpg, folder.jpg…
	hints  []string      // names matched against the catalog
	likely bool          // a cover almost surely exists: reserve its space while loading
}

type coverRenderKey struct {
	cols, rows int
	mode       termimg.Mode
	sym        termimg.Symbols
	fill       termimg.Fill
}

type coverItem struct {
	img     *image.RGBA
	err     error
	title   string // catalog title found through hints (shown as "Anime")
	at      time.Time
	renders map[coverRenderKey][]string
}

func (it *coverItem) expired() bool {
	return it.err != nil && time.Since(it.at) > coverRetryAfter
}

type coverIndexFP struct {
	first *catalog.Entry
	n     int
}

func fingerprint(s []catalog.Entry) coverIndexFP {
	if len(s) == 0 {
		return coverIndexFP{}
	}
	return coverIndexFP{first: &s[0], n: len(s)}
}

type coverState struct {
	mode        termimg.Mode // ModeOff until Run() detects terminal colors
	aspect      float64      // cell width/height
	fill        termimg.Fill // cell strips the terminal font's block glyphs leave uncovered
	queryAspect func() (float64, bool)
	queryFill   func() termimg.Fill
	items       map[string]*coverItem
	lru         []string // least recently used first
	loading     map[string]bool
	want        coverRef // artwork of the focused item (load target)
	backdrop    bool     // drawing the dimmed layer under a modal: covers become blank space

	idxCat, idxWS coverIndexFP
	byFolder      map[string]catalog.Entry // lower(folder) → entry with Image
	byMAL         map[int64]catalog.Entry
}

func newCoverState() coverState {
	return coverState{
		aspect:  termimg.DefaultCellAspect,
		items:   make(map[string]*coverItem),
		loading: make(map[string]bool),
	}
}

func (c *coverState) touch(key string) {
	for i, k := range c.lru {
		if k == key {
			c.lru = append(c.lru[:i], c.lru[i+1:]...)
			break
		}
	}
	c.lru = append(c.lru, key)
}

func (c *coverState) put(key string, it *coverItem) {
	c.items[key] = it
	c.touch(key)
	for len(c.lru) > coverCacheCap {
		delete(c.items, c.lru[0])
		c.lru = c.lru[1:]
	}
}

// refreshAspect re-reads the cell shape — and where the font's block
// glyphs fall in it — after the terminal resized (font zoom changes both).
func (c *coverState) refreshAspect() {
	if c.queryAspect != nil {
		c.aspect, _ = c.queryAspect()
	}
	if c.queryFill != nil {
		c.fill = c.queryFill()
	}
}

type msgCoverDebounce struct{ key string }

type msgCoverLoaded struct {
	key   string
	img   *image.RGBA
	title string
	err   error
}

// detectCoverMode maps the terminal color profile (COLORTERM, TERM, NO_COLOR)
// to a cover mode: 16-color covers are unrecognizable, so they stay off.
func detectCoverMode() termimg.Mode {
	switch lipgloss.ColorProfile() {
	case termenv.TrueColor:
		return termimg.ModeTrueColor
	case termenv.ANSI256:
		return termimg.Mode256
	}
	return termimg.ModeOff
}

func (m *Model) coversEnabled() bool {
	return m.settings.ShowCovers && m.cover.mode != termimg.ModeOff
}

// coverSymbols is the glyph set covers are drawn with (9 Config. › Desenho
// das capas): all block elements unless the font needs plain half blocks.
func (m *Model) coverSymbols() termimg.Symbols {
	if m.settings.CoverHalfBlocks {
		return termimg.HalfBlocks
	}
	return termimg.Blocks
}

// coverWanted reports whether a cover is visible right now: the details
// panel (wide), the narrow preview card or the viewer. Covers behind other
// modals are dimmed text, so they are not fetched.
func (m *Model) coverWanted() bool {
	if !m.loggedIn || !m.coversEnabled() {
		return false
	}
	switch m.modal {
	case ModalCover:
		return true
	case ModalNone:
		// Narrow: only the preview card shows covers, and only this tall.
		return !m.isNarrow() || m.height >= coverCardMinH
	}
	return false
}

// ---------------------------------------------------------------------------
// Resolution: which artwork belongs to the focused item (cheap, UI goroutine)
// ---------------------------------------------------------------------------

// coverIndex (re)builds the folder/MAL-ID lookups when the catalogs change.
func (m *Model) coverIndex() {
	cat, ws := fingerprint(m.catAll), fingerprint(m.wsAll)
	if m.cover.byFolder != nil && cat == m.cover.idxCat && ws == m.cover.idxWS {
		return
	}
	m.cover.idxCat, m.cover.idxWS = cat, ws
	byFolder := make(map[string]catalog.Entry, len(m.catAll)+len(m.wsAll))
	byMAL := make(map[int64]catalog.Entry)
	for _, src := range [][]catalog.Entry{m.catAll, m.wsAll} {
		for _, e := range src {
			if strings.TrimSpace(e.Image) == "" {
				continue
			}
			if f := strings.ToLower(strings.Trim(e.Folder(), "/")); f != "" {
				if _, dup := byFolder[f]; !dup {
					byFolder[f] = e
				}
			}
			if e.MALID > 0 {
				if _, dup := byMAL[e.MALID]; !dup {
					byMAL[e.MALID] = e
				}
			}
		}
	}
	m.cover.byFolder, m.cover.byMAL = byFolder, byMAL
}

// coverEntryForPath finds the catalog anime whose folder is p or its deepest
// ancestor, so every episode, season or extras folder shows its anime cover.
func (m *Model) coverEntryForPath(p string) (catalog.Entry, bool) {
	m.coverIndex()
	segs := paths.SplitRemote(p)
	for l := len(segs); l >= 1; l-- {
		if e, ok := m.cover.byFolder[strings.ToLower(strings.Join(segs[:l], "/"))]; ok {
			return e, true
		}
	}
	return catalog.Entry{}, false
}

func (m *Model) coverEntryForMAL(id int64) (catalog.Entry, bool) {
	if id <= 0 {
		return catalog.Entry{}, false
	}
	m.coverIndex()
	e, ok := m.cover.byMAL[id]
	return e, ok
}

func entryCoverRef(e catalog.Entry) coverRef {
	return coverRef{key: "url:" + e.Image, title: nonEmptyStr(e.Title, e.Name), entry: e, likely: true}
}

func hintCoverRef(title string, hints ...string) coverRef {
	return coverRef{key: "hint:" + strings.ToLower(strings.Join(hints, "|")), title: title, hints: hints}
}

// focusedCoverRef returns the artwork source of the focused item of the
// current tab (empty key: none). It runs on every update and frame, so it
// only does map lookups; matching by name happens in the load command.
func (m *Model) focusedCoverRef() coverRef {
	switch m.tab {
	case TabBrowser:
		if m.browserCur < 0 || m.browserCur >= len(m.visFiles) {
			break
		}
		f := m.visFiles[m.browserCur]
		if f.Name == paths.WorldsubTargetPrefix+"/0:" {
			break
		}
		if e, ok := m.coverEntryForPath(paths.JoinRemote(m.curPath, f.Name)); ok {
			return entryCoverRef(e)
		}

	case TabSearch:
		if m.searchSource == 1 {
			if m.nyaaCur >= 0 && m.nyaaCur < len(m.nyaaItems) {
				if t := strings.TrimSpace(nyaa.ExtractCleanAnimeTitle(m.nyaaItems[m.nyaaCur].Title)); t != "" {
					return hintCoverRef(t, t)
				}
			}
			break
		}
		if m.gSearchCur < 0 || m.gSearchCur >= len(m.gSearchHits) {
			break
		}
		h := m.gSearchHits[m.gSearchCur]
		if e, ok := m.coverEntryForPath(h.Path); ok {
			return entryCoverRef(e)
		}
		if e, ok := m.coverEntryForMAL(h.MALID); ok {
			return entryCoverRef(e)
		}

	case TabCatalog:
		if m.catCur >= 0 && m.catCur < len(m.catVis) {
			if e := m.catVis[m.catCur]; strings.TrimSpace(e.Image) != "" {
				return entryCoverRef(e)
			}
		}

	case TabMAL:
		if !m.malConnected || m.malCur < 0 || m.malCur >= len(m.malVis) {
			break
		}
		it := m.malVis[m.malCur]
		if it.AnitsuEntry != nil && strings.TrimSpace(it.AnitsuEntry.Image) != "" {
			return entryCoverRef(*it.AnitsuEntry)
		}
		if u := strings.TrimSpace(it.Item.Node.MainPicture.URL()); u != "" {
			return coverRef{key: "url:" + u, title: it.Item.Node.Title, url: u, likely: true}
		}
		if e, ok := m.coverEntryForMAL(it.Item.Node.ID); ok {
			return entryCoverRef(e)
		}

	case TabRemote:
		if m.remoteCur < 0 || m.remoteCur >= len(m.remoteVis) {
			break
		}
		e := m.remoteVis[m.remoteCur]
		if bucketFolderRe.MatchString(strings.TrimSpace(e.Name)) {
			break
		}
		if e.IsArchive || e.IsDir || fileIcon(e.Name, false) == glyphVideo {
			hints := []string{e.Name}
			// Seasons and episodes of an uploaded anime folder fall back to
			// the folder's name (containers are named after the anime).
			if dir, name := remoteParent(e.RemotePath); !e.IsArchive && name != "" &&
				!bucketFolderRe.MatchString(name) && !strings.EqualFold(dir, strings.TrimRight(m.settings.DefaultRemote, "/")) {
				hints = append(hints, name)
			}
			return hintCoverRef(e.Name, hints...)
		}

	case TabLocal:
		if m.localCur < 0 || m.localCur >= len(m.localVis) {
			break
		}
		e := m.localVis[m.localCur]
		switch {
		case e.IsDir:
			return coverRef{key: "dir:" + e.Path, title: e.Name, dirs: []string{e.Path}, hints: []string{e.Name}}
		case fileIcon(e.Name, false) == glyphImage:
			return coverRef{key: "file:" + e.Path, title: e.Name, file: e.Path, likely: true}
		case m.localDir != "":
			// Episodes share their anime's cover, which sits at the anime
			// root (above season/release subfolders): probe two levels up.
			dirs := []string{m.localDir}
			hints := []string{filepath.Base(m.localDir)}
			for d := m.localDir; len(dirs) < 3; {
				parent := filepath.Dir(d)
				if parent == d {
					break
				}
				if len(hints) < 2 {
					hints = append(hints, filepath.Base(parent))
				}
				dirs = append(dirs, parent)
				d = parent
			}
			return coverRef{key: "dir:" + m.localDir + "|up", title: filepath.Base(m.localDir), dirs: dirs, hints: hints}
		}
	}
	return coverRef{}
}

// remoteParent splits off the folder holding an rclone path:
// "gdrive:A/B/c" → ("gdrive:A/B", "B"); "gdrive:c" → ("", "").
func remoteParent(p string) (dir, name string) {
	i := strings.LastIndex(strings.TrimRight(p, "/"), "/")
	if i < 0 {
		return "", ""
	}
	dir = p[:i]
	name = dir[strings.LastIndexAny(dir, "/:")+1:]
	return dir, name
}

// ---------------------------------------------------------------------------
// Loading (debounced, off the UI goroutine)
// ---------------------------------------------------------------------------

// syncCover runs after every update. When the focused item's artwork changed
// and is not cached, it schedules a debounced load.
func (m *Model) syncCover() tea.Cmd {
	if !m.coverWanted() {
		m.cover.want = coverRef{}
		return nil
	}
	ref := m.focusedCoverRef()
	if ref.key == m.cover.want.key {
		return nil
	}
	m.cover.want = ref
	if ref.key == "" || m.cover.loading[ref.key] {
		return nil
	}
	if it, ok := m.cover.items[ref.key]; ok && !it.expired() {
		m.cover.touch(ref.key)
		return nil
	}
	key := ref.key
	return tea.Tick(coverDebounce, func(time.Time) tea.Msg { return msgCoverDebounce{key: key} })
}

func (m *Model) onCoverDebounce(msg msgCoverDebounce) tea.Cmd {
	ref := m.cover.want
	if msg.key == "" || msg.key != ref.key || m.cover.loading[ref.key] {
		return nil
	}
	if it, ok := m.cover.items[ref.key]; ok && !it.expired() {
		return nil
	}
	m.cover.loading[ref.key] = true
	fetch := m.coverFetch
	if fetch == nil {
		fetch = fetchCoverData
	}
	ctx := m.ctx
	sources := [][]catalog.Entry{m.catAll, m.wsAll}
	return func() tea.Msg {
		data, title, err := fetch(ctx, ref, sources)
		if err != nil {
			return msgCoverLoaded{key: ref.key, err: err}
		}
		img, err := termimg.Prepare(data, coverMaxSide, coverBg)
		return msgCoverLoaded{key: ref.key, img: img, title: title, err: err}
	}
}

func (m *Model) onCoverLoaded(msg msgCoverLoaded) {
	delete(m.cover.loading, msg.key)
	m.cover.put(msg.key, &coverItem{img: msg.img, err: msg.err, title: msg.title, at: time.Now()})
}

// fetchCoverData gets the image bytes for ref: a local file, the catalog's
// cached cover, a MAL picture, a cover file in local folders, or the catalog
// entry its names match. title is the matched catalog title (hint matches).
func fetchCoverData(ctx context.Context, ref coverRef, sources [][]catalog.Entry) (data []byte, title string, err error) {
	switch {
	case ref.file != "":
		data, err = readLocalImage(ref.file)
		return data, "", err
	case strings.TrimSpace(ref.entry.Image) != "":
		data, _, err = catalog.FetchCoverBytes(ctx, ref.entry)
		return data, "", err
	case ref.url != "":
		data, err = catalog.FetchImageURL(ctx, ref.url)
		return data, "", err
	}
	for _, dir := range ref.dirs {
		if f := findLocalCover(dir); f != "" {
			if data, err := readLocalImage(f); err == nil {
				return data, "", nil
			}
		}
	}
	// Hint-major: the item's own name in any catalog beats its folder's name.
	for _, h := range ref.hints {
		for _, entries := range sources {
			if e, ok := catalog.MatchByHints([]string{h}, entries); ok && strings.TrimSpace(e.Image) != "" {
				data, _, err = catalog.FetchCoverBytes(ctx, e)
				return data, nonEmptyStr(e.Title, e.Name), err
			}
		}
	}
	return nil, "", errNoCover
}

// findLocalCover returns the artwork file of dir (case-insensitive), if any.
func findLocalCover(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	byName := make(map[string]string, 4)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		for _, want := range localCoverNames {
			if lower == want {
				byName[lower] = e.Name()
				break
			}
		}
	}
	for _, want := range localCoverNames {
		if real, ok := byName[want]; ok {
			return filepath.Join(dir, real)
		}
	}
	return ""
}

func readLocalImage(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > coverMaxFileSize {
		return nil, termimg.ErrTooLarge
	}
	return io.ReadAll(io.LimitReader(f, coverMaxFileSize+1))
}

// ---------------------------------------------------------------------------
// Drawing
// ---------------------------------------------------------------------------

// coverLookup returns ref's cached artwork; pending reports a load that is
// queued or in flight for it.
func (m *Model) coverLookup(ref coverRef) (it *coverItem, pending bool) {
	if ref.key == "" {
		return nil, false
	}
	if it, ok := m.cover.items[ref.key]; ok {
		return it, false
	}
	return nil, ref.key == m.cover.want.key || m.cover.loading[ref.key]
}

// coverBlock renders ref's artwork within maxCols×maxRows — or, while a
// likely cover loads, a placeholder of the expected size so the text around
// it does not jump. Lines are exactly cols cells wide. ok=false: draw nothing.
func (m *Model) coverBlock(ref coverRef, maxCols, maxRows int) (lines []string, cols, rows int, ok bool) {
	if !m.coversEnabled() || ref.key == "" || maxCols < 4 || maxRows < 3 {
		return nil, 0, 0, false
	}
	it, pending := m.coverLookup(ref)
	switch {
	case it != nil && it.img != nil:
		b := it.img.Bounds()
		cols, rows = termimg.FitCells(b.Dx(), b.Dy(), maxCols, maxRows, m.cover.aspect)
		if m.cover.backdrop {
			return coverBlank(cols, rows), cols, rows, true
		}
		rk := coverRenderKey{cols: cols, rows: rows, mode: m.cover.mode, sym: m.coverSymbols(), fill: m.cover.fill}
		lines = it.renders[rk]
		if lines == nil {
			lines = termimg.Render(it.img, cols, rows, rk.mode, rk.sym, rk.fill)
			if it.renders == nil || len(it.renders) >= coverRenderCap {
				it.renders = make(map[coverRenderKey][]string, 2)
			}
			it.renders[rk] = lines
		}
		return lines, cols, rows, len(lines) == rows
	case it == nil && pending && ref.likely:
		cols, rows = termimg.FitCells(posterW, posterH, maxCols, maxRows, m.cover.aspect)
		if m.cover.backdrop {
			return coverBlank(cols, rows), cols, rows, true
		}
		return coverPlaceholder(cols, rows), cols, rows, true
	}
	return nil, 0, 0, false
}

// coverBlank keeps a cover's place in the dimmed layer under a modal: the
// backdrop drops all colors, and a colorless image is just block glyphs.
func coverBlank(cols, rows int) []string {
	lines := make([]string, rows)
	for i := range lines {
		lines[i] = strings.Repeat(" ", cols)
	}
	return lines
}

// coverPlaceholder is a quiet poster-shaped block shown while a cover loads.
func coverPlaceholder(cols, rows int) []string {
	st := lipgloss.NewStyle().Background(colorSurface2).Foreground(colorDim)
	lines := make([]string, rows)
	for i := range lines {
		txt := ""
		if i == rows/2 {
			txt = glyphImage
		}
		pad := max(0, cols-ansi.StringWidth(txt))
		lines[i] = st.Render(strings.Repeat(" ", pad/2) + txt + strings.Repeat(" ", pad-pad/2))
	}
	return lines
}

// inspectorCover returns the cover lines for the details panel, centered in
// innerW and sized to the rows the text details leave (≤ 60% of the panel),
// and records the tap zone. used is the number of text rows already needed.
func (m *Model) inspectorCover(ref coverRef, innerW, bodyH, used int) []string {
	maxRows := min(bodyH-used, bodyH*3/5)
	lines, cols, rows, ok := m.coverBlock(ref, innerW, maxRows)
	if !ok || rows < 4 {
		return nil
	}
	pad := (innerW - cols) / 2
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.Repeat(" ", pad) + l
	}
	x0 := m.frame.inspX + 2 + pad // border + padding
	y0 := m.frame.bodyY + 1       // top border
	m.frame.coverHit = [4]int{x0, y0, x0 + cols, y0 + rows}
	return out
}

// coverPreviewCard is the narrow-screen (9:20) preview with the poster beside
// the title. ok=false when the item has no artwork or the list would lose too
// many rows; callers then fall back to the text-only preview.
func (m *Model) coverPreviewCard(w, h, topCount int, name, meta, fullPath string) (string, int, bool) {
	ref := m.focusedCoverRef()
	if ref.key == "" || m.height < coverCardMinH { // same rule as coverWanted
		return "", 0, false
	}
	// Up to 40% of the pane and 45% of the width, while the list keeps 8
	// rows (four 2-line entries) under the divider.
	avail := h - topCount
	rows := min(coverCardMaxRows, max(coverCardMinRows, avail*2/5), avail-1-8)
	if rows < coverCardMinRows {
		return "", 0, false
	}
	cover, cols, crow, ok := m.coverBlock(ref, max(8, w*9/20), rows)
	if !ok {
		return "", 0, false
	}
	textW := w - cols - 3
	if textW < 12 {
		return "", 0, false
	}

	surf := lipgloss.NewStyle().Background(colorSurface)
	titleSt := lipgloss.NewStyle().Bold(true).Foreground(colorText).Background(colorSurface)
	subSt := lipgloss.NewStyle().Foreground(colorCyan).Background(colorSurface)
	pathSt := lipgloss.NewStyle().Foreground(colorMuted).Background(colorSurface)

	// Matched anime, meta and path each start on their own line: the column
	// is narrow, and a " · " joined paragraph wraps into dangling separators.
	type cardLine struct {
		text string
		st   lipgloss.Style
	}
	var sub []cardLine
	addPara := func(s string, st lipgloss.Style) {
		if strings.TrimSpace(s) == "" {
			return
		}
		for _, l := range strings.Split(wrapWords(s, textW), "\n") {
			sub = append(sub, cardLine{l, st})
		}
	}
	if it, _ := m.coverLookup(ref); it != nil && it.title != "" && !strings.EqualFold(it.title, name) {
		addPara(it.title, subSt)
	}
	addPara(meta, subSt)
	if fullPath != "" && fullPath != name {
		addPara(fullPath, pathSt)
	}
	titleCap := crow
	if len(sub) > 0 {
		titleCap = max(1, crow-1)
	}
	tl := capLines(strings.Split(wrapWords(name, textW), "\n"), titleCap, textW)
	if room := crow - len(tl); len(sub) > room {
		sub = sub[:room]
		if room > 0 {
			sub[room-1].text = truncW(sub[room-1].text, max(2, textW-1)) + "…"
		}
	}

	out := make([]string, 0, crow+1)
	out = append(out, dividerLine(w))
	for i := 0; i < crow; i++ {
		var txt string
		switch {
		case i < len(tl):
			txt = titleSt.Render(padRightW(tl[i], textW))
		case i-len(tl) < len(sub):
			l := sub[i-len(tl)]
			txt = l.st.Render(padRightW(l.text, textW))
		default:
			txt = surf.Render(strings.Repeat(" ", textW))
		}
		out = append(out, surf.Render(" ")+cover[i]+surf.Render(" ")+txt+surf.Render(" "))
	}
	y0 := m.frame.bodyY + h - crow // the card sits at the bottom of the pane
	m.frame.coverHit = [4]int{1, y0, 1 + cols, y0 + crow}
	return strings.Join(out, "\n"), crow + 1, true
}

// capLines keeps at most n lines, marking a cut with "…".
func capLines(lines []string, n, w int) []string {
	if n <= 0 {
		return nil
	}
	if len(lines) <= n {
		return lines
	}
	lines = lines[:n]
	lines[n-1] = truncW(lines[n-1], max(2, w-1)) + "…"
	return lines
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// ---------------------------------------------------------------------------
// Viewer modal (V): the focused item's cover at full size; ↑↓ walk the list
// like a gallery.
// ---------------------------------------------------------------------------

func (m *Model) openCoverModal() {
	switch {
	case !m.settings.ShowCovers:
		m.setToast("Capas desativadas — ative em 9 Config. › Exibir capas", true)
	case m.cover.mode == termimg.ModeOff:
		m.setToast("Terminal sem cores 256/true color: não dá para desenhar capas", true)
	case m.focusedCoverRef().key == "":
		m.setToast("Nenhuma capa para o item em foco", true)
	default:
		m.modal = ModalCover
	}
}

// focusedPosition reports the cursor and item count of the current list.
func (m *Model) focusedPosition() (cur, total int) {
	switch m.tab {
	case TabBrowser:
		return m.browserCur, len(m.visFiles)
	case TabSearch:
		if m.searchSource == 1 {
			return m.nyaaCur, len(m.nyaaItems)
		}
		return m.gSearchCur, len(m.gSearchHits)
	case TabCatalog:
		return m.catCur, len(m.catVis)
	case TabMAL:
		return m.malCur, len(m.malVis)
	case TabRemote:
		return m.remoteCur, len(m.remoteVis)
	case TabLocal:
		return m.localCur, len(m.localVis)
	}
	return 0, 0
}

// stepFocus moves the current list's cursor by delta (clamped); list views
// scroll themselves to keep the cursor visible.
func (m *Model) stepFocus(delta int) {
	cur, total := m.focusedPosition()
	if total == 0 {
		return
	}
	next := min(total-1, max(0, cur+delta))
	switch m.tab {
	case TabBrowser:
		m.browserCur = next
	case TabSearch:
		if m.searchSource == 1 {
			m.nyaaCur = next
		} else {
			m.gSearchCur = next
		}
	case TabCatalog:
		m.catCur = next
	case TabMAL:
		m.malCur = next
	case TabRemote:
		m.remoteCur = next
	case TabLocal:
		m.localCur = next
	}
}

func (m *Model) handleCoverModalKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "V", "v", "q", "enter":
		m.modal = ModalNone
	case "up", "k", "left", "h", "shift+tab":
		m.stepFocus(-1)
	case "down", "j", "right", "l", "tab":
		m.stepFocus(1)
	case "pgup":
		m.stepFocus(-10)
	case "pgdown":
		m.stepFocus(10)
	case "g", "home":
		m.stepFocus(-1 << 30)
	case "G", "end":
		m.stepFocus(1 << 30)
	}
	return m, nil
}

func (m *Model) viewCoverModal(w, h int) string {
	boxW := min(w-2, 100)
	if boxW < 26 {
		boxW = max(20, w)
	}
	innerW := max(10, boxW-4)
	availH := max(3, h-2-modalPadV(h)*2)

	ref := m.focusedCoverRef()
	name, meta, fullPath := m.focusedItemDetails()
	it, pending := m.coverLookup(ref)
	if it != nil && it.title != "" && !strings.EqualFold(it.title, name) {
		meta = joinNonEmpty(" · ", "Anime: "+it.title, meta)
	}
	badge := ""
	if cur, total := m.focusedPosition(); total > 0 {
		badge = fmt.Sprintf("%d/%d", cur+1, total)
	}
	hint := "↑↓ Anterior/próximo · Esc Fechar"
	if boxW < 44 {
		hint = "↑↓ Navegar · Esc"
	}

	caption := func(width, maxLines int) []string {
		var out []string
		for _, l := range strings.Split(wrapWords(name, width), "\n") {
			out = append(out, lipgloss.NewStyle().Bold(true).Foreground(colorText).Render(l))
		}
		if meta != "" {
			for _, l := range strings.Split(wrapWords(meta, width), "\n") {
				out = append(out, styleCyan.Render(l))
			}
		}
		if fullPath != "" && fullPath != name {
			for _, l := range strings.Split(wrapWords(fullPath, width), "\n") {
				out = append(out, styleDim.Render(l))
			}
		}
		if len(out) > maxLines {
			out = out[:max(0, maxLines)]
		}
		return out
	}
	status := func() []string {
		switch {
		case pending:
			return []string{styleCyan.Render(m.spin() + " Carregando capa…")}
		case it != nil && it.err != nil:
			msg := it.err.Error()
			if errors.Is(it.err, errNoCover) {
				msg = "Nenhuma capa encontrada para este item."
			}
			return []string{styleAmber.Render("Capa indisponível"), styleMuted.Render(truncW(msg, innerW))}
		case it != nil && it.img != nil: // loaded, but the window is too small
			return []string{styleMuted.Render(truncW("Aumente a janela para ver a capa.", innerW))}
		}
		return []string{styleMuted.Render("Sem capa para este item.")}
	}

	var body []string
	if innerW >= 60 && availH >= 8 {
		// Side by side: poster on the left, caption on the right.
		if lines, cols, rows, ok := m.coverBlock(ref, innerW*55/100, availH); ok {
			text := caption(innerW-cols-2, availH)
			for i := 0; i < max(rows, len(text)); i++ {
				left := strings.Repeat(" ", cols)
				if i < rows {
					left = lines[i]
				}
				right := ""
				if i < len(text) {
					right = text[i]
				}
				body = append(body, left+"  "+right)
			}
			return m.renderModalBox(w, h, boxW, "Capa", badge, body, hint)
		}
	}
	// Stacked: poster (or its status) above the caption.
	text := caption(innerW, max(1, min(5, availH/3)))
	if lines, cols, _, ok := m.coverBlock(ref, innerW, availH-len(text)-1); ok {
		pad := strings.Repeat(" ", (innerW-cols)/2)
		for _, l := range lines {
			body = append(body, pad+l)
		}
	} else {
		body = append(body, status()...)
	}
	body = append(body, "")
	body = append(body, text...)
	return m.renderModalBox(w, h, boxW, "Capa", badge, body, hint)
}
