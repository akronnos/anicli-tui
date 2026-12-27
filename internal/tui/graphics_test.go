package tui

import (
	"anicli-tui/internal/i18n"

	"bytes"
	"context"
	"fmt"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/termimg"
)

// recOut records every write that reaches the "terminal", one chunk each.
type recOut struct {
	mu     sync.Mutex
	chunks [][]byte
}

func (r *recOut) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.chunks = append(r.chunks, append([]byte(nil), p...))
	r.mu.Unlock()
	return len(p), nil
}

func (r *recOut) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.chunks)
}

// find returns the first chunk from start on that contains s (-1: none).
func (r *recOut) find(start int, s string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := start; i < len(r.chunks); i++ {
		if bytes.Contains(r.chunks[i], []byte(s)) {
			return i
		}
	}
	return -1
}

func (r *recOut) from(i int) [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.chunks[i:]...)
}

func (r *recOut) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(bytes.Join(r.chunks, nil))
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// fakeGraphic is a graphic whose strips are readable tags: "<S id:row>".
func fakeGraphic(proto termimg.Protocol, id uint32, cols, rows, stripRows int) *termimg.Graphic {
	g := &termimg.Graphic{Proto: proto, Cols: cols, Rows: rows, ImageID: id}
	if proto == termimg.ProtoKitty {
		g.Transmit = []byte(fmt.Sprintf("<T %d>", id))
		g.Strips = []termimg.Strip{{Row: 0, Rows: rows, Data: []byte(fmt.Sprintf("<P %d>", id))}}
		return g
	}
	for r := 0; r < rows; r += stripRows {
		n := min(stripRows, rows-r)
		g.Strips = append(g.Strips, termimg.Strip{Row: r, Rows: n, Data: []byte(fmt.Sprintf("<S %d:%d>", id, r))})
	}
	return g
}

func storeGraphic(t *testing.T, s *gfxStore, key string, make func(id uint32) *termimg.Graphic) uint32 {
	t.Helper()
	s.inline = true
	id, ok := s.ready(key, func(id uint32) (*termimg.Graphic, error) { return make(id), nil })
	if !ok {
		t.Fatalf("graphic %q not stored", key)
	}
	return id
}

// coverRows lays a cols-wide marked cover out at column len(prefix), one
// line per image row, followed by suffix.
func coverRows(id uint32, rows, cols int, prefix, suffix string) []string {
	out := make([]string, rows)
	for r := range out {
		out[r] = prefix + gfxMarker(id, r) + strings.Repeat(" ", cols) + suffix
	}
	return out
}

type viewModel struct{ view string }

type setViewMsg string

func (v *viewModel) Init() tea.Cmd { return nil }
func (v *viewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if s, ok := msg.(setViewMsg); ok {
		v.view = string(s)
	}
	return v, nil
}
func (v *viewModel) View() string { return v.view }

// gfxHarness runs a real Bubble Tea program (standard renderer, alternate
// screen) writing through a gfxWriter into a recorder.
type gfxHarness struct {
	t    *testing.T
	rec  *recOut
	gw   *gfxWriter
	p    *tea.Program
	n    int
	done chan struct{}
}

func newGfxHarness(t *testing.T, store *gfxStore, w, h int) *gfxHarness {
	t.Helper()
	rec := &recOut{}
	gw := newGfxWriter(rec, badFd, store)
	gw.setSize(w, h)
	p := tea.NewProgram(&viewModel{}, tea.WithOutput(gw), tea.WithInput(nil),
		tea.WithAltScreen(), tea.WithoutSignalHandler())
	hs := &gfxHarness{t: t, rec: rec, gw: gw, p: p, done: make(chan struct{})}
	go func() {
		_, _ = p.Run()
		close(hs.done)
	}()
	p.Send(tea.WindowSizeMsg{Width: w, Height: h})
	t.Cleanup(hs.quit)
	return hs
}

