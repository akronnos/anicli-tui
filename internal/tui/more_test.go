package tui

import (
	"context"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/player"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/watch"
)

// edgeKeys are the keys that a finger finds on the lower edge of the window.
func edgeKeys(m *Model) (out []string) {
	if n := len(m.frame.win.lines); n > 0 {
		for _, z := range m.frame.win.lines[n-1].zones {
			out = append(out, z.key)
		}
	}
	return out
}

// tapEdge taps the button of key on the lower edge.
func tapEdge(t *testing.T, m *Model, key string) {
	t.Helper()
	m.View()
	win := m.frame.win
	for _, z := range win.lines[len(win.lines)-1].zones {
		if z.key == key {
			rest(m)
			tap(m, win.x0+z.x0, win.y0+len(win.lines)-1)
			return
		}
	}
	t.Fatalf("no %q at the edge:\n%s", key, screen(m))
}

// window is what the open window shows, without the tab behind it.
func window(m *Model) string {
	lines, win := strings.Split(screen(m), "\n"), m.frame.win
	for i := range lines {
		lines[i] = cutPlain(lines[i], win.x0, win.x0+win.w)
	}
	return strings.Join(lines[win.y0:win.y0+len(win.lines)], "\n")
}

func keysOf(list [][2]string) (out []string) {
	for _, k := range list {
		for _, in := range keysIn(k[0]) {
			if in.key != "" {
				out = append(out, in.key)
			}
		}
	}
	return out
}

// tapKeyInList finds key in the list of keys, however far down, and taps it.
func tapKeyInList(t *testing.T, m *Model, key string) tea.Cmd {
	t.Helper()
	for range 60 {
		m.View()
		win := m.frame.win
		for i, l := range win.lines[1 : len(win.lines)-1] {
			for _, z := range l.zones {
				if z.key == key {
					rest(m)
					_, cmd := m.Update(tea.MouseMsg{X: win.x0 + z.x1 - 1, Y: win.y0 + i + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
					return cmd
				}
			}
		}
		keys(m, "down")
	}
	t.Fatalf("no %q in the list:\n%s", key, screen(m))
	return nil
}

// Whatever a window can do is on the screen for a finger, or in the list that
// "? More" opens.
func TestEveryKeyIsThereForAFinger(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		offered := 0
		for _, sc := range keyScreens(t) {
			m := sc.draw(42, 37)
			for _, dim := range [][2]int{{36, 21}, {36, 37}, {42, 21}, {42, 37}, {60, 37}, {100, 21}} {
				m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
				m.View() // where what has the focus grew, the list goes on to it
				before := screen(m)
				win := m.frame.win
				if m.modal == ModalNone || m.modal == ModalHelp || len(win.lines) == 0 {
					continue
				}
				onEdge, all := edgeKeys(m), keysOf(win.keys)
				if slices.Contains(onEdge, "?") != win.more {
					t.Fatalf("%s at %v: %q on the edge, more: %v", sc.name, dim, onEdge, win.more)
				}
				if !win.more {
					for _, k := range all {
						if !win.reaches(k) {
							t.Errorf("%s at %v: nothing tells of %q:\n%s", sc.name, dim, k, before)
						}
					}
					if keys(m, "?"); m.more.open {
						t.Errorf("%s at %v: a list of keys that are all there", sc.name, dim)
					}
					continue
				}
				offered++
				if !slices.Contains(onEdge, "esc") {
					t.Errorf("%s at %v: no way out: %q", sc.name, dim, onEdge)
				}
				scroll := m.modalScroll
				tapEdge(t, m, "?")
				if !m.more.open {
					t.Fatalf("%s at %v: a tap doesn't open the list:\n%s", sc.name, dim, screen(m))
				}
				if cut := cutTexts(t, window(m)); len(cut) > 0 {
					t.Errorf("%s at %v:\n%s", sc.name, dim, strings.Join(cut, "\n"))
				}
				assertFits(t, m.View(), dim[0], dim[1], sc.name)
				var listed []string
				for range 60 {
					assertFits(t, m.View(), dim[0], dim[1], sc.name)
					for i, l := range m.frame.win.lines {
						for _, z := range l.zones {
							listed = append(listed, z.key)
						}
						if edge := i == len(m.frame.win.lines)-1; len(l.zones) == 0 || edge {
							continue
						}
						for x := 2; x < m.frame.win.w-2; x++ { // a finger isn't exact
							if key, ok := l.zone(x); !ok || key == "" {
								t.Fatalf("%s at %v: nothing to tap at %d of line %d:\n%s", sc.name, dim, x, i, screen(m))
							}
						}
					}
					at := m.more.scroll
					keys(m, "down")
					if m.View(); m.more.scroll == at {
						break
					}
				}
				for _, k := range all {
					if !slices.Contains(listed, k) {
						t.Errorf("%s at %v: %q isn't in the list:\n%s", sc.name, dim, k, screen(m))
					}
				}
				if m.modalScroll != scroll {
					t.Errorf("%s at %v: the window under the list went from %d to %d", sc.name, dim, scroll, m.modalScroll)
				}
				if keys(m, "esc"); m.more.open || screen(m) != before {
					t.Errorf("%s at %v: Esc doesn't lead back:\n%s\nfrom:\n%s", sc.name, dim, screen(m), before)
				}
				if keys(m, "?"); !m.more.open {
					t.Errorf("%s at %v: ? doesn't open the list", sc.name, dim)
				}
				if keys(m, "?"); m.more.open || screen(m) != before {
					t.Errorf("%s at %v: ? doesn't lead back", sc.name, dim)
				}
			}
		}
		if offered < 60 {
			t.Errorf("only %d windows had more to tell: is anything checked?", offered)
		}
	})
}

