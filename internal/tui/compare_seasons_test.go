package tui

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/player"
)

// numbered makes the files of a source, a name for each episode.
func numbered(name string, from, to int) (out []player.Item) {
	for i := from; i <= to; i++ {
		n := fmt.Sprintf(name, i)
		out = append(out, player.Item{Name: path.Base(n), Path: n, Rel: n})
	}
	return out
}

const (
	drStoneBoth   = "nyaa:https://nyaa.si/view/1655039"
	drStoneFirst  = "tosho:525802"
	drStoneSecond = "nyaa:https://nyaa.si/view/1634504"
)

// drStone are the releases of the user's case: one of two seasons with the
// subtitles, and the best video of each, the second of which doesn't state it.
func drStone() []compare.Source {
	judas := compareSource(drStoneBoth, "[Judas] Dr. Stone (Seasons 1-2) [BD 1080p]", 35, 20, 84, "jpn eng", "eng por")
	judas.Files = append(numbered("[Judas] Dr. Stone S1/[Judas] Dr. Stone - S01E%02d.mkv", 1, 24), numbered("[Judas] Dr. Stone S2/[Judas] Dr. Stone - S02E%02d.mkv", 1, 11)...)
	judas.Releases = []compare.Release{{Name: "[Judas]", Season: "Dr. Stone S1", Targets: []string{drStoneBoth + "|S1"}, Episodes: 24}, {Name: "[Judas]", Season: "Dr. Stone S2", SeasonNo: 1, Targets: []string{drStoneBoth + "|S2"}, Episodes: 11}}
	fle := compareSource(drStoneFirst, "Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE", 24, 25, 93, "jpn eng", "eng")
	fle.Files = numbered("Dr.STONE.S01E%02d.1080p.BluRay.Opus2.0.x265-FLE.mkv", 1, 24)
	sam := compareSource(drStoneSecond, "[sam] Dr. STONE - Stone Wars [BD 1080p FLAC]", 11, 25, 93, "jpn eng", "eng")
	sam.Files = numbered("[sam] Dr. STONE - Stone Wars - %02d [BD 1080p FLAC].mkv", 1, 11)
	return []compare.Source{judas, fle, sam}
}

func TestCompareVideoOfTwoSeasons(t *testing.T) {
	m, _, _ := compareModel(t, drStone(), nil)
	for _, x := range []string{drStoneBoth, drStoneFirst, drStoneSecond} {
		m.selected[x] = true
	}
	settle(m, keys(m, "F"))
	at := func(target string) {
		m.compare.cur = slices.IndexFunc(m.compare.rows, func(r compareRow) bool { return r.target == target })
	}
	videos := func() []string { return slices.Sorted(slices.Values(m.compare.role[muxVideo])) }
	both := []string{drStoneSecond, drStoneFirst}
	if !slices.Equal(videos(), both) || !slices.Equal(m.compare.role[muxSubs], []string{drStoneBoth}) {
		t.Fatalf("suggested %q", m.compare.role)
	}
	at(drStoneBoth)
	if view := flat(m); strings.Count(view, "✓ Mux: video from here") != 2 || !strings.Contains(view, "✓ Mux: subtitles from here") || strings.Contains(view, "of 35 ep") {
		t.Fatalf("the marks:\n%s", view)
	}
	// It is one release, with two seasons.
	if view := flat(m); !strings.Contains(view, "e Seasons (2)") || strings.Contains(view, "e Releases") {
		t.Fatalf("what e opens:\n%s", view)
	}

	// By hand, each adds to the other, as the third source tells their seasons.
	at(drStoneSecond)
	keys(m, "v")
	if !slices.Equal(videos(), []string{drStoneFirst}) {
		t.Fatalf("taken off: %q", videos())
	}
	keys(m, "v")
	if !slices.Equal(videos(), both) {
		t.Fatalf("back: %q", videos())
	}
	keys(m, "enter")
	if s := &m.mux; m.modal != ModalMux || !slices.Equal(s.src[muxVideo], []string{drStoneFirst, drStoneSecond}) || !slices.Equal(s.src[muxSubs], []string{drStoneBoth}) {
		t.Fatalf("modal %d, sources %q", m.modal, s.src)
	}
}

