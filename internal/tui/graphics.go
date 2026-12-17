package tui

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"

	"anicli-tui/internal/termimg"
)

// ---------------------------------------------------------------------------
// Photo-like covers through a terminal graphics protocol (Sixel, iTerm2
// inline images, Kitty).
//
// Bubble Tea v1 only knows text: each frame it rewrites the lines that
// changed. Covers are therefore laid out as text — blank cells tagged with
// an invisible marker per row (gfxMarker) — and gfxWriter, which sits
// between the renderer and the terminal, strips the markers, finds where
// they ended up on screen and draws the images there after the frame:
//
//   - a cover that appears, moves or changes changes its marker, so the
//     renderer rewrites all of its rows (erasing any old image) and the
//     writer draws the new one;
//   - a row the renderer rewrote for other reasons (the list beside it
//     scrolled) lost its image cells, so the writer repaints that row's
//     strip; untouched rows keep theirs.
// ---------------------------------------------------------------------------

// gfxMarkerPrefix opens an APC string: zero width for lipgloss and the
// renderer, never reaching the terminal.
const gfxMarkerPrefix = "\x1b_anicli-img;"

// gfxMarker tags the first cell of row r of graphic id.
func gfxMarker(id uint32, r int) string {
	return gfxMarkerPrefix + strconv.FormatUint(uint64(id), 10) + ";" + strconv.Itoa(r) + "\x1b\\"
}

// stripGfxMarkers removes every marker from p (p itself when it has none).
func stripGfxMarkers(p []byte) []byte {
	i := bytes.Index(p, []byte(gfxMarkerPrefix))
	if i < 0 {
		return p
	}
	out := make([]byte, 0, len(p))
	for i >= 0 {
		out = append(out, p[:i]...)
		end := bytes.Index(p[i:], []byte("\x1b\\"))
		if end < 0 {
			return out
		}
		p = p[i+end+2:]
		i = bytes.Index(p, []byte(gfxMarkerPrefix))
	}
	return append(out, p...)
}

// ---------------------------------------------------------------------------
// Encoded graphics: keyed by cover × cell box × cell pixels × protocol,
// encoded one at a time off the UI goroutine (the newest request wins).
// ---------------------------------------------------------------------------

// gfxStoreCap bounds the encoded graphics kept (≈50–800 KB each).
const gfxStoreCap = 12

type gfxEntry struct {
	key string
	id  uint32
	g   *termimg.Graphic // nil: encoding failed (the cover stays in blocks)
}

type gfxJob struct {
	key string
	run func(id uint32) (*termimg.Graphic, error)
}

type gfxStore struct {
	mu      sync.Mutex
	items   map[string]*gfxEntry
	byID    map[uint32]*gfxEntry
	lru     []string // least recently used first
	nextID  uint32
	queued  *gfxJob
	running string
	wake    chan struct{}
	started bool
	ctx     context.Context
	notify  func()   // a graphic finished encoding: redraw
	freed   []uint32 // Kitty images evicted, to release in the terminal
	inline  bool     // tests: encode synchronously inside ready
}

func newGfxStore(ctx context.Context) *gfxStore {
	if ctx == nil {
		ctx = context.Background()
	}
	return &gfxStore{
		items: make(map[string]*gfxEntry),
		byID:  make(map[uint32]*gfxEntry),
		// Kitty image IDs are shared by everything running in the terminal
		// window: start somewhere unlikely to collide.
		nextID: 1<<24 + rand.Uint32N(1<<30),
		wake:   make(chan struct{}, 1),
		ctx:    ctx,
	}
}

func (s *gfxStore) setNotify(f func()) {
	s.mu.Lock()
	s.notify = f
	s.mu.Unlock()
}

