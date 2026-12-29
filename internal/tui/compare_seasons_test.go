package tui

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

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
