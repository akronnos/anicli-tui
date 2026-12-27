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
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/termimg"
	"anicli-tui/internal/transfer"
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
	coverKeepData    = 8 << 20               // image files kept for real-image covers (posters: ~50–200 KB)
	coverPhotoSide   = 2048                  // decoded size bound when encoding a real-image cover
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

var errNoCover = i18n.Error("no cover found for this item")

// coverRef identifies the artwork of the focused item and how to fetch it.
type coverRef struct {
	key      string        // cache identity ("" = the item has no cover source)
	title    string        // caption
	entry    catalog.Entry // catalog entry with Image (Anitsu / World Cloud)
	seasons  []string      // season folders of entry to look up: the first is the item's, then others worth asking for along with it
	url      string        // artwork URL without catalog entry (MAL main_picture)
	urlLarge string        // bigger rendition of url, when known
	file     string        // local image file
	dirs     []string      // local folders probed for cover.jpg, folder.jpg…
	hints    []string      // names matched against the catalog
	up       *coverRef     // what to show when nothing of the above has one
	album    *albumCover   // where an album's own picture may be: nothing else but up is set then
	likely   bool          // a cover almost surely exists: reserve its space while loading
	large    bool          // fetch the large rendition (covers drawn as real images)
}

type coverRenderKey struct {
	cols, rows int
	mode       termimg.Mode
	sym        termimg.Symbols
	fill       termimg.Fill
}