func TestCompareSearchesForItsSeasons(t *testing.T) {
	const container, fourth, second = "remote:x:Animes/Dr_Stone.tar.enc", "nyaa:https://nyaa.si/view/4", "nyaa:https://nyaa.si/view/2"
	found := func(seasons []int) []compare.Found {
		last := compare.Found{Target: fourth, Title: "[S] Dr. Stone S04", Site: "Nyaa", Seeders: 100}
		if len(seasons) == 0 {
			return []compare.Found{last}
		}
		return []compare.Found{{Target: second, Title: "[S] Dr. Stone S02", Site: "Nyaa", Seeders: 9}, last}
	}
	open := func(target, title string, src compare.Source) (m *Model, asked *[]string, cmd tea.Cmd) {
		m, _, _ = compareModel(t, []compare.Source{src}, nil)
		asked = new([]string)
		m.compareSearch = func(_ context.Context, q string, o compare.SearchOptions) ([]compare.Found, []string, error) {
			*asked = append(*asked, fmt.Sprint(q, o.Seasons))
			return found(o.Seasons), nil, nil
		}
		m.cacheNyaaTitle(target, title)
		return m, asked, m.openCompare([]string{target})
	}
	wantAsked := func(what string, asked *[]string, want ...string) {
		t.Helper()
		if !slices.Equal(*asked, want) {
			t.Errorf("%s: asked %q, want %q", what, *asked, want)
		}
	}

	// The title of a torrent tells them, so one search is enough.
	judas := drStone()[0]
	m, asked, cmd := open(drStoneBoth, judas.Label, judas)
	settle(m, cmd)
	wantAsked("told by the title", asked, "Dr. Stone[1 2]")

	// Of a container, only its files do. What was found stays meanwhile, and the
	// release in focus stays so.
	judas.Target = container
	m, asked, _ = open(container, "", judas)
	settle(m, m.cmdCompareSearch(m.compare.query))
	m.compare.cur = 2
	_, again := m.Update(msgCompareRead{seq: m.compare.seq, src: judas})
	if on := m.compare.focusTargets(); !slices.Equal(on, []string{fourth}) || !m.compare.searching {
		t.Fatalf("while it searches again: on %q", on)
	}
	settle(m, again)
	wantAsked("told by the files", asked, "Dr Stone[]", "Dr Stone[1 2]")
	if on := m.compare.focusTargets(); !slices.Equal(on, []string{fourth}) || m.compare.found[0].Target != second {
		t.Errorf("the focus went to %q", on)
	}
	// Once is enough, and when it fails there is what the first search found.
	if m.searchItsSeasons(judas) != nil {
		t.Error("searches once more")
	}
	m.compare.searching = true
	m.Update(msgCompareFound{seq: m.compare.searchSeq, err: context.DeadlineExceeded})
	if m.compare.searchErr != "" || len(m.compare.found) != 2 || m.compare.searching {
		t.Errorf("a search that failed: %q, %d found", m.compare.searchErr, len(m.compare.found))
	}

	// On Anitsu, the folder of the anime in the catalog is its first season.
	const anime = "Animes/Letra D/Dr. Stone"
	cloud := func(target, folder string) (m *Model, asked *[]string) {
		src := compareSource(target, "Dr. Stone", 24, 20, 70, "jpn", "por")
		src.Files = numbered(folder+"/[A] Dr. Stone - %02d.mkv", 1, 24)
		m, asked, _ = open(target, "", src)
		m.catAll = []catalog.Entry{{Name: "Dr. Stone", Path: "Animes/Letra D"}}
		_, cmd := m.Update(msgCompareRead{seq: m.compare.seq, src: src})
		settle(m, cmd)
		return m, asked
	}
	_, asked = cloud(anime, anime+"/[BD 1080p]")
	wantAsked("the anime of the catalog", asked, "Dr. Stone[1]")
	_, asked = cloud(anime, anime)
	wantAsked("its files in no other folder", asked, "Dr. Stone[1]")
	_, asked = cloud(anime+"/Dr. Stone - Stone Wars", anime+"/Dr. Stone - Stone Wars")
	wantAsked("another folder of it", asked)

	// Several sources aren't looked up at all.
	m, asked, _ = open(container, "", judas)
	settle(m, m.openCompare([]string{container, drStoneFirst}))
	wantAsked("several sources", asked)
}
