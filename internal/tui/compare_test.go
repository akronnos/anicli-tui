package tui

import (
	"context"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/player"
)

// source is what a read target offers.
func compareSource(target, label string, episodes, picture, total int, audio, subs string) compare.Source {
	s := compare.Source{Target: target, Label: label, Badge: "[Nyaa]", Episodes: episodes, Videos: episodes, Size: int64(episodes) << 30, Sample: label + " - 01.mkv"}
	s.Info.Video = []inspect.VideoStream{{Codec: "hevc", Height: 1080, BitDepth: 10}}
	for _, l := range strings.Fields(audio) {
		s.Info.Audio = append(s.Info.Audio, inspect.AudioStream{Codec: "opus", Language: l, Channels: 2})
	}
	for _, l := range strings.Fields(subs) {
		s.Info.Subtitles = append(s.Info.Subtitles, inspect.SubtitleStream{Language: l})
	}
	s.Info.Score.Total, s.Info.Score.Grade, s.Info.Score.Breakdown.Resolution = total, "A", picture
	return s
}

// compareModel answers reads from srcs and searches from found.
func compareModel(t *testing.T, srcs []compare.Source, found []compare.Found) (m *Model, reads func() []string, searches *[]string) {
	t.Helper()
	m = muxTestModel(t, 42, 60)
	var (
		mu   sync.Mutex
		done []string
	)
	m.compareRead = func(_ context.Context, target string, _ compare.Options) compare.Source {
		mu.Lock()
		done = append(done, target)
		mu.Unlock()
		for _, s := range srcs {
			if s.Target == target {
				return s
			}
		}
		return compare.Source{Target: target, Label: "?", Err: "it took too long (a torrent without peers?)"}
	}
	searches = new([]string)
	m.compareSearch = func(_ context.Context, q string, _ compare.SearchOptions) ([]compare.Found, []string, error) {
		*searches = append(*searches, q)
		return found, nil, nil
	}
	return m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(done)
	}, searches
}

// settle runs cmd and hands the model everything it brings.
func settle(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			settle(m, c)
		}
		return
	}
	if msg != nil {
		m.Update(msg)
	}
}

func TestCompareFromTheBrowseTabToMux(t *testing.T) {
	const anime = "Animes/Letra F/Frieren"
	bd, dub := "nyaa:https://nyaa.si/view/1", "tosho:2"
	eps := int64(28)
	m, reads, searches := compareModel(t, []compare.Source{
		compareSource(anime, "Frieren", 24, 20, 70, "jpn por", "por"),
		compareSource(bd, "[K] Frieren BD", 28, 25, 80, "jpn", "eng"),
	}, []compare.Found{
		{Target: bd, Title: "[K] Frieren BD", Site: "Nyaa", Size: 20 << 30, Seeders: 139, SeaDex: true},
		{Target: dub, Title: "[D] Frieren Dual", Site: "AnimeTosho", Seeders: 5},
	})
	m.catAll = []catalog.Entry{{Name: "Frieren", Path: "Animes/Letra F", Episodes: &eps}}
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra F", Files: []anitsu.FileInfo{{Name: "Frieren", IsDirectory: true}}})

	// One anime alone is also looked up.
	settle(m, keys(m, "F"))
	view := screen(m)
	if m.modal != ModalCompare || !slices.Equal(*searches, []string{"Frieren"}) {
		t.Fatalf("modal %d, searched %q", m.modal, *searches)
	}
	for _, want := range []string{"1. [Nyaa] Frieren", "70/100 (A) · 24 of 28 ep", "HEVC 1080p 10-bit · 1.0 GiB/ep", "Audio: jpn Opus 2.0 · por Opus", "Subs: por", "[K] Frieren BD", "139 seeders", "↵ Mux · v/a/l Use"} {
		if !strings.Contains(view, want) {
			t.Errorf("no %q in\n%s", want, view)
		}
	}
	if strings.Contains(view, "Mux:") {
		t.Errorf("a merge of one source was suggested:\n%s", view)
	}

	// Adding a release reads it and suggests the merge.
	keys(m, "down", "down")
	if !slices.Equal(m.compare.focusTargets(), []string{bd}) {
		t.Fatalf("focus on %q", m.compare.focusTargets())
	}
	settle(m, keys(m, "enter"))
	if !slices.Equal(m.compare.focusTargets(), []string{dub}) { // stays on the releases
		t.Fatalf("focus went to %q", m.compare.focusTargets())
	}
	view = flat(m)
	if !strings.Contains(view, "✓ Mux: video from here") || !strings.Contains(view, "✓ Mux: audio, subtitles from here") || !strings.Contains(view, "80/100 (A) ★") {
		t.Fatalf("no suggestion:\n%s", view)
	}

	// Enter on a source opens the merge window filled.
	keys(m, "g", "enter")
	s := &m.mux
	if m.modal != ModalMux || !slices.Equal(s.src[muxVideo], []string{bd}) || !slices.Equal(s.src[muxAudio], []string{anime}) || !slices.Equal(s.src[muxSubs], []string{anime}) {
		t.Fatalf("modal %d, sources %q", m.modal, s.src)
	}
	if s.in[mfAudioLang].Value() != "por" || s.in[mfSubsLang].Value() != "por" || !s.keep[muxAudio] || s.focus != mfCheck {
		t.Fatalf("langs %q %q, keep %v, focus %d", s.in[mfAudioLang].Value(), s.in[mfSubsLang].Value(), s.keep, s.focus)
	}
	if view := screen(m); !strings.Contains(view, "Sources chosen in the comparison") || strings.Contains(view, "Open with M") {
		t.Fatalf("mux window:\n%s", view)
	}
	keys(m, "esc")
	if m.modal != ModalCompare {
		t.Fatalf("Esc went to %d instead of back", m.modal)
	}

	// F on something already compared shows it again, without reading twice.
	keys(m, "esc")
	if m.modal != ModalNone {
		t.Fatalf("modal %d", m.modal)
	}
	settle(m, keys(m, "F"))
	if n := len(m.compare.rows); m.modal != ModalCompare || n != 2 || len(reads()) != 2 || len(*searches) != 1 {
		t.Fatalf("%d sources, read %q, searched %q", n, reads(), *searches)
	}
}