type coverItem struct {
	img     *image.RGBA
	data    []byte // the image file, for covers drawn as real images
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
	queryCell   func() (w, h int, ok bool)

	// Real images (Sixel / iTerm2 / Kitty): nil gfx = text covers only.
	gfx          *gfxStore
	out          *gfxWriter       // the program output drawing them
	detected     termimg.Protocol // what the terminal answered at startup
	queried      bool             // the terminal was asked (cover_graphics was not off)
	cellW, cellH int              // cell size in pixels (0 = unknown)

	items    map[string]*coverItem
	lru      []string // least recently used first
	loading  map[string]bool
	want     coverRef  // artwork of the focused item (load target)
	backdrop bool      // drawing the dimmed layer under a modal: covers become blank space
	back     ModalKind // what the viewer was opened over

	bare map[string]time.Time // albums without a picture: until when that is taken for granted
	stop func()               // gives up the album that is looked into

	idxCat, idxWS coverIndexFP
	byFolder      map[string]catalog.Entry // lower(folder) → entry with Image
	byMAL         map[int64]catalog.Entry
	byName        map[string]catalog.Entry // by title, of what coverEntryForName was asked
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

// refreshAspect re-reads the cell shape — its pixel size, and where the
// font's block glyphs fall in it — after the terminal resized (font zoom
// changes all of them).
func (c *coverState) refreshAspect() {
	measured := false
	if c.queryAspect != nil {
		c.aspect, measured = c.queryAspect()
	}
	if c.queryFill != nil {
		c.fill = c.queryFill()
	}
	if c.queryCell != nil {
		var ok bool
		if c.cellW, c.cellH, ok = c.queryCell(); !ok {
			c.cellW, c.cellH = 0, 0
		} else if a := float64(c.cellW) / float64(c.cellH); !measured && a >= 0.25 && a <= 1 {
			c.aspect = a
		}
	}
}

type msgCoverDebounce struct{ key string }

type msgCoverLoaded struct {
	key   string
	img   *image.RGBA
	data  []byte
	title string
	err   error
	large bool // fetched for real-image covers
	album bool // it was asked for an album's own
}

// msgGfxReady: a cover finished encoding for the graphics protocol.
type msgGfxReady struct{}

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

// coverSymbols is the glyph set covers are drawn with (9 Settings › How
// covers are drawn): all block elements unless the font needs plain half blocks.
func (m *Model) coverSymbols() termimg.Symbols {
	if m.settings.CoverHalfBlocks {
		return termimg.HalfBlocks
	}
	return termimg.Blocks
}

// coverProtocol is the graphics protocol covers are drawn with (9 Config. ›
// Covers as pictures): the one detected at startup unless the setting forces
// one or turns them off. ProtoNone draws block text.
func (m *Model) coverProtocol() termimg.Protocol {
	if m.cover.gfx == nil {
		return termimg.ProtoNone
	}
	switch v := strings.ToLower(strings.TrimSpace(m.settings.CoverGraphics)); v {
	case "", "auto":
		return m.cover.detected
	case "off":
		return termimg.ProtoNone
	default:
		p, _ := termimg.ParseProtocol(v)
		return p
	}
}

// coverGraphicsLabel describes the Covers as pictures setting and its effect.
func (m *Model) coverGraphicsLabel() string {
	mode, _ := config.NormalizeCoverGraphics(m.settings.CoverGraphics)
	switch mode {
	case "off":
		return i18n.T("Off (blocks)")
	case "auto":
		switch {
		case m.cover.detected != termimg.ProtoNone:
			return i18n.F("Automatic (%s)", m.cover.detected.String())
		case m.cover.queried:
			return i18n.T("Automatic (the terminal has no support)")
		}
		return i18n.T("Automatic (open the app again to detect)")
	}
	p, _ := termimg.ParseProtocol(mode)
	return i18n.F("%s (forced)", p.String())
}

// cycleCoverGraphics steps Covers as pictures to its next value and drops the
// cached covers, so they reload in the size the new mode wants.
func (m *Model) cycleCoverGraphics() {
	cur, _ := config.NormalizeCoverGraphics(m.settings.CoverGraphics)
	modes := config.CoverGraphicsModes
	next := modes[0]
	for i, v := range modes {
		if v == cur {
			next = modes[(i+1)%len(modes)]
		}
	}
	if next == "auto" {
		next = "" // the default, left out of the config file
	}
	m.settings.CoverGraphics = next
	m.cover.items = make(map[string]*coverItem)
	m.cover.lru = nil
	m.cover.want = coverRef{}
}

// coverCellPixels is the cell size graphics are encoded for. Sixel paints
// exact pixels, so it needs the real size; iTerm2 and Kitty scale to the
// cells and only need a plausible resolution.
func (m *Model) coverCellPixels(p termimg.Protocol) (w, h int, ok bool) {
	if m.cover.cellW > 0 && m.cover.cellH > 0 {
		return m.cover.cellW, m.cover.cellH, true
	}
	if p == termimg.ProtoSixel {
		return 0, 0, false
	}
	return 12, 24, true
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
	case ModalRemotePeek:
		return m.inPeek() && m.peekHasAlbums && m.height >= coverPeekMinH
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
			if f := strings.ToLower(strings.Trim(e.Folder(), "/")); f != "" && !hasImage(byFolder[f]) {
				byFolder[f] = e
			}
			if e.MALID > 0 && !hasImage(byMAL[e.MALID]) {
				byMAL[e.MALID] = e
			}
		}
	}
	m.cover.byFolder, m.cover.byMAL, m.cover.byName = byFolder, byMAL, nil
}

// coverEntryForName finds the anime with exactly that title. Only folders of
// OSTs need it, so its table is made once one is in focus.
func (m *Model) coverEntryForName(name string) (catalog.Entry, bool) {
	m.coverIndex()
	if m.cover.byName == nil {
		m.cover.byName = make(map[string]catalog.Entry, 4*(len(m.catAll)+len(m.wsAll)))
		for _, src := range [][]catalog.Entry{m.catAll, m.wsAll} {
			for _, e := range src {
				for _, t := range e.AllTitles() {
					if k := catalog.Normalize(t); k != "" && !hasImage(m.cover.byName[k]) {
						m.cover.byName[k] = e
					}
				}
			}
		}
	}
	e := m.cover.byName[catalog.Normalize(name)]
	return e, hasImage(e)
}

func (m *Model) isAnimeName(name string) bool {
	_, ok := m.coverEntryForName(name)
	return ok
}