func (h *gfxHarness) quit() {
	h.p.Quit()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Error("program did not exit")
	}
}

// show renders the lines below a unique label row and returns the frame as
// the terminal got it and what the writer drew after it.
func (h *gfxHarness) show(lines ...string) (frame, drawn string) {
	h.t.Helper()
	h.n++
	label := fmt.Sprintf("<frame %d>", h.n)
	start := h.rec.len()
	h.p.Send(setViewMsg(label + "\n" + strings.Join(lines, "\n")))
	return h.frameAt(start, label, 1+len(lines))
}

// frameAt waits for the frame holding label (written from chunk start on)
// and splits it like splitFrame.
func (h *gfxHarness) frameAt(start int, label string, rows int) (frame, drawn string) {
	h.t.Helper()
	idx := -1
	waitFor(h.t, label, func() bool { idx = h.rec.find(start, label); return idx >= 0 })
	h.gw.mu.Lock() // the frame's Write call is over
	h.gw.mu.Unlock()
	chunks := h.rec.from(idx)
	if len(chunks) != 1 {
		h.t.Fatalf("a frame must reach the terminal in one write, got %d: %q", len(chunks), chunks)
	}
	return splitFrame(h.t, string(chunks[0]), rows)
}

// splitFrame separates one write of the writer into the renderer's frame
// (markers stripped) and the graphics drawn after it, checking that frames
// with graphics, and only those, are synchronized updates.
func splitFrame(t *testing.T, chunk string, rows int) (frame, drawn string) {
	t.Helper()
	synced := strings.HasPrefix(chunk, syncBegin) && strings.HasSuffix(chunk, syncEnd)
	if synced {
		chunk = strings.TrimSuffix(strings.TrimPrefix(chunk, syncBegin), syncEnd)
	}
	tail := ansi.CursorPosition(0, rows) // the renderer's closing move
	end := strings.Index(chunk, tail)
	if end < 0 {
		t.Fatalf("no frame end %q in %q", tail, chunk)
	}
	frame, drawn = chunk[:end+len(tail)], chunk[end+len(tail):]
	if synced != (drawn != "") {
		t.Fatalf("synchronized=%v with graphics %q", synced, drawn)
	}
	return frame, drawn
}

func cup(col, row int) string { return ansi.CursorPosition(col+1, row+1) }