func TestCompareMarkedSources(t *testing.T) {
	a, b, c := "Animes/Letra A/Ano", "nyaa:https://nyaa.si/view/7", "tosho:9"
	m, reads, searches := compareModel(t, []compare.Source{
		compareSource(a, "Ano", 12, 20, 70, "jpn por", "por"),
		compareSource(b, "[B] Ano", 12, 25, 80, "jpn", "por"),
	}, nil)
	for _, x := range []string{a, b, c} {
		m.selected[x] = true
	}
	settle(m, keys(m, "F"))
	view := screen(m)
	if len(m.compare.rows) != 3 || len(*searches) != 0 || !strings.Contains(view, "it took too long") {
		t.Fatalf("%d sources, searched %q:\n%s", len(m.compare.rows), *searches, view)
	}
	if !reflect.DeepEqual(m.compare.role, [muxRoles][]string{{b}, {a}, nil}) {
		t.Fatalf("suggested %q", m.compare.role)
	}

	// Picks by hand stand, and a source that failed can't be one.
	keys(m, "l") // Ano's subtitles
	if !reflect.DeepEqual(m.compare.role, [muxRoles][]string{{b}, {a}, {a}}) {
		t.Fatalf("after l: %q", m.compare.role)
	}
	for i, r := range m.compare.rows {
		if r.src.Err != "" {
			m.compare.cur = i
		}
	}
	keys(m, "v")
	if !slices.Equal(m.compare.role[muxVideo], []string{b}) || !m.statusIsErr {
		t.Fatalf("an unread source was picked: %q", m.compare.role)
	}
	settle(m, keys(m, "r"))
	if n := len(reads()); n != 4 || !reflect.DeepEqual(m.compare.role, [muxRoles][]string{{b}, {a}, {a}}) {
		t.Fatalf("read %d times, picks %q", n, m.compare.role)
	}
	keys(m, "x")
	if len(m.compare.rows) != 2 {
		t.Fatalf("%d sources left", len(m.compare.rows))
	}

	// The same source for everything is not a merge.
	m.compare.role = [muxRoles][]string{{b}, {b}, nil}
	keys(m, "g", "enter")
	if m.modal != ModalCompare || !m.statusIsErr {
		t.Fatalf("modal %d", m.modal)
	}

	// d and s take the source in focus.
	m.compare.cur = 1
	keys(m, "s")
	if m.modal != ModalStream || !slices.Equal(m.streamTargets, []string{m.compare.rows[1].target}) {
		t.Fatalf("modal %d, %q", m.modal, m.streamTargets)
	}
}