// coverEntryForPath finds the catalog anime whose folder is p or its deepest
// ancestor, so every episode, season or extras folder shows its anime cover.
func (m *Model) coverEntryForPath(p string) (catalog.Entry, bool) {
	e, _, ok := m.coverEntryOver(p)
	return e, ok
}

// coverEntryOver also tells how many segments of p are its folder's.
func (m *Model) coverEntryOver(p string) (e catalog.Entry, segments int, ok bool) {
	m.coverIndex()
	segs := paths.SplitRemote(p)
	for l := len(segs); l >= 1; l-- {
		if e := m.cover.byFolder[strings.ToLower(strings.Join(segs[:l], "/"))]; hasImage(e) {
			return e, l, true
		}
	}
	return catalog.Entry{}, 0, false
}

func (m *Model) coverEntryForMAL(id int64) (catalog.Entry, bool) {
	m.coverIndex()
	e := m.cover.byMAL[id]
	return e, hasImage(e)
}

func hasImage(e catalog.Entry) bool { return strings.TrimSpace(e.Image) != "" }

func entryCoverRef(e catalog.Entry) coverRef {
	return coverRef{key: "url:" + e.Image, title: nonEmptyStr(e.Title, e.Name), entry: e, likely: true}
}

// pathCoverRef is the artwork of a folder or file of the clouds: its
// season's, when it is in the folder of another season than the catalog's own
// entry, else its anime's.
func (m *Model) pathCoverRef(p string) (coverRef, bool) {
	e, ok := m.coverEntryForPath(p)
	if !ok {
		return m.ostCoverRef(p)
	}
	if f := seasons.Folder(e, p); f != "" && seasons.Asks(e, f) {
		return seasonCoverRef(e, f), true
	}
	return entryCoverRef(e), true
}

func seasonCoverRef(e catalog.Entry, season string) coverRef {
	ref := entryCoverRef(e)
	ref.key = "season:" + strings.ToLower(e.Folder()+"/"+season)
	ref.seasons = []string{season}
	return ref
}

// ostCoverRef is the artwork of what is under the cloud's OSTs, which the
// catalog doesn't tell of: that of the anime that a folder is named after, or
// of its season.
func (m *Model) ostCoverRef(p string) (coverRef, bool) {
	folders := transfer.OSTFolders(p)
	if len(folders) == 0 {
		return coverRef{}, false
	}
	e, i := transfer.OSTAnime(folders, m.coverEntryForName)
	if i < 0 {
		return hintCoverRef(folders[0], folders[0]), true
	}
	if s := transfer.AlbumSeason(e, folders[i:]); s != "" {
		return seasonCoverRef(e, s), true
	}
	return entryCoverRef(e), true
}

// folderCoverRef is the artwork of what is in a folder of this device. Episodes
// share their anime's cover, which sits at the anime root (above season/release
// subfolders): it is looked for up to two levels up.
func (m *Model) folderCoverRef(dir string) coverRef {
	ref := coverRef{key: "dir:" + dir + "|up", title: filepath.Base(dir), dirs: []string{dir}, hints: []string{filepath.Base(dir)}, up: m.ostCoverAbove(dir)}
	for d := dir; len(ref.dirs) < 3; {
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		if len(ref.hints) < 2 {
			ref.hints = append(ref.hints, filepath.Base(parent))
		}
		ref.dirs = append(ref.dirs, parent)
		d = parent
	}
	return ref
}

// ostCoverAbove is what a folder of an OST shows when it has no cover: the
// same as its anime's folder.
func (m *Model) ostCoverAbove(dir string) *coverRef {
	var names []string
	for d := dir; filepath.Dir(d) != d; d = filepath.Dir(d) {
		names = append(names, filepath.Base(d))
	}
	n := transfer.OverOST(names, m.isAnimeName)
	if n == 0 || n == len(names) {
		return nil
	}
	for range n {
		dir = filepath.Dir(dir)
	}
	ref := m.folderCoverRef(dir)
	return &ref
}