func TestGfxMarkersAreInvisibleToLayout(t *testing.T) {
	line := "ab" + gfxMarker(7, 3) + "cdef"
	if w := ansi.StringWidth(line); w != 6 {
		t.Fatalf("StringWidth = %d, want 6", w)
	}
	if w := lipgloss.Width(line); w != 6 {
		t.Fatalf("lipgloss.Width = %d, want 6", w)
	}
	if s := ansi.Strip(line); s != "abcdef" {
		t.Fatalf("Strip = %q", s)
	}
	if s := ansi.Truncate(line, 4, ""); !strings.Contains(s, gfxMarker(7, 3)) || ansi.Strip(s) != "abcd" {
		t.Fatalf("Truncate must keep the marker: %q", s)
	}
	boxed := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1).Render(line + "\n" + "x")
	if !strings.Contains(boxed, gfxMarker(7, 3)) {
		t.Fatalf("a bordered panel dropped the marker: %q", boxed)
	}
	for _, l := range strings.Split(boxed, "\n") {
		if w := ansi.StringWidth(l); w != 10 {
			t.Fatalf("panel line %q is %d wide, want 10", l, w)
		}
	}

	for in, want := range map[string]string{
		"plain": "plain",
		gfxMarker(1, 0) + "a" + gfxMarker(22, 13): "a",
		"x" + gfxMarkerPrefix + "1;2":             "x", // unterminated: dropped
	} {
		if got := string(stripGfxMarkers([]byte(in))); got != want {
			t.Errorf("stripGfxMarkers(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseFrameOfTheStandardRenderer(t *testing.T) {
	cases := []struct {
		in      string
		ok      bool
		n       int
		written map[int]string
	}{
		{"\x1b[H\rtop\x1b[K\r\n\nthird\x1b[3;H", true, 3, map[int]string{0: "top\x1b[K", 2: "third"}},
		{"\x1b[H\n\nlast\x1b[J\x1b[3;H", true, 3, map[int]string{2: "last"}},
		{"\x1b[Honly\x1b[H", true, 1, map[int]string{0: "only"}},
		{"\x1b[H", false, 0, nil},
		{"\x1b[2J", false, 0, nil},
		{"\x1b[?25l", false, 0, nil},
		{"\x1b]52;c;aGk=\a", false, 0, nil},
		{"\x1b[Hx\x1b[3;1Hy", false, 0, nil},
	}
	for _, c := range cases {
		fr, ok := parseFrame([]byte(c.in))
		if ok != c.ok {
			t.Errorf("parseFrame(%q) ok = %v", c.in, ok)
			continue
		}
		if !ok {
			continue
		}
		if fr.n != c.n || fmt.Sprint(fr.written) != fmt.Sprint(c.written) {
			t.Errorf("parseFrame(%q) = %d rows %v; want %d %v", c.in, fr.n, fr.written, c.n, c.written)
		}
	}
}

// The renderer rewrites only changed rows: images are drawn when they show
// up or move, and only the strips of rows rewritten under them are redrawn.
func TestGfxWriterDrawsITerm2CoversWithTheRealRenderer(t *testing.T) {
	store := newGfxStore(context.Background())
	id := storeGraphic(t, store, "a", func(id uint32) *termimg.Graphic {
		return fakeGraphic(termimg.ProtoITerm2, id, 6, 4, 1)
	})
	h := newGfxHarness(t, store, 30, 10)
	strip := func(col, row, r int) string { return cup(col, row) + fmt.Sprintf("<S %d:%d>", id, r) }
	page := func(cover []string, coverAt int) []string {
		lines := make([]string, 9) // rows 1..9 under the label
		lines[0] = "list"
		for i, l := range cover {
			lines[coverAt-1+i] = l
		}
		lines[8] = "footer"
		return lines
	}
	tail := "\x1b[10;H"

	frame, drawn := h.show(page(coverRows(id, 4, 6, "abcd", "xyz"), 2)...)
	if strings.Contains(frame, "\x1b_") || !strings.Contains(frame, "abcd      xyz") {
		t.Fatalf("markers must be stripped and the cells kept: %q", frame)
	}
	if want := strip(4, 2, 0) + strip(4, 3, 1) + strip(4, 4, 2) + strip(4, 5, 3) + tail; drawn != want {
		t.Fatalf("first draw = %q, want %q", drawn, want)
	}

	// Text beside the cover changes on one row: only that strip comes back.
	cover := coverRows(id, 4, 6, "abcd", "xyz")
	cover[1] = "abcd" + gfxMarker(id, 1) + "      XYZ"
	if _, drawn = h.show(page(cover, 2)...); drawn != strip(4, 3, 1)+tail {
		t.Fatalf("partial redraw = %q", drawn)
	}
	// Rows left alone keep their image: nothing is drawn.
	if _, drawn = h.show(page(cover, 2)...); drawn != "" {
		t.Fatalf("unchanged rows redrawn: %q", drawn)
	}
	// The cover moves one column: drawn again in full.
	if _, drawn = h.show(page(coverRows(id, 4, 6, "abcde", "xyz"), 2)...); drawn != strip(5, 2, 0)+strip(5, 3, 1)+strip(5, 4, 2)+strip(5, 5, 3)+tail {
		t.Fatalf("moved cover = %q", drawn)
	}
	// Lines wider than the screen are truncated by the renderer; the cover
	// still fits and its markers survive.
	if _, drawn = h.show(page(coverRows(id, 4, 6, "abcde", strings.Repeat("w", 40)), 2)...); !strings.HasPrefix(drawn, strip(5, 2, 0)) {
		t.Fatalf("truncated rows lost the cover: %q", drawn)
	}
	// Covers cut by the right edge, touching the last row (Sixel would
	// scroll) or with rows out of line are not drawn.
	for name, lines := range map[string][]string{
		"right edge": page(coverRows(id, 4, 6, strings.Repeat("r", 26), ""), 2),
		"last row":   append(page(nil, 2)[:5], coverRows(id, 4, 6, "abcd", "")...),
		"misaligned": page(append(coverRows(id, 2, 6, "abcd", ""), coverRows(id, 4, 6, "abc", "")[2:]...), 2),
	} {
		if _, drawn = h.show(lines...); drawn != "" {
			t.Fatalf("%s: drawn %q", name, drawn)
		}
	}
}

func TestGfxWriterSixelStripsAndKittyPlacements(t *testing.T) {
	store := newGfxStore(context.Background())
	six := storeGraphic(t, store, "six", func(id uint32) *termimg.Graphic {
		return fakeGraphic(termimg.ProtoSixel, id, 5, 5, 2) // strips of rows 0-1, 2-3, 4
	})
	kit := storeGraphic(t, store, "kit", func(id uint32) *termimg.Graphic {
		return fakeGraphic(termimg.ProtoKitty, id, 4, 3, 0)
	})
	h := newGfxHarness(t, store, 40, 12)
	tail := "\x1b[9;H" // the renderer's closing move: the view's last line
	page := func(sixSuffix, kitSuffix string, withKitty bool) []string {
		lines := coverRows(six, 5, 5, "s", sixSuffix) // rows 1..5
		if withKitty {
			lines = append(lines, coverRows(kit, 3, 4, "kk", kitSuffix)...) // rows 6..8
		}
		return lines
	}
	sixStrip := func(r int) string { return cup(1, 1+r) + fmt.Sprintf("<S %d:%d>", six, r) }
	place := cup(2, 6) + fmt.Sprintf("<P %d>", kit)
	transmit := fmt.Sprintf("<T %d>", kit)

	_, drawn := h.show(page("", "", true)...)
	if want := sixStrip(0) + sixStrip(2) + sixStrip(4) + transmit + place + tail; drawn != want {
		t.Fatalf("first draw = %q, want %q", drawn, want)
	}
	// Image row 3 rewritten: the strip holding rows 2-3; the Kitty image is
	// placed again without uploading it twice.
	lines := page("", "!", true)
	lines[3] = "s" + gfxMarker(six, 3) + "     ~"
	if _, drawn = h.show(lines...); drawn != sixStrip(2)+place+tail {
		t.Fatalf("partial redraw = %q", drawn)
	}
	// Kitty images float above the text: when the cover leaves, its
	// placement is deleted (the image stays uploaded). Image row 3 is back
	// to how it was: its strip is drawn again.
	if _, drawn = h.show(page("", "", false)...); drawn != string(termimg.KittyDelete(kit, false))+sixStrip(2)+"\x1b[6;H" {
		t.Fatalf("vanished Kitty cover = %q", drawn)
	}
	if _, drawn = h.show(page("", "", true)...); drawn != place+tail {
		t.Fatalf("Kitty cover back = %q", drawn)
	}
	// A cleared screen loses everything: drawn again, uploaded again.
	start := h.rec.len()
	h.p.Send(tea.ClearScreen())
	if _, got := h.frameAt(start, fmt.Sprintf("<frame %d>", h.n), 9); got != sixStrip(0)+sixStrip(2)+sixStrip(4)+transmit+place+tail {
		t.Fatalf("after clear = %q", got)
	}
	// Leaving the alternate screen frees the uploaded images first.
	h.quit()
	out := h.rec.all()
	free := strings.LastIndex(out, string(termimg.KittyDelete(kit, true)))
	leave := strings.LastIndex(out, "\x1b[?1049l")
	if free < 0 || leave < 0 || free > leave {
		t.Fatalf("Kitty images must be freed before leaving the alt screen (free=%d leave=%d)", free, leave)
	}
}

func TestGfxStoreEncodesLatestRequestAndEvicts(t *testing.T) {
	s := newGfxStore(context.Background())
	notified := make(chan struct{}, 8)
	s.setNotify(func() { notified <- struct{}{} })
	release := make(chan struct{})
	var mu sync.Mutex
	var ran []string
	job := func(key string, block bool) func(id uint32) (*termimg.Graphic, error) {
		return func(id uint32) (*termimg.Graphic, error) {
			mu.Lock()
			ran = append(ran, key)
			mu.Unlock()
			if block {
				<-release
			}
			return fakeGraphic(termimg.ProtoITerm2, id, 2, 2, 1), nil
		}
	}
	if _, ok := s.ready("a", job("a", true)); ok {
		t.Fatal("a graphic cannot be ready before it is encoded")
	}
	waitFor(t, "a running", func() bool { mu.Lock(); defer mu.Unlock(); return len(ran) == 1 })
	s.ready("b", job("b", false)) // superseded before it starts
	s.ready("c", job("c", false))
	if _, ok := s.ready("a", job("a", false)); ok {
		t.Fatal("a is still encoding")
	}
	close(release)
	<-notified
	<-notified
	ida, oka := s.ready("a", nil)
	idc, okc := s.ready("c", nil)
	if !oka || !okc || ida == idc || s.graphic(ida) == nil || s.graphic(idc) == nil {
		t.Fatalf("a=%d,%v c=%d,%v", ida, oka, idc, okc)
	}
	mu.Lock()
	if fmt.Sprint(ran) != "[a c]" {
		t.Fatalf("encoded %v, want only the running and the latest request", ran)
	}
	mu.Unlock()

	// A failed encode is remembered (the cover stays in blocks) and not retried.
	s.inline = true
	if _, ok := s.ready("bad", func(uint32) (*termimg.Graphic, error) { return nil, termimg.ErrBadBox }); ok {
		t.Fatal("a failed encode cannot be ready")
	}
	if _, ok := s.ready("bad", func(uint32) (*termimg.Graphic, error) { panic("retried") }); ok {
		t.Fatal("still failed")
	}

	// The store is bounded; evicted Kitty images are handed out for freeing.
	var kitty []uint32
	for i := 0; i < gfxStoreCap+3; i++ {
		kitty = append(kitty, storeGraphic(t, s, fmt.Sprint("k", i), func(id uint32) *termimg.Graphic {
			return fakeGraphic(termimg.ProtoKitty, id, 2, 2, 0)
		}))
	}
	if len(s.items) != gfxStoreCap || len(s.byID) != gfxStoreCap {
		t.Fatalf("store holds %d/%d graphics, cap %d", len(s.items), len(s.byID), gfxStoreCap)
	}
	freed := s.takeFreed()
	if fmt.Sprint(freed) != fmt.Sprint(kitty[:3]) || len(s.takeFreed()) != 0 {
		t.Fatalf("freed %v, want %v once", freed, kitty[:3])
	}
}

func TestGfxWriterFreesEvictedKittyImages(t *testing.T) {
	store := newGfxStore(context.Background())
	first := storeGraphic(t, store, "first", func(id uint32) *termimg.Graphic {
		return fakeGraphic(termimg.ProtoKitty, id, 3, 2, 0)
	})
	var rec recOut
	gw := newGfxWriter(&rec, badFd, store)
	gw.setSize(20, 6)
	_, _ = gw.Write([]byte("\x1b[?1049h"))
	frame := func(lines ...string) string {
		start := rec.len()
		_, _ = gw.Write([]byte("\x1b[H\r" + strings.Join(lines, "\r\n") + ansi.CursorPosition(0, len(lines))))
		_, drawn := splitFrame(t, string(bytes.Join(rec.from(start), nil)), len(lines))
		return drawn
	}
	if got := frame(append(coverRows(first, 2, 3, "", ""), "", "", "", "")...); !strings.Contains(got, fmt.Sprintf("<T %d>", first)) {
		t.Fatalf("first image not uploaded: %q", got)
	}
	for i := 0; i < gfxStoreCap; i++ { // push it out of the store
		storeGraphic(t, store, fmt.Sprint("k", i), func(id uint32) *termimg.Graphic {
			return fakeGraphic(termimg.ProtoKitty, id, 3, 2, 0)
		})
	}
	got := frame("", "", "", "", "", "")
	want := string(termimg.KittyDelete(first, false)) + string(termimg.KittyDelete(first, true))
	if !strings.HasPrefix(got, want) {
		t.Fatalf("evicted image: %q, want placement and data deleted (%q)", got, want)
	}
	// Writes that are not frames pass through, minus markers.
	start := rec.len()
	_, _ = gw.Write([]byte("\x1b]52;c;aGk=\a" + gfxMarker(1, 0)))
	if got := string(bytes.Join(rec.from(start), nil)); got != "\x1b]52;c;aGk=\a" {
		t.Fatalf("pass-through = %q", got)
	}
}

// enablePhotoCovers turns on real-image covers for a test model.
func enablePhotoCovers(m *Model, proto termimg.Protocol, cellW, cellH int) {
	m.cover.gfx = newGfxStore(context.Background())
	m.cover.gfx.inline = true
	m.cover.detected = proto
	m.cover.queried = true
	m.cover.cellW, m.cover.cellH = cellW, cellH
	m.cover.aspect = float64(cellW) / float64(cellH)
}

// drawView passes a whole view as a first frame through a gfxWriter and
// returns what it drew after the text.
func drawView(t *testing.T, m *Model, view string, w, h int) string {
	t.Helper()
	var rec recOut
	gw := newGfxWriter(&rec, badFd, m.cover.gfx)
	gw.setSize(w, h)
	_, _ = gw.Write([]byte("\x1b[?1049h"))
	lines := strings.Split(view, "\n")
	start := rec.len()
	_, _ = gw.Write([]byte("\x1b[H\r" + strings.Join(lines, "\r\n") + ansi.CursorPosition(0, len(lines))))
	chunks := rec.from(start)
	if len(chunks) != 1 {
		t.Fatalf("a frame must reach the terminal in one write, got %d", len(chunks))
	}
	frame, drawn := splitFrame(t, string(chunks[0]), len(lines))
	if strings.Contains(frame, "\x1b_") {
		t.Fatal("markers reached the terminal")
	}
	return drawn
}

func countITerm2(s string) int { return strings.Count(s, "\x1b]1337;File=inline=1;") }

// markedCover finds the first marked cover in a view: its top row, column
// and the number of rows carrying markers.
func markedCover(view string) (row, col, rows int) {
	row = -1
	for y, l := range strings.Split(view, "\n") {
		i := strings.Index(l, gfxMarkerPrefix)
		if i < 0 {
			continue
		}
		if row < 0 {
			row, col = y, ansi.StringWidth(l[:i])
		}
		rows++
	}
	return row, col, rows
}

func TestPhotoCoversInDetailsCardAndViewer(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	enablePhotoCovers(m, termimg.ProtoITerm2, 10, 20)
	var large []bool
	poster := testCoverPNG(t, 424, 600, color.RGBA{30, 140, 200, 255})
	m.coverFetch = func(ctx context.Context, ref coverRef, _ [][]catalog.Entry) ([]byte, string, error) {
		large = append(large, ref.large)
		return poster, "", nil
	}
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	if len(large) != 1 || !large[0] {
		t.Fatalf("photo covers must fetch the large artwork: %v", large)
	}

	// Details panel: the cover's cells carry the image, drawn at its zone.
	out := m.View()
	assertFits(t, out, 120, 35, "photo cover")
	hit := m.frame.coverHit
	cols, rows := hit[2]-hit[0], hit[3]-hit[1]
	if cols <= 0 || strings.Count(out, gfxMarkerPrefix) != rows {
		t.Fatalf("want %d marker rows in zone %v, got %d", rows, hit, strings.Count(out, gfxMarkerPrefix))
	}
	if strings.Contains(ansi.Strip(out), "▀") {
		t.Fatal("a ready photo cover must not be drawn in blocks too")
	}
	drawn := drawView(t, m, out, 120, 35)
	if !strings.HasPrefix(drawn, cup(hit[0], hit[1])+"\x1b]1337;File=inline=1;") || countITerm2(drawn) != rows ||
		!strings.Contains(drawn, fmt.Sprintf(";width=%d;height=1;", cols)) {
		t.Fatalf("details cover not drawn at %v (%d rows): %.200q", hit, rows, drawn)
	}

	// V viewer: only the viewer's cover, bigger, above a blank backdrop.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalCover {
		t.Fatal("V must open the viewer")
	}
	out = m.View()
	assertFits(t, out, 120, 35, "photo viewer")
	vrow, vcol, vrows := markedCover(out)
	if vrows <= rows || strings.Count(out, gfxMarkerPrefix) != vrows {
		t.Fatalf("viewer: %d markers, cover of %d rows at row %d (details had %d)", strings.Count(out, gfxMarkerPrefix), vrows, vrow, rows)
	}
	if vcol <= 0 || vcol+cols >= 120 {
		t.Fatalf("viewer cover must sit inside the modal, col %d", vcol)
	}
	if drawn = drawView(t, m, out, 120, 35); !strings.HasPrefix(drawn, cup(vcol, vrow)) || countITerm2(drawn) != vrows {
		t.Fatalf("viewer cover not drawn at %d,%d: %.120q", vcol, vrow, drawn)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Narrow card (9:20 phone): the photo sits beside the title.
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 50})
	out = m.View()
	assertFits(t, out, 40, 50, "narrow photo card")
	chit := m.frame.coverHit
	lines := strings.Split(out, "\n")
	if chit[2] == 0 || !strings.Contains(lines[chit[1]], gfxMarkerPrefix) || !strings.Contains(ansi.Strip(lines[chit[1]]), "Frieren") {
		t.Fatalf("narrow card: zone %v line %q", chit, ansi.Strip(lines[chit[1]]))
	}
	if drawn = drawView(t, m, out, 40, 50); !strings.HasPrefix(drawn, cup(chit[0], chit[1])) || countITerm2(drawn) != chit[3]-chit[1] {
		t.Fatalf("card cover not drawn at %v: %.120q", chit, drawn)
	}
}