// ready returns the ID of the graphic stored under key. When there is none
// it queues run (replacing any request not yet started) and reports false;
// the caller draws the cover in blocks meanwhile and is notified when done.
func (s *gfxStore) ready(key string, run func(id uint32) (*termimg.Graphic, error)) (uint32, bool) {
	s.mu.Lock()
	if e, ok := s.items[key]; ok {
		s.touch(key)
		s.mu.Unlock()
		return e.id, e.g != nil
	}
	if s.running == key || (s.queued != nil && s.queued.key == key) {
		s.mu.Unlock()
		return 0, false
	}
	if s.inline {
		id := s.newID()
		s.mu.Unlock()
		g, _ := run(id)
		s.mu.Lock()
		s.put(&gfxEntry{key: key, id: id, g: g})
		s.mu.Unlock()
		return id, g != nil
	}
	s.queued = &gfxJob{key: key, run: run}
	if !s.started {
		s.started = true
		go s.work()
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return 0, false
}

func (s *gfxStore) newID() uint32 {
	s.nextID++
	if s.nextID == 0 {
		s.nextID = 1
	}
	return s.nextID
}

func (s *gfxStore) work() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		for {
			s.mu.Lock()
			job := s.queued
			s.queued = nil
			if job == nil {
				s.mu.Unlock()
				break
			}
			s.running = job.key
			id := s.newID()
			s.mu.Unlock()

			g, _ := job.run(id)

			s.mu.Lock()
			s.running = ""
			s.put(&gfxEntry{key: job.key, id: id, g: g})
			notify := s.notify
			s.mu.Unlock()
			if notify != nil {
				notify()
			}
		}
	}
}

func (s *gfxStore) touch(key string) {
	for i, k := range s.lru {
		if k == key {
			s.lru = append(s.lru[:i], s.lru[i+1:]...)
			break
		}
	}
	s.lru = append(s.lru, key)
}

func (s *gfxStore) put(e *gfxEntry) {
	s.items[e.key] = e
	s.byID[e.id] = e
	s.touch(e.key)
	for len(s.lru) > gfxStoreCap {
		old := s.items[s.lru[0]]
		s.lru = s.lru[1:]
		delete(s.items, old.key)
		delete(s.byID, old.id)
		if old.g != nil && old.g.Proto == termimg.ProtoKitty {
			s.freed = append(s.freed, old.g.ImageID)
		}
	}
}

// graphic returns the graphic with id (nil when unknown or evicted).
func (s *gfxStore) graphic(id uint32) *termimg.Graphic {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.byID[id]; e != nil {
		s.touch(e.key)
		return e.g
	}
	return nil
}

// takeFreed returns (and forgets) the Kitty images evicted since last call.
func (s *gfxStore) takeFreed() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.freed
	s.freed = nil
	return f
}

// ---------------------------------------------------------------------------
// The writer between Bubble Tea and the terminal
// ---------------------------------------------------------------------------

// gfxSpot is a graphic on screen: its ID and top-left cell (0-based).
type gfxSpot struct {
	id       uint32
	row, col int
}

// gfxShown is what was drawn at a spot.
type gfxShown struct {
	proto termimg.Protocol
	image uint32 // Kitty image ID
}

// gfxWriter is the program's output (tea.WithOutput). It passes everything
// through, minus markers, and draws the graphics the markers ask for after
// each frame. It implements term.File so Bubble Tea still sees a terminal.
type gfxWriter struct {
	mu     sync.Mutex
	out    io.Writer
	fd     uintptr
	store  *gfxStore
	alt    bool                 // alternate screen active: frames start at home
	rows   []string             // screen rows as last written, markers kept
	drawn  map[gfxSpot]gfxShown // graphics currently on screen
	sent   map[uint32]bool      // Kitty images uploaded to the terminal
	width  int                  // screen size in cells (0 = unknown)
	height int
}

func newGfxWriter(out io.Writer, fd uintptr, store *gfxStore) *gfxWriter {
	return &gfxWriter{
		out:   out,
		fd:    fd,
		store: store,
		drawn: make(map[gfxSpot]gfxShown),
		sent:  make(map[uint32]bool),
	}
}

func newTerminalGfxWriter(f *os.File, store *gfxStore) *gfxWriter {
	return newGfxWriter(f, f.Fd(), store)
}

func (w *gfxWriter) Fd() uintptr                { return w.fd }
func (w *gfxWriter) Read(p []byte) (int, error) { return 0, io.EOF }
func (w *gfxWriter) Close() error               { return nil }

// setSize records the terminal size (WindowSizeMsg), for outputs whose size
// cannot be read (frames read the terminal's own size when they can: the
// renderer may flush at a new size before the program's Update sees it).
func (w *gfxWriter) setSize(width, height int) {
	w.mu.Lock()
	w.width, w.height = width, height
	w.mu.Unlock()
}