func TestCompareSearchByHand(t *testing.T) {
	m, _, searches := compareModel(t, nil, []compare.Found{{Target: "tosho:3", Title: "[X] Bocchi", Site: "AnimeTosho"}})
	m.tab = TabCatalog
	keys(m, "F") // nothing in focus: asks for a name
	if m.modal != ModalCompare || !m.compare.typing {
		t.Fatalf("modal %d, typing %v", m.modal, m.compare.typing)
	}
	keys(m, strings.Split("qF", "")...) // letters, not commands
	settle(m, keys(m, "enter"))
	if !slices.Equal(*searches, []string{"qF"}) || !strings.Contains(screen(m), "[X] Bocchi") {
		t.Fatalf("searched %q:\n%s", *searches, screen(m))
	}
	// An older search's answer is dropped.
	m.Update(msgCompareFound{seq: m.compare.searchSeq - 1, found: []compare.Found{{Title: "old"}}})
	if strings.Contains(screen(m), "old") {
		t.Fatal("an old answer was shown")
	}
}

func TestInspectTorrentFromSearch(t *testing.T) {
	it := nyaa.TorrentItem{ID: "7", Title: "[B] Ano", ViewURL: "https://nyaa.si/view/7"}
	target := torrentItemTarget(it)
	m, reads, _ := compareModel(t, []compare.Source{compareSource(target, "[B] Ano", 12, 25, 80, "jpn", "por")}, nil)
	m.tab, m.searchSource, m.nyaaItems = TabSearch, searchNyaa, []nyaa.TorrentItem{it}
	cmd := keys(m, "i")
	if m.modal != ModalInspect || !strings.Contains(screen(m), "Reading an episode of the torrent…") {
		t.Fatalf("modal %d:\n%s", m.modal, screen(m))
	}
	settle(m, cmd)
	if view := screen(m); !slices.Equal(reads(), []string{target}) || !strings.Contains(view, "80/100") {
		t.Fatalf("read %q:\n%s", reads(), view)
	}
}