func hintCoverRef(title string, hints ...string) coverRef {
	return coverRef{key: "hint:" + strings.ToLower(strings.Join(hints, "|")), title: title, hints: hints}
}

// focusedCoverRef returns the artwork source of the focused item of the
// current tab (empty key: none). It runs on every update and frame, so it
// only does map lookups; matching by name happens in the load command.
func (m *Model) focusedCoverRef() coverRef {
	if m.inPeek() {
		return m.peekCoverRef()
	}
	switch m.tab {
	case TabBrowser:
		if m.browserCur < 0 || m.browserCur >= len(m.visFiles) {
			break
		}
		f := m.visFiles[m.browserCur]
		if f.Name == paths.WorldsubTargetPrefix+"/0:" {
			break
		}
		if ref, ok := m.browserCoverRef(f); ok {
			return ref
		}

	case TabSearch:
		if m.searchSource == searchTosho {
			if it, ok := m.focusedToshoItem(); ok {
				if t := strings.TrimSpace(nyaa.ExtractCleanAnimeTitle(it.Title)); t != "" {
					return hintCoverRef(t, t)
				}
			}
			break
		}
		if m.searchSource == searchNyaa {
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
		if ref, ok := m.pathCoverRef(h.Path); ok {
			return ref
		}
		if e, ok := m.coverEntryForMAL(h.MALID); ok {
			return entryCoverRef(e)
		}

	case TabCatalog:
		if m.catCur >= 0 && m.catCur < len(m.catVis) {
			if e := m.catVis[m.catCur]; hasImage(e) {
				return entryCoverRef(e)
			}
		}

	case TabMAL:
		if !m.malConnected || m.malCur < 0 || m.malCur >= len(m.malVis) {
			break
		}
		it := m.malVis[m.malCur]
		if it.AnitsuEntry != nil && hasImage(*it.AnitsuEntry) {
			return entryCoverRef(*it.AnitsuEntry)
		}
		if u := strings.TrimSpace(it.Item.Node.MainPicture.URL()); u != "" {
			return coverRef{key: "url:" + u, title: it.Item.Node.Title, url: u,
				urlLarge: strings.TrimSpace(it.Item.Node.MainPicture.LargeURL()), likely: true}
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
		if icon := fileIcon(e.Name, false); e.IsArchive || e.IsDir || icon == glyphVideo || icon == glyphAudio {
			return m.remoteCoverRef(e)
		}

	case TabLocal:
		if m.localCur < 0 || m.localCur >= len(m.localVis) {
			break
		}
		e := m.localVis[m.localCur]
		var ref coverRef
		switch {
		case e.IsDir:
			ref = coverRef{key: "dir:" + e.Path, title: e.Name, dirs: []string{e.Path}, hints: []string{e.Name}, up: m.ostCoverAbove(e.Path)}
		case fileIcon(e.Name, false) == glyphImage:
			return coverRef{key: "file:" + e.Path, title: e.Name, file: e.Path, likely: true}
		case m.localDir != "":
			ref = m.folderCoverRef(m.localDir)
		}
		if ref.key != "" && m.localCovers > 0 { // it may have got another one since
			ref.key += fmt.Sprintf("#%d", m.localCovers)
		}
		return ref
	}
	return coverRef{}
}

// remoteCoverRef is the artwork of an item of a remote, by its name and those
// of the folders over it, or that of its album.
func (m *Model) remoteCoverRef(e archive.RemoteEntry) coverRef {
	names, album := []string{e.Name}, "" // up to the anime's folder
	for p := e.RemotePath; ; {
		dir, name := remoteParent(p)
		if name == "" || bucketFolderRe.MatchString(name) || slices.ContainsFunc(m.settings.Remotes(), func(r string) bool { return strings.EqualFold(dir, strings.TrimRight(r, "/")) }) {
			break
		}
		names, p = append(names, name), dir
	}
	switch {
	case e.IsArchive: // named after the anime
		names = names[:1]
	case !e.IsDir && fileIcon(e.Name, false) == glyphAudio: // a song has its album's
		if names = names[1:]; len(names) == 0 {
			return coverRef{}
		}
		album, _ = remoteParent(e.RemotePath)
	}
	// Seasons and episodes of an uploaded anime folder fall back to its name.
	ref := hintCoverRef(names[0], names[:min(2, len(names))]...)
	n := transfer.OverOST(names, m.isAnimeName)
	if n > 0 && n < len(names) { // and what is in its OST
		var above []string
		if i := slices.IndexFunc(names[:n], func(f string) bool { return seasons.Named([]string{f}) != "" }); i >= 0 {
			above = names[i : i+1]
		}
		up := hintCoverRef(names[n], slices.Concat(above, names[n:min(n+2, len(names))])...)
		ref.up, ref.key = &up, "hint:"+strings.ToLower(strings.Join(names, "/"))
	}
	if n > 0 && e.IsDir && !e.IsArchive {
		album = e.RemotePath
	}
	if album != "" {
		opts := m.coverSource()
		return m.albumCoverRef("remote:"+album, names[0], ref, albumCover{wait: coverDebounce, find: func(ctx context.Context) ([]byte, error) {
			return player.RemoteCover(ctx, album, opts)
		}})
	}
	return ref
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
	if m.modal == ModalNone {
		m.closePeekBox()
	}
	ref := coverRef{}
	if m.coverWanted() {
		ref = m.focusedCoverRef()
	}
	if ref.key == m.cover.want.key {
		return nil
	}
	m.cover.want = ref
	if m.cover.stop != nil {
		m.cover.stop()
		m.cover.stop = nil
	}
	if ref.album != nil && m.cover.items[ref.up.key] != nil {
		m.cover.touch(ref.up.key) // it is shown meanwhile
	}
	if ref.key == "" || m.cover.loading[ref.key] {
		return nil
	}
	if it, ok := m.cover.items[ref.key]; ok && !it.expired() {
		m.cover.touch(ref.key)
		return nil
	}
	key, wait := ref.key, coverDebounce
	if ref.album != nil {
		wait = ref.album.wait
	}
	return tea.Tick(wait, func(time.Time) tea.Msg { return msgCoverDebounce{key: key} })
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
	if ref.album != nil {
		ctx, m.cover.stop = context.WithCancel(ctx)
	}
	sources := [][]catalog.Entry{m.catAll, m.wsAll}
	ref.large = m.coverProtocol() != termimg.ProtoNone
	if len(ref.seasons) > 0 && m.tab == TabBrowser && strings.EqualFold(strings.Trim(m.curPath, "/"), strings.Trim(ref.entry.Folder(), "/")) {
		for _, f := range m.visFiles { // the other seasons on the list, in the same request
			if f.IsDirectory && f.Name != ref.seasons[0] {
				ref.seasons = append(ref.seasons, f.Name)
			}
		}
	}
	return func() tea.Msg {
		data, title, err := fetch(ctx, ref, sources)
		if err != nil {
			return msgCoverLoaded{key: ref.key, err: err, large: ref.large, album: ref.album != nil}
		}
		img, err := termimg.Prepare(data, coverMaxSide, coverBg)
		if err != nil || !ref.large || len(data) > coverKeepData {
			data = nil // drawn as text only
		}
		return msgCoverLoaded{key: ref.key, img: img, data: data, title: title, err: err, large: ref.large, album: ref.album != nil && err != nil}
	}
}

func (m *Model) onCoverLoaded(msg msgCoverLoaded) {
	delete(m.cover.loading, msg.key)
	if msg.large != (m.coverProtocol() != termimg.ProtoNone) {
		// Fetched before Covers as pictures changed: load it again for the new mode.
		if m.cover.want.key == msg.key {
			m.cover.want = coverRef{}
		}
		return
	}
	if msg.album {
		m.onAlbumBare(msg.key, msg.err)
		return
	}
	m.cover.put(msg.key, &coverItem{img: msg.img, data: msg.data, err: msg.err, title: msg.title, at: time.Now()})
}

// fetchCoverData gets the image bytes for ref: a local file, the catalog's
// cached cover, a MAL picture, a cover file in local folders, or the catalog
// entry its names match. title is the matched catalog title (hint matches).
// With ref.large, CDN artwork comes in its bigger rendition when there is one.
func fetchCoverData(ctx context.Context, ref coverRef, sources [][]catalog.Entry) (data []byte, title string, err error) {
	fetchEntry := catalog.FetchCoverBytes
	if ref.large {
		fetchEntry = catalog.FetchCoverBytesLarge
	}
	switch {
	case ref.album != nil:
		data, err = fetchAlbumCover(ctx, ref)
		return data, "", err
	case ref.file != "":
		data, err = readLocalImage(ref.file)
		return data, "", err
	case len(ref.seasons) > 0:
		if data, title, ok := fetchSeasonCover(ctx, ref.entry, ref.seasons, ref.large); ok {
			return data, title, nil
		}
		data, _, err = fetchEntry(ctx, ref.entry)
		return data, "", err
	case strings.TrimSpace(ref.entry.Image) != "":
		data, _, err = fetchEntry(ctx, ref.entry)
		return data, "", err
	case ref.url != "":
		if ref.large && ref.urlLarge != "" && ref.urlLarge != ref.url {
			if data, err := catalog.FetchImageURL(ctx, ref.urlLarge); err == nil {
				return data, "", nil
			}
			ref.large = false
		}
		data, _, err = catalog.FetchCoverURL(ctx, ref.url, ref.large)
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
				if s := seasons.Named(ref.hints); s != "" {
					if data, title, ok := fetchSeasonCover(ctx, e, []string{s}, ref.large); ok {
						return data, title, nil
					}
				}
				data, _, err = fetchEntry(ctx, e)
				return data, nonEmptyStr(e.Title, e.Name), err
			}
		}
	}
	if ref.up != nil {
		up := *ref.up
		up.large = ref.large
		return fetchCoverData(ctx, up, sources)
	}
	return nil, "", errNoCover
}