type keyScreen struct {
	name string
	draw func(w, h int) *Model
}

// keyScreens are the windows of narrowScreens, and others with something in focus,
// marked or in hand, which have more keys.
func keyScreens(t *testing.T) []keyScreen {
	const anime = "Animes/Letra A/Ano"
	var out []keyScreen
	with := func(name string, open func(m *Model)) {
		out = append(out, keyScreen{name, func(w, h int) *Model { return narrowScreen{name, open}.draw(t, w, h) }})
	}
	for _, sc := range narrowScreens(t) {
		with(sc.name, sc.open)
	}
	contents := func(m *Model, torrent bool) {
		idx := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc"}
		for _, p := range []string{"S1/01.mkv", "S1/02.mkv", "S2/01.mkv", "extra.mkv"} {
			idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: "Ano/" + p, Size: 1 << 30})
		}
		m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, "Ano.tar.enc", idx.Target, idx, "Ano"
		if torrent {
			m.peekOf, m.nyaaPeekSource, m.peekTarget = peekTorrent, "nyaa:12", "nyaa:12"
		}
		m.peekSelected = map[string]bool{}
		m.rebuildPeekRows()
	}
	with("container, a folder in focus", func(m *Model) { contents(m, false) })
	with("container, a file marked", func(m *Model) { contents(m, false); m.peekCur = 2; m.peekSelected["Ano/extra.mkv"] = true })
	with("container, with a merged file", func(m *Model) {
		contents(m, false)
		m.settings.MuxTag = "Me"
		m.peekIndex.Entries = append(m.peekIndex.Entries, crypto.TarEntryMeta{Path: "Ano/Ano.S03E01.1080p.FLAC.x265-Me.mkv", Size: 1 << 30})
		m.edit.counted = nil
		m.rebuildPeekRows()
	})
	with("container, filtered to nothing", func(m *Model) { contents(m, false); keys(m, "/", "z", "z", "z", "enter") })
	with("torrent, a file marked", func(m *Model) { contents(m, true); m.peekCur = 2; m.peekSelected["Ano/extra.mkv"] = true })
	with("release on a remote, a folder in focus", func(m *Model) { releaseOnScreen(m, "g:Animes/Letra A/Ano") })
	with("release on a remote, an episode in focus", func(m *Model) { releaseOnScreen(m, "g:Animes/Letra A/Ano"); keys(m, "enter", "enter") })
	with("release, an episode in focus", func(m *Model) { releaseOnScreen(m, anime); keys(m, "enter", "enter") })
	with("releases to compare, a season in focus", func(m *Model) {
		m.compare.rows, m.compare.rels[anime] = []compareRow{{target: anime, asks: true}}, ubwReleases()
		m.pickReleases(m.compare.rows[0])
		m.modal = ModalCompare
	})
	with("selection of three", func(m *Model) {
		m.selected = map[string]bool{anime: true, "Animes/Letra B/Bo": true, "nyaa:12": true}
		m.openSelectionModal()
	})
	with("selection of nothing", func(m *Model) { m.openSelectionModal() })
	with("layout, from the selection", func(m *Model) {
		m.selected = map[string]bool{anime + " => X/Y": true, "Animes/Letra B/Bo": true}
		m.openSelectionModal()
		keys(m, "L", "down", "down")
	})
	with("layout, from a download", func(m *Model) { m.openLayoutEditorFrom(ModalDownload, []string{anime + " => X/Y"}); keys(m, "down") })
	with("upload, the anime is elsewhere", func(m *Model) {
		m.settings.DefaultRemote = "bk:Animes"
		m.previewWith = func(_ context.Context, jobs []queue.Job, _ queue.Env) (*queue.Preview, error) {
			return &queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 0, false)}}, nil
		}
		m.openStreamModal([]string{anime}, false)
		m.streamFocus, m.streamSizeLoading = 3, false
		m.syncPreview()
		m.preview.home.homes = []archive.Home{home("Abbr", "")}
		m.preview.seen, _ = m.previewWith(nil, nil, queue.Env{})
	})
	with("mux, some in hand", func(m *Model) { m.openMux(ModalNone, []string{anime, "nyaa:12"}, false) })
	with("mux, a source", func(m *Model) {
		m.openMux(ModalNone, nil, false)
		m.mux.src[muxVideo] = []string{anime}
	})
	with("mux, nothing", func(m *Model) {
		m.openMux(ModalNone, nil, false)
		m.mux.last = [3][]string{{anime}, {"nyaa:12"}}
	})
	with("mux, the preset", func(m *Model) {
		m.settings.MuxPresets = []config.MuxPreset{{Name: "one"}, {Name: "two"}}
		m.openMux(ModalNone, []string{anime}, false)
		m.mux.preset = "one"
		m.mux.setFocus(mfPreset)
	})
	with("mux, the button", func(m *Model) { m.openMux(ModalNone, []string{anime}, false); m.mux.setFocus(mfCheck) })
	with("mux, a choice", func(m *Model) { m.openMux(ModalNone, nil, false); m.mux.setFocus(mfCovers) })
	inCompare := func(name string, cur int) {
		with(name, func(m *Model) {
			c := &m.compare
			c.rows = []compareRow{{target: "nyaa:12", src: compareSource("nyaa:12", "Ano", 12, 25, 87, "jpn", "por")}, {target: "nyaa:4", src: compare.Source{Target: "nyaa:4", Label: "Bo", Err: "no peers"}}}
			c.found = []compare.Found{{Target: "nyaa:5", Title: "[A] Kage S2", Site: "Nyaa", Size: 23 << 30}}
			c.cur, m.modal = cur, ModalCompare
		})
	}
	inCompare("compare, one that was read", 0)
	inCompare("compare, one with an error", 1)
	inCompare("compare, the search", 2)
	inCompare("compare, one that was found", 3)
	with("remotes, the second", func(m *Model) {
		m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"dropbox:Animes"}
		m.openRemotes()
		m.remotes.cur = 1
	})
	with("remotes, a new one", func(m *Model) {
		m.settings.DefaultRemote = "gdrive:Animes"
		m.openRemotes()
		m.remotes.cur = 1
	})
	with("remotes, signing in", func(m *Model) { m.openRemotes(); m.remotes.cur = 1 })
	with("watching, with news for MAL", func(m *Model) {
		m.watch = newWatch(t, nil)
		m.watch.Put(watch.Episode{Anime: "Ano", Rel: "ep05.mkv", Number: "5", Target: anime + "/ep05.mkv", Dir: anime, Watched: true})
		m.malConnected = true
		m.openWatch()
		m.watchUI.rows[0].pending = 1
		m.watchUI.rows[0].props = []watch.Proposal{{Node: mal.AnimeNode{Title: "Ano", NumEpisodes: 12}, InList: true, From: 4, To: 5}}
	})
	with("playing", func(m *Model) {
		m.settings.PlayerBind = "lan"
		m.playLANAddrs = func() []player.ShareAddr {
			return []player.ShareAddr{{IP: "192.0.2.10", Iface: "eth0"}, {IP: "198.51.100.7", Iface: "tailscale0"}}
		}
		m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
		m.playResolve = func(context.Context, []string, player.ResolveOptions) (*player.Library, error) {
			lib := &player.Library{}
			for _, n := range []string{"a.mkv", "b.mkv"} {
				lib.Items = append(lib.Items, player.Item{Name: n, Title: n, Size: 1, Origin: n,
					OpenAt: func(context.Context, int64) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("x")), nil }})
			}
			return lib, nil
		}
		m.tab, m.listPreview = TabLists, []string{anime}
		m.Update(readyFrom(t, pressKey(m, 'P')))
		if m.play.sess == nil || m.modal != ModalPlay {
			t.Fatal("nothing plays")
		}
	})
	out = append(out, keyScreen{"statistics", func(w, h int) *Model {
		m := statsModel(t, w, h)
		follow(m, m.openStats())
		return m
	}})
	releases := func(name string, open func(r *relTest)) {
		out = append(out, keyScreen{name, func(w, h int) *Model {
			r := newSuggestTest(t, w, h)
			open(r)
			return r.Model
		}})
	}
	releases("releases, none", func(r *relTest) { r.press("L") })
	releases("releases, suggestions", func(r *relTest) { r.press("D", "esc", "L", "s"); r.shows("Not in the backup") })
	releases("releases, a list", func(r *relTest) { r.press("D", "esc", "L", "s", "enter"); r.shows("Awaited releases") })
	releases("releases, one", func(r *relTest) { r.press("D", "esc", "L", "s", "enter", "enter") })
	return out
}