// The user's case, "91 Days": the special of the anime is in a folder of its own,
// and the best release has it with the episodes.
func TestCompareSourcesThatCompleteEachOther(t *testing.T) {
	const folder, udf, other = "Animes/0-9/91 Days", "nyaa:https://nyaa.si/view/1319208", "tosho:5"
	files := func(name string, from, to int) []player.Item {
		var out []player.Item
		for i := from; i <= to; i++ {
			n := fmt.Sprintf(name, i)
			out = append(out, player.Item{Name: path.Base(n), Path: n, Rel: n})
		}
		return out
	}
	rels := []compare.Release{
		{Name: "[Valar e Leonardo] [BD 1080p]", Season: "91 Days", Targets: []string{folder + "/91 Days/BD"}, Episodes: 12, Videos: 12},
		{Name: "[Valar] [HDTV 720p]", Season: "91 Days", Targets: []string{folder + "/91 Days/HDTV"}, Episodes: 12, Videos: 12},
		{Name: "[Anirrent] [BDRip]", Season: "91 Days - Especial", SeasonNo: 1, Targets: []string{folder + "/91 Days - Especial/a.mkv"}, Episodes: 1, Videos: 1},
	}
	m, _, _ := compareModel(t, nil, nil)
	m.compareRead = func(_ context.Context, target string, o compare.Options) compare.Source {
		s := compareSource(target, "[UDF] 91 Days (BDRip 1080p)", 13, 25, 90, "eng jpn", "eng")
		s.Files = files("[UDF] 91 Days/[UDF] 91 Days - %02dv2 (BDRip).mkv", 1, 13)
		switch {
		case target == other:
			s = compareSource(target, "[X] 91 Days", 4, 20, 70, "jpn", "por")
			s.Files = files("[X] 91 Days/[X] 91 Days - %02d.mkv", 10, 13)
		case target == folder && o.Choice == nil:
			return compare.Source{Target: target, Label: "91 Days", Badge: "[Anitsu]", Releases: rels}
		case target == folder:
			c := o.Choice
			s = compareSource(target, c.Name, 12, 22, 83, "jpn", "por")
			s.Release, s.Seasons, s.Targets = c.Name, c.Seasons, c.Targets
			s.Files = files("91 Days/BD/[VF] 91Days %02d [BD].mkv", 1, 12)
			if strings.Contains(c.Name, "Anirrent") {
				s.Episodes, s.Videos, s.Files = 1, 1, files("91 Days - Especial/[Anirrent] 91 Days - %02d Especial [BDRip].mkv", 13, 13)
			}
		}
		return s
	}
	for _, x := range []string{folder, udf} {
		m.selected[x] = true
	}
	settle(m, keys(m, "F"))
	m.compare.cur = slices.IndexFunc(m.compare.rows, func(r compareRow) bool { return r.asks })
	settle(m, keys(m, "enter"))
	keys(m, "g", " ", "end", " ") // both releases of the episodes, and one of the special
	settle(m, keys(m, "enter"))
	at := func(label string) {
		t.Helper()
		m.compare.cur = slices.IndexFunc(m.compare.rows, func(r compareRow) bool { return strings.Contains(r.src.Label, label) })
		if m.compare.cur < 0 {
			t.Fatalf("no %s on the list", label)
		}
	}
	subs := func() []string {
		var out []string
		for _, id := range m.compare.role[muxSubs] {
			out = append(out, m.compare.row(id).src.Label)
		}
		return out
	}
	both := []string{"[Valar e Leonardo] [BD 1080p]", "[Anirrent] [BDRip]"}
	if len(m.compare.rows) != 4 || !slices.Equal(subs(), both) {
		t.Fatalf("%d sources, subtitles from %q", len(m.compare.rows), subs())
	}
	at("Valar")
	wantOnScreen(t, m, "✓ Mux: subtitles from here (12 of 13 ep)", "✓ Mux: subtitles from here (1 of 13 ep)", "✓ Mux: video from here")

	// By hand, one mark at a time.
	at("Anirrent")
	keys(m, "l")
	if !slices.Equal(subs(), both[:1]) {
		t.Fatalf("taken off: %q", subs())
	}
	keys(m, "l")
	if !slices.Equal(subs(), both) {
		t.Fatalf("back: %q", subs())
	}
	// What has some of the episodes already given takes the place of that.
	settle(m, m.addCompare(other))
	at("[X]")
	keys(m, "l")
	if !slices.Equal(subs(), []string{"[X] 91 Days"}) {
		t.Fatalf("a source with the same episodes: %q", subs())
	}
	wantOnScreen(t, m, "✓ Mux: subtitles from here (4 of 13 ep)")
	at("Anirrent") // of the special alone, it has all
	keys(m, "v")
	if view := flat(m); !strings.Contains(view, "✓ Mux: subtitles from here") || strings.Contains(view, "of 1 ep") {
		t.Fatalf("a source with all of the video's:\n%s", view)
	}
	at("UDF")
	keys(m, "v")
	at("Valar")
	keys(m, "l")
	at("Anirrent")
	keys(m, "l")
	if !slices.Equal(subs(), both) {
		t.Fatalf("the two again: %q", subs())
	}
	keys(m, "v") // the video too: this takes the place of what has the special
	if got := m.compare.role[muxVideo]; len(got) != 1 || !strings.Contains(got[0], "Especial") {
		t.Fatalf("the video comes from %q", got)
	}
	at("Valar")
	keys(m, "v")
	if got := m.compare.role[muxVideo]; len(got) != 2 || !strings.Contains(got[1], "/91 Days/BD") {
		t.Fatalf("the video comes from %q", got)
	}
	at("UDF") // and this, of both
	keys(m, "v")
	if got := m.compare.role[muxVideo]; !slices.Equal(got, []string{udf}) {
		t.Fatalf("the video comes from %q", got)
	}

	// The merge gets both, which aren't those of the audio.
	m.mux.setJoint(true)
	keys(m, "enter")
	s := &m.mux
	if m.modal != ModalMux || !slices.Equal(s.src[muxVideo], []string{udf}) || !slices.Equal(s.src[muxSubs], []string{rels[0].Targets[0], rels[2].Targets[0]}) || len(s.src[muxAudio]) != 0 || s.joint {
		t.Fatalf("modal %d, sources %q, joint %v", m.modal, s.src, s.joint)
	}
	if s.in[mfSubsLang].Value() != "por" || !s.keep[muxSubs] || strings.Contains(m.statusMsg, "Different editions") {
		t.Fatalf("language %q, kept %v, %q", s.in[mfSubsLang].Value(), s.keep, m.statusMsg)
	}
	// Taken off the list, it gives nothing any more; nor when others are chosen.
	keys(m, "esc")
	marked := slices.Clone(m.compare.role[muxSubs])
	at("Anirrent")
	keys(m, "x")
	if got := m.compare.role[muxSubs]; !slices.Equal(got, marked[:1]) {
		t.Fatalf("a source that is gone: %q", got)
	}
	at("Valar")
	keys(m, "e", "g", " ", "end", " ") // only the special
	settle(m, keys(m, "enter"))
	if got := m.compare.role[muxSubs]; len(got) != 0 || !slices.Equal(m.compare.role[muxVideo], []string{udf}) {
		t.Fatalf("a release that was left out: %q", got)
	}
}