func TestPhotoCoversFallBackToBlocks(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	blocks := func(name string) {
		t.Helper()
		out := m.View()
		if strings.Contains(out, gfxMarkerPrefix) || !strings.Contains(ansi.Strip(out), "▀") {
			t.Fatalf("%s: expected a block cover", name)
		}
	}
	// No graphics writer (tests, pipes): blocks.
	blocks("no graphics")

	// The terminal draws no images: blocks, and the image file is not kept.
	enablePhotoCovers(m, termimg.ProtoNone, 10, 20)
	m.cover.items = make(map[string]*coverItem)
	loadFocusedCover(t, m)
	if it := m.cover.items[m.cover.want.key]; it == nil || it.data != nil {
		t.Fatal("covers drawn as text must not keep the image file")
	}
	blocks("unsupported terminal")

	// Sixel paints exact pixels: unknown cell size → blocks.
	enablePhotoCovers(m, termimg.ProtoSixel, 0, 0)
	m.cover.aspect = 0.5
	m.cover.items = make(map[string]*coverItem)
	loadFocusedCover(t, m)
	blocks("sixel without cell size")
	m.cover.cellW, m.cover.cellH = 10, 20
	if out := m.View(); !strings.Contains(out, gfxMarkerPrefix) {
		t.Fatal("sixel with a known cell size must draw the photo")
	}

	// Turned off in the settings: blocks.
	m.settings.CoverGraphics = "off"
	blocks("setting off")

	// While the image encodes, the blocks stay; the program is told when
	// it is ready.
	m.settings.CoverGraphics = ""
	enablePhotoCovers(m, termimg.ProtoKitty, 10, 20)
	m.cover.gfx.inline = false
	ready := make(chan struct{}, 1)
	m.cover.gfx.setNotify(func() { ready <- struct{}{} })
	m.cover.items = make(map[string]*coverItem)
	loadFocusedCover(t, m)
	blocks("encoding")
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("no notice after encoding")
	}
	if _, cmd := m.Update(msgGfxReady{}); cmd != nil {
		t.Fatal("msgGfxReady only redraws")
	}
	if out := m.View(); strings.Count(out, gfxMarkerPrefix) == 0 {
		t.Fatal("photo expected once encoded")
	}
}