// did is what a key did, as far as the user sees: the screen, and whether something
// goes on from there.
type did struct {
	screen string
	more   bool
}

// madeUp is what isn't the same twice: ports, and the addresses of what plays.
var madeUp = regexp.MustCompile(`\b\d{5}\b|/[0-9a-f]{4,}\b|\b[0-9a-f]{12,}/`)

func press(m *Model, key string) did {
	keys(m, "f12") // the clock starts with the first key
	m.View()
	m.View() // where what has the focus grew, the list goes on to it
	cmd := keys(m, key)
	return didBy(m, cmd)
}

func didBy(m *Model, cmd tea.Cmd) did {
	m.View()
	defer m.cancelAllJobs()
	more := cmd != nil
	if more && (m.play.loading || m.mux.phase == muxChecking || m.compare.reading() > 0 || m.inspectLoading) { // the end of the test waits for it
		defer runCmd(cmd)
	}
	if m.modal == ModalNone && m.tab == TabTransfers { // it may have begun, or be waiting
		return did{"the transfers", more}
	}
	return did{madeUp.ReplaceAllString(screen(m), "#"), more}
}

// A window does nothing by a key that its list of keys doesn't tell of, and each of
// those that it tells of does something: the same by the list as by the key.
func TestTheListTellsOfEveryKey(t *testing.T) {
	moving := strings.Fields("up down left right home end pgup pgdown tab shift+tab k j g G h l esc q ?")
	var typed []string
	for c := '!'; c <= '~'; c++ {
		typed = append(typed, string(c))
	}
	typed = append(typed, " ", "enter", "backspace", "delete", "ctrl+s", "ctrl+d", "ctrl+r", "ctrl+u", homeKey)
	// Those that only say why there is nothing for them to do aren't told of, nor
	// what asks for a name to give to nothing, opens an empty window, or does as
	// another key does.
	why := []string{"They are the same files", "This source has a single release", "Connect MyAnimeList", "Nothing to update on MAL", "Keep at least 1 target", "Ano.tar.enc is a single file already", "there is nothing to undo", "Choose one of the releases", "Only what is in a .tar.enc", "merged files are known by your tag"}
	of := map[string]string{"layout": "W r m", "layout, from a download": "x", "selection of nothing": "F M", "mux, a source": "v a l", "mux, nothing": "v a l", "releases, suggestions": "+", "releases, one": "+"}
	seen := map[string]bool{}
	for i, sc := range keyScreens(t) {
		t.Run(sc.name, func(t *testing.T) {
			t.Setenv("PATH", "")   // no rclone is started for each key
			sc := keyScreens(t)[i] // what it opens is closed before the next one
			draw := func() *Model {
				m := sc.draw(42, 21)
				t.Cleanup(m.stopLibrary)
				if m.play.sess != nil {
					t.Cleanup(m.play.sess.Close)
				}
				m.clipOut, m.statusMsg = io.Discard, ""
				m.compareRead = func(_ context.Context, target string, _ compare.Options) compare.Source {
					return compare.Source{Target: target, Err: "no peers"}
				}
				m.muxPrepare = func(context.Context, mux.Options) (*mux.Plan, error) { return nil, io.EOF }
				m.playResolve = func(context.Context, []string, player.ResolveOptions) (*player.Library, error) { return nil, io.EOF }
				if c := &m.compare; c.ctx == nil { // it wasn't opened by a key
					c.ctx, c.slots = t.Context(), make(chan struct{}, 4)
				}
				if m.library.srv != nil {
					m.settings.LibraryPassword = "the same" // it was made up
				}
				return m
			}
			m := draw()
			m.View()
			listed := keysOf(m.windowKeys())
			id := fmt.Sprint(m.modal, listed)
			if len(listed) == 0 || seen[id] || strings.HasPrefix(sc.name, "mux review") { // its episodes aren't real: see TestMuxWindowSeveralSourcesAndTracks
				return
			}
			seen[id] = true

			idle := press(m, "f12")
			known, moves := map[did]bool{idle: true}, map[did]bool(nil)
			for _, k := range listed {
				does := press(draw(), k)
				if nowhere := m.modal == ModalWatch && k == "enter" && m.watchUI.rows[0].c.Last.Target == ""; does == idle && !nowhere {
					t.Errorf("%q does nothing:\n%s", k, does.screen)
				}
				known[does] = true

				m := draw()
				keys(m, "f12")
				m.View()
				if !m.frame.win.more { // the window itself tells of them all
					continue
				}
				keys(m, "?")
				cmd := tapKeyInList(t, m, k)
				if m.more.open {
					t.Errorf("the list stays after %q", k)
				}
				if got := didBy(m, cmd); m.modal != ModalConfirm && got.screen != does.screen {
					t.Errorf("%q from the list leads to\n%s\nand not to\n%s", k, got.screen, does.screen)
				}
			}
			for _, k := range typed {
				if slices.Contains(listed, k) || slices.Contains(moving, k) {
					continue
				}
				if m == nil {
					m = draw()
				}
				does := press(m, k)
				if does == idle {
					continue
				}
				onPurpose := slices.Contains(strings.Fields(of[sc.name]), k) || slices.ContainsFunc(why, func(w string) bool { return strings.HasPrefix(m.statusMsg, w) })
				if !known[does] && !onPurpose && moves == nil {
					moves = map[did]bool{}
					for _, k := range moving {
						moves[press(draw(), k)] = true
					}
				}
				if !known[does] && !onPurpose && !moves[does] {
					t.Errorf("%q isn't in the list, and leads to\n%s", k, does.screen)
				}
				known[does], m = true, nil
			}
		})
	}
	if len(seen) < 20 {
		t.Errorf("only %d windows were tried", len(seen))
	}
}