// The user's case, "Elfen Lied": the episodes and the OVA of the best release are
// two torrents, and the container with the subtitles calls the OVA 10.5.
func TestCompareVideosThatCompleteEachOther(t *testing.T) {
	const container, episodes, ova = "remote:entropy:Animes/Elfen_Lied.tar.enc", "nyaa:https://nyaa.si/view/2085213", "nyaa:https://nyaa.si/view/2085214"
	const tail = ".1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose"
	of := func(target, label string, picture, total int, subs string, names ...string) compare.Source {
		s := compareSource(target, label, len(names), picture, total, "jpn", subs)
		for _, n := range names {
			s.Files = append(s.Files, player.Item{Name: path.Base(n), Path: n, Rel: n})
		}
		return s
	}
	var matt, black []string
	for i := 1; i <= 13; i++ {
		matt = append(matt, fmt.Sprintf("Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - %02d [BD 1080p x265 AAC 5.1][Mattmurdock].mkv", i))
		black = append(black, fmt.Sprintf("Elfen.Lied.S01%s/Elfen.Lied.S01E%02d%s.mkv", tail, i, tail))
	}
	matt = append(matt, "Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - 10.5 [BD 1080p x265 AAC 5.1][Mattmurdock].mkv")
	m, _, _ := compareModel(t, []compare.Source{of(container, "Elfen Lied + OVA [Mattmurdock]", 20, 79, "por eng", matt...),
		of(ova, "Elfen.Lied.S00E01"+tail, 25, 88, "eng", "Elfen.Lied.S00E01"+tail+".mkv"), of(episodes, "Elfen.Lied.S01"+tail, 25, 88, "eng", black...)}, nil)
	for _, x := range []string{container, episodes, ova} {
		m.selected[x] = true
	}
	settle(m, keys(m, "F"))
	at := func(target string) {
		m.compare.cur = slices.IndexFunc(m.compare.rows, func(r compareRow) bool { return r.target == target })
	}
	videos := func() []string { return slices.Sorted(slices.Values(m.compare.role[muxVideo])) }
	if !slices.Equal(videos(), []string{episodes, ova}) || !slices.Equal(m.compare.role[muxSubs], []string{container}) {
		t.Fatalf("suggested %q", m.compare.role)
	}
	at(container)
	if view := flat(m); strings.Count(view, "✓ Mux: video from here") != 2 || !strings.Contains(view, "✓ Mux: subtitles from here") || strings.Contains(view, "of 14 ep") {
		t.Fatalf("the marks:\n%s", view)
	}

	// By hand: off and on again, and one that has all of it in place of both.
	at(ova)
	keys(m, "v")
	if !slices.Equal(videos(), []string{episodes}) {
		t.Fatalf("taken off: %q", videos())
	}
	keys(m, "v")
	if !slices.Equal(videos(), []string{episodes, ova}) {
		t.Fatalf("back: %q", videos())
	}
	at(container)
	keys(m, "v")
	if !slices.Equal(videos(), []string{container}) {
		t.Fatalf("in place of both: %q", videos())
	}
	at(ova)
	keys(m, "v")
	at(episodes)
	keys(m, "v")
	m.compare.role[muxSubs] = []string{container, ova} // the video's own subtitles stay anyway

	// The merge names what it makes after the episodes, whichever was marked first.
	keys(m, "enter")
	s := &m.mux
	if m.modal != ModalMux || !slices.Equal(s.src[muxVideo], []string{episodes, ova}) || !slices.Equal(s.src[muxSubs], []string{container}) || len(s.src[muxAudio]) != 0 {
		t.Fatalf("modal %d, sources %q", m.modal, s.src)
	}
	if s.in[mfSubsLang].Value() != "por" || !s.keep[muxSubs] || strings.Contains(m.statusMsg, "Different editions") {
		t.Fatalf("language %q, kept %v, %q", s.in[mfSubsLang].Value(), s.keep, m.statusMsg)
	}
	keys(m, "esc")
	at(episodes)
	keys(m, "x")
	if !slices.Equal(videos(), []string{ova}) {
		t.Fatalf("one of them is gone: %q", videos())
	}
	wantOnScreen(t, m, "✓ Mux: subtitles from here")
}