// refreshSize reads the terminal's current size, if it has one.
func (w *gfxWriter) refreshSize() {
	if w.fd == badFd {
		return
	}
	if cols, rows, err := term.GetSize(int(w.fd)); err == nil && cols > 0 && rows > 0 {
		w.width, w.height = cols, rows
	}
}

// badFd marks an output that is not a file.
const badFd = ^uintptr(0)

func (w *gfxWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.alt {
		if fr, ok := parseFrame(p); ok {
			return len(p), w.frame(p, fr)
		}
	}
	pre := w.control(p)
	if len(pre) > 0 {
		if _, err := w.out.Write(pre); err != nil {
			return 0, err
		}
	}
	_, err := w.out.Write(stripGfxMarkers(p))
	return len(p), err
}

// control tracks screen switches and clears in non-frame output. It returns
// what must reach the terminal first (freeing Kitty images before leaving
// the alternate screen).
func (w *gfxWriter) control(p []byte) []byte {
	var pre []byte
	switch {
	case bytes.Contains(p, []byte("\x1b[?1049h")):
		w.alt = true
		w.forgetScreen()
	case bytes.Contains(p, []byte("\x1b[?1049l")):
		for id := range w.sent {
			pre = append(pre, termimg.KittyDelete(id, true)...)
		}
		w.sent = make(map[uint32]bool)
		w.alt = false
		w.forgetScreen()
	case bytes.Contains(p, []byte("\x1b[2J")):
		// Kitty may drop images on a full clear: upload them again.
		w.sent = make(map[uint32]bool)
		w.forgetScreen()
	}
	return pre
}

func (w *gfxWriter) forgetScreen() {
	w.rows = nil
	w.drawn = make(map[gfxSpot]gfxShown)
}

// gfxFrame is one standard-renderer frame on the alternate screen.
type gfxFrame struct {
	n       int            // rows in the frame
	written map[int]string // rows the frame redrew, as written (markers kept)
	tail    []byte         // the closing cursor move
}

func (f gfxFrame) rewrote(row, n int) bool {
	for r := row; r < row+n; r++ {
		if _, ok := f.written[r]; ok {
			return true
		}
	}
	return false
}

// parseFrame decodes a frame of Bubble Tea's standard renderer (v1, alt
// screen): "ESC[H", then per row either "\n" (unchanged) or the row's text
// ending in "\r\n" (the last row has no line end), an optional "ESC[J", and
// the cursor move "ESC[<rows>;H".
func parseFrame(p []byte) (gfxFrame, bool) {
	const home = "\x1b[H"
	if len(p) <= len(home) || !bytes.HasPrefix(p, []byte(home)) || p[len(p)-1] != 'H' {
		return gfxFrame{}, false
	}
	t := bytes.LastIndex(p, []byte("\x1b["))
	if t < len(home) {
		return gfxFrame{}, false
	}
	for _, c := range p[t+2 : len(p)-1] {
		if c != ';' && (c < '0' || c > '9') {
			return gfxFrame{}, false
		}
	}
	body := bytes.TrimSuffix(p[len(home):t], []byte("\x1b[J"))
	fr := gfxFrame{written: make(map[int]string), tail: p[t:]}
	row := 0
	for {
		j := bytes.IndexByte(body, '\n')
		if j < 0 {
			break
		}
		if j > 0 {
			fr.written[row] = string(bytes.TrimSuffix(body[:j], []byte{'\r'}))
		}
		row++
		body = body[j+1:]
	}
	if len(body) > 0 {
		fr.written[row] = string(body)
	}
	fr.n = row + 1
	if l, ok := fr.written[0]; ok { // the first frame starts row 0 with "\r"
		fr.written[0] = strings.TrimPrefix(l, "\r")
	}
	return fr, true
}

// Synchronized update (DEC mode 2026): terminals that know it show a frame
// only once it is complete; the others ignore it.
const (
	syncBegin = "\x1b[?2026h"
	syncEnd   = "\x1b[?2026l"
)