func peekOfAno(m *Model, episodes int) {
	idx := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc", Name: "Ano.tar.enc"}
	for i := range episodes {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: fmt.Sprintf("Ano/%02d.mkv", i), Size: 1 << 30})
	}
	m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, idx.Name, idx.Target, idx, "Ano"
	m.peekSelected = map[string]bool{}
	m.rebuildPeekRows()
	m.View()
}

func TestTheListOfKeys(t *testing.T) {
	m := muxTestModel(t, 42, 21)
	peekOfAno(m, 40)
	for range 25 {
		keys(m, "down")
		m.View()
	}
	at, focus := m.modalScroll, m.peekCur
	if at == 0 {
		t.Fatal("nothing to scroll")
	}

	// It goes up and down by itself, with keys, the wheel or a finger.
	tapEdge(t, m, "?")
	wantOnScreen(t, m, "Keys", "Enter restores", "? Back · Esc")
	if s := screen(m); strings.Contains(s, "24.mkv") || m.more.scroll != 0 {
		t.Fatalf("scrolled by %d:\n%s", m.more.scroll, s)
	}
	m.Update(tea.MouseMsg{X: 20, Y: 10, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m.View()
	if m.more.scroll == 0 {
		t.Error("the wheel doesn't move the list")
	}
	keys(m, "end")
	wantOnScreen(t, m, "t shows the transfers")
	keys(m, "home")
	wantOnScreen(t, m, "Enter restores")
	keys(m, "end")
	if m.modalScroll != at || m.peekCur != focus {
		t.Errorf("the window under it went from %d to %d, and its focus from %d to %d", at, m.modalScroll, focus, m.peekCur)
	}
	if tapEdge(t, m, "?"); m.more.open || m.modal != ModalRemotePeek {
		t.Fatalf("open: %v, modal %d", m.more.open, m.modal)
	}

	// It begins at its top each time, and one of its keys acts on what is in focus.
	m.View()
	keys(m, "?")
	if m.View(); m.more.scroll != 0 {
		t.Errorf("opened at %d", m.more.scroll)
	}
	tapKeyInList(t, m, " ")
	if want := m.peekRows[focus].Path; m.more.open || !m.peekSelected[want] || len(m.peekSelected) != 1 {
		t.Errorf("marked %v, not %q", m.peekSelected, want)
	}
	m.View()
	keys(m, "?")
	m.View()
	if keys(m, "c"); m.more.open || len(m.peekSelected) != 0 { // typed, with the list open
		t.Errorf("open: %v, marked %v", m.more.open, m.peekSelected)
	}

	// Of a window that isn't there any more there is nothing to list.
	m.View()
	keys(m, "?")
	m.modal, m.selected = ModalSelection, map[string]bool{"nyaa:12": true, "nyaa:13": true}
	m.View()
	if m.more.open || !m.frame.win.more {
		t.Error("the keys of one window are shown over another")
	}

	// Typed into the filter, ? is only that; tapped, it isn't typed.
	m.modal = ModalRemotePeek
	m.View()
	if keys(m, "/", "?"); m.more.open || m.peekFilter != "?" {
		t.Errorf("open: %v, filter %q", m.more.open, m.peekFilter)
	}
	keys(m, "backspace", "3")
	tapEdge(t, m, "?")
	if !m.more.open || m.peekFilterMode || m.peekFilter != "3" {
		t.Errorf("open: %v, still typing: %v, filter %q", m.more.open, m.peekFilterMode, m.peekFilter)
	}
}

// With the phone's keyboard closed there may be room for them all: the list goes.
func TestTheListOfKeysGoesWithTheKeyboard(t *testing.T) {
	m := backupModel(t, 42, 21)
	follow(m, keys(m, "D"))
	m.View()
	keys(m, "?")
	wantOnScreen(t, m, "Keys", "sends what is missing", "searches Nyaa")
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
	if s := screen(m); m.more.open || m.frame.win.more || m.modal != ModalBackup {
		t.Errorf("the list is still there, with all of it in the window:\n%s", s)
	}
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 21})
	m.View()
	if m.more.open {
		t.Error("the list came back by itself")
	}
}