func TestCoverGraphicsSettingCycles(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	enablePhotoCovers(m, termimg.ProtoSixel, 10, 20)
	m.cover.items["x"] = &coverItem{}
	m.tab = TabSettings
	row := func() cfgRow {
		for _, r := range m.configRows() {
			if r.key == "cover_graphics" {
				return r
			}
		}
		t.Fatal("cover_graphics row missing")
		return cfgRow{}
	}
	if r := row(); r.label != "Covers as pictures" || r.value != "Automatic (Sixel)" {
		t.Fatalf("row = %+v", r)
	}
	if !strings.Contains(i18n.T(settingDocs["cover_graphics"]), "0.118.3") {
		t.Fatal("the setting's help must say which Termux versions draw images")
	}
	for i, r := range m.configRows() {
		if r.key == "cover_graphics" {
			m.cfgCur = i
		}
	}
	for _, want := range []struct{ saved, label string }{
		{"off", "Off (blocks)"},
		{"sixel", "Sixel (forced)"},
		{"iterm2", "iTerm2 (forced)"},
		{"kitty", "Kitty (forced)"},
		{"", "Automatic (Sixel)"},
	} {
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if m.settings.CoverGraphics != want.saved || row().value != want.label {
			t.Fatalf("after Enter: %q / %q, want %q / %q", m.settings.CoverGraphics, row().value, want.saved, want.label)
		}
		if !strings.Contains(m.statusMsg, want.label) {
			t.Fatalf("toast %q must name %q", m.statusMsg, want.label)
		}
		if len(m.cover.items) != 0 {
			t.Fatal("changing the mode must reload the covers")
		}
		saved, err := config.Load()
		if err != nil || saved.CoverGraphics != want.saved {
			t.Fatalf("saved cover_graphics = %q (%v), want %q", saved.CoverGraphics, err, want.saved)
		}
	}

	m.cover.detected, m.cover.queried = termimg.ProtoNone, true
	if v := row().value; v != "Automatic (the terminal has no support)" {
		t.Fatalf("unsupported terminal label = %q", v)
	}
	m.cover.queried = false
	if v := row().value; v != "Automatic (open the app again to detect)" {
		t.Fatalf("undetected label = %q", v)
	}

	// A cover fetched for the other mode (the setting changed while it
	// loaded) is dropped and loaded again.
	m.cover.detected = termimg.ProtoSixel
	m.cover.want = coverRef{key: "k"}
	m.cover.loading["k"] = true
	m.onCoverLoaded(msgCoverLoaded{key: "k", large: false})
	if _, ok := m.cover.items["k"]; ok || m.cover.loading["k"] || m.cover.want.key != "" {
		t.Fatal("a cover fetched for blocks must not be kept for photos")
	}
	m.onCoverLoaded(msgCoverLoaded{key: "k", large: true})
	if _, ok := m.cover.items["k"]; !ok {
		t.Fatal("a cover fetched for photos must be kept")
	}
}