// fetchSeasonCover gets the cover of the first of the season folders of e.
// Without one (not a season of its own, unknown or offline), ok is false: the
// anime's cover will do.
func fetchSeasonCover(ctx context.Context, e catalog.Entry, folders []string, large bool) (data []byte, title string, ok bool) {
	known, _ := seasons.Lookup(ctx, e, folders)
	s := known[folders[0]]
	if s.Image == "" {
		return nil, "", false
	}
	data, _, err := catalog.FetchCoverURL(ctx, s.Image, large)
	return data, s.Title, err == nil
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
		if lines := m.coverPhoto(ref.key, it, cols, rows); lines != nil {
			return lines, cols, rows, true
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
		w := posterW
		if ref.album != nil && ref.album.there {
			w = posterH // those of albums are square
		}
		cols, rows = termimg.FitCells(w, posterH, maxCols, maxRows, m.cover.aspect)
		if m.cover.backdrop {
			return coverBlank(cols, rows), cols, rows, true
		}
		return coverPlaceholder(cols, rows), cols, rows, true
	}
	return nil, 0, 0, false
}

// coverPhoto returns the cells of a cover drawn as a real image: blank rows
// carrying the markers gfxWriter draws the image at. nil while the image is
// still being encoded (or cannot be): the caller draws it in blocks.
func (m *Model) coverPhoto(key string, it *coverItem, cols, rows int) []string {
	proto := m.coverProtocol()
	if proto == termimg.ProtoNone || len(it.data) == 0 {
		return nil
	}
	cw, ch, ok := m.coverCellPixels(proto)
	if !ok {
		return nil
	}
	data := it.data
	// it.at tells reloads apart (a local cover.jpg replaced meanwhile).
	gkey := fmt.Sprintf("%s|%d|%dx%d|%dx%d|%v", key, it.at.UnixNano(), cols, rows, cw, ch, proto)
	id, ok := m.cover.gfx.ready(gkey, func(id uint32) (*termimg.Graphic, error) {
		img, err := termimg.Prepare(data, min(coverPhotoSide, 2*max(cols*cw, rows*ch)), coverBg)
		if err != nil {
			return nil, err
		}
		return termimg.EncodeGraphic(img, cols, rows, cw, ch, proto, id)
	})
	if !ok {
		return nil
	}
	blank := strings.Repeat(" ", cols)
	lines := make([]string, rows)
	for r := range lines {
		lines[r] = gfxMarker(id, r) + blank
	}
	return lines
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
	ref := m.shownCoverRef()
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
			sub[room-1].text = markCut(sub[room-1].text, textW)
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
	lines[n-1] = markCut(lines[n-1], w)
	return lines
}