// What a stray tap would lose asks first, from the list too. The keyboard doesn't.
func TestTheListOfKeysAsks(t *testing.T) {
	three := map[string]bool{"Animes/Letra A/Ano => X/Y": true, "Animes/Letra B/Bo": true, "nyaa:12": true}
	m := muxTestModel(t, 42, 21)
	m.selected = maps.Clone(three)
	m.openSelectionModal()
	tapEdge(t, m, "?")
	tapKeyInList(t, m, "c")
	if wantOnScreen(t, m, "Empty the selection?", "3 items"); len(m.selected) != 3 {
		t.Fatalf("%d left", len(m.selected))
	}
	if keys(m, "esc"); m.modal != ModalSelection || len(m.selected) != 3 {
		t.Fatalf("modal %d, %d left", m.modal, len(m.selected))
	}
	tapEdge(t, m, "?")
	tapKeyInList(t, m, "c")
	if keys(m, "y"); len(m.selected) != 0 {
		t.Errorf("%d left after a yes", len(m.selected))
	}
	m.modal, m.selected = ModalNone, maps.Clone(three)
	m.openSelectionModal()
	m.View()
	if keys(m, "c"); m.modal == ModalConfirm || len(m.selected) != 0 {
		t.Errorf("modal %d, %d left", m.modal, len(m.selected))
	}

	// Undoing all the folders, but not those of one.
	m.modal, m.selected = ModalNone, maps.Clone(three)
	m.openSelectionModal()
	keys(m, "L")
	tapEdge(t, m, "?")
	tapKeyInList(t, m, "R")
	if wantOnScreen(t, m, "Put it all back as it was?"); !m.selected["Animes/Letra A/Ano => X/Y"] {
		t.Fatalf("%v", m.selected)
	}
	if keys(m, "y"); m.selected["Animes/Letra A/Ano => X/Y"] || len(m.selected) != 3 {
		t.Errorf("after a yes: %v", m.selected)
	}
}

// The edge of Help tells of the commands, which have what the tabs can do.
func TestHelpLeadsToTheCommands(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, w := range []int{36, 42, 100} {
			m := muxTestModel(t, w, 21)
			keys(m, "?")
			tapEdge(t, m, "ctrl+p")
			if m.modal != ModalPalette {
				t.Errorf("at %d columns: modal %d", w, m.modal)
			}
		}
	})
}