func (w *gfxWriter) frame(p []byte, fr gfxFrame) error {
	text := stripGfxMarkers(p)
	if len(w.rows) < fr.n {
		w.rows = append(w.rows, make([]string, fr.n-len(w.rows))...)
	}
	w.rows = w.rows[:fr.n]
	for r, l := range fr.written {
		if r < fr.n {
			w.rows[r] = l
		}
	}

	w.refreshSize()
	spots := w.scan()
	var buf []byte
	// Graphics that left the screen: text replaced Sixel/iTerm2 cells
	// already; Kitty placements float above the text and must be deleted.
	for sp, was := range w.drawn {
		if _, ok := spots[sp]; !ok {
			if was.proto == termimg.ProtoKitty {
				buf = append(buf, termimg.KittyDelete(was.image, false)...)
			}
			delete(w.drawn, sp)
		}
	}
	for _, id := range w.store.takeFreed() {
		if w.sent[id] {
			buf = append(buf, termimg.KittyDelete(id, true)...)
			delete(w.sent, id)
		}
	}
	order := make([]gfxSpot, 0, len(spots))
	for sp := range spots {
		order = append(order, sp)
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return a.row < b.row || a.row == b.row && a.col < b.col
	})
	for _, sp := range order {
		g := spots[sp]
		_, shown := w.drawn[sp]
		for _, s := range g.Strips {
			if shown && !fr.rewrote(sp.row+s.Row, s.Rows) {
				continue // its cells were left alone
			}
			if g.Proto == termimg.ProtoKitty && !w.sent[g.ImageID] {
				buf = append(buf, g.Transmit...)
				w.sent[g.ImageID] = true
			}
			buf = append(buf, ansi.CursorPosition(sp.col+1, sp.row+s.Row+1)...)
			buf = append(buf, s.Data...)
		}
		w.drawn[sp] = gfxShown{proto: g.Proto, image: g.ImageID}
	}
	if len(buf) == 0 {
		_, err := w.out.Write(text)
		return err
	}
	// The rows and the images drawn over them go out together, in one
	// synchronized update, so the rewritten cells are not shown blank
	// before their image is back.
	out := make([]byte, 0, len(syncBegin)+len(text)+len(buf)+len(fr.tail)+len(syncEnd))
	out = append(out, syncBegin...)
	out = append(out, text...)
	out = append(out, buf...)
	out = append(out, fr.tail...) // where the renderer left the cursor
	out = append(out, syncEnd...)
	_, err := w.out.Write(out)
	return err
}

// scan finds the complete graphics on screen: a row-0 marker whose graphic
// is known, with the markers of all its rows in the same column below it,
// inside the screen and clear of the last row (Sixel moves the cursor below
// the image, and on the last row that scrolls the whole screen).
func (w *gfxWriter) scan() map[gfxSpot]*termimg.Graphic {
	type mark struct {
		row int
		id  uint32
		r   int // image row
	}
	at := make(map[mark]int) // → column
	var tops []gfxSpot
	for row, line := range w.rows {
		rest, off := line, 0
		for {
			i := strings.Index(rest, gfxMarkerPrefix)
			if i < 0 {
				break
			}
			end := strings.Index(rest[i:], "\x1b\\")
			if end < 0 {
				break
			}
			idStr, rStr, ok := strings.Cut(rest[i+len(gfxMarkerPrefix):i+end], ";")
			id, err1 := strconv.ParseUint(idStr, 10, 32)
			r, err2 := strconv.Atoi(rStr)
			if ok && err1 == nil && err2 == nil {
				col := ansi.StringWidth(line[:off+i])
				at[mark{row, uint32(id), r}] = col
				if r == 0 {
					tops = append(tops, gfxSpot{id: uint32(id), row: row, col: col})
				}
			}
			off += i + end + 2
			rest = line[off:]
		}
	}
	height := w.height // the screen's last row, not the frame's, may scroll
	if height <= 0 {
		height = len(w.rows)
	}
	out := make(map[gfxSpot]*termimg.Graphic)
	for _, sp := range tops {
		g := w.store.graphic(sp.id)
		if g == nil || sp.row+g.Rows > height-1 || (w.width > 0 && sp.col+g.Cols > w.width) {
			continue
		}
		whole := true
		for r := 1; r < g.Rows && whole; r++ {
			col, ok := at[mark{sp.row + r, sp.id, r}]
			whole = ok && col == sp.col
		}
		if whole {
			out[sp] = g
		}
	}
	return out
}