// markCut ends a line with the "…" of the text that didn't fit.
func markCut(s string, w int) string {
	return truncW(strings.TrimRight(s, " ")+"…", w)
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
		m.setToast(i18n.T("Covers are off — turn them on in 9 Settings › Show covers"), true)
	case m.cover.mode == termimg.ModeOff:
		m.setToast(i18n.T("The terminal has no 256 colours/true color: covers can't be drawn"), true)
	case m.focusedCoverRef().key == "":
		m.setToast(i18n.T("No cover for the item in focus"), true)
	default:
		m.cover.back, m.modal = m.modal, ModalCover
	}
}

// focusedPosition reports the cursor and item count of the current list.
func (m *Model) focusedPosition() (cur, total int) {
	if m.inPeek() {
		return m.peekCur, len(m.peekRows)
	}
	switch m.tab {
	case TabBrowser:
		return m.browserCur, len(m.visFiles)
	case TabSearch:
		switch m.searchSource {
		case searchNyaa:
			return m.nyaaCur, len(m.nyaaItems)
		case searchTosho:
			return m.tosho.cur, len(m.tosho.items)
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
	if m.inPeek() {
		m.peekCur = next
		return
	}
	switch m.tab {
	case TabBrowser:
		m.browserCur = next
	case TabSearch:
		switch m.searchSource {
		case searchNyaa:
			m.nyaaCur = next
		case searchTosho:
			m.tosho.cur = next
		default:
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
	case "V", "v", "q", "enter", "esc":
		m.modal = m.cover.back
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

	ref := m.shownCoverRef()
	name, meta, fullPath := m.focusedItemDetails()
	it, pending := m.coverLookup(ref)
	if it != nil && it.title != "" && !strings.EqualFold(it.title, name) {
		meta = joinNonEmpty(" · ", "Anime: "+it.title, meta)
	}
	badge := ""
	if cur, total := m.focusedPosition(); total > 0 {
		badge = fmt.Sprintf("%d/%d", cur+1, total)
	}
	hint := i18n.T("↑↓ Previous/next · Esc Close")
	if boxW < 44 {
		hint = i18n.T("↑↓ Navigate · Esc")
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
			return []string{styleCyan.Render(i18n.F("%s Loading cover…", m.spin()))}
		case it != nil && it.err != nil:
			msg := it.err.Error()
			if errors.Is(it.err, errNoCover) {
				msg = i18n.T("No cover found for this item.")
			}
			return append([]string{styleAmber.Render(i18n.T("Cover not available"))}, wrapStyled(styleMuted.Render(msg), innerW)...)
		case it != nil && it.img != nil: // loaded, but the window is too small
			return wrapStyled(styleMuted.Render(i18n.T("Enlarge the window to see the cover.")), innerW)
		}
		return []string{styleMuted.Render(i18n.T("No cover for this item."))}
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
			return m.renderModalBox(w, h, boxW, i18n.T("Cover"), badge, body, hint)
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
	return m.renderModalBox(w, h, boxW, i18n.T("Cover"), badge, body, hint)
}
