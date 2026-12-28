package tui

import (
	"context"
	"path"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/compare"
)

const ubw = "Animes/Letra F/[2014] UBW"

// ubwReleases are those of a folder with a prologue, two seasons and an OVA.
func ubwReleases() []compare.Release {
	of := func(season int, name, release, folder string, eps, videos int) compare.Release {
		return compare.Release{SeasonNo: season, Season: name, Name: release, Targets: []string{ubw + "/" + name + "/" + folder}, Episodes: eps, Videos: videos, Size: int64(videos) << 28}
	}
	nsk, ea := "[#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit]", "[Anitsu-EA] [BD 1080p x265 FLAC]"
	return []compare.Release{
		of(0, "[2014.1] UBW Prologue", nsk, "NSK - 00.mkv", 1, 1), of(0, "[2014.1] UBW Prologue", ea, "EA - 00.mkv", 1, 1),
		of(1, "[2014.2] UBW", nsk, "NSK", 12, 12), of(1, "[2014.2] UBW", ea, "EA", 12, 12),
		of(2, "[2015.1] UBW 2nd Season", nsk, "NSK", 13, 13), of(2, "[2015.1] UBW 2nd Season", ea, "EA", 13, 13),
		of(3, "[2015.2] UBW 2nd Season - Sunny Day", ea, "EA", 0, 1),
	}
}

// pickModel is on a folder with these releases. read has what was read of it:
// the last names of the paths.
func pickModel(t *testing.T, rels []compare.Release) (m *Model, read *[]string) {
	t.Helper()
	m, _, _ = compareModel(t, nil, []compare.Found{{Target: "nyaa:5", Title: "[Arid] UBW", Site: "Nyaa", Seeders: 60}})
	read = new([]string)
	m.compareRead = func(_ context.Context, target string, opts compare.Options) compare.Source {
		s := compareSource(target, "[2014] UBW", 26, 25, 80, "jpn", "por")
		s.Badge = "[Anitsu]"
		switch c := opts.Choice; {
		case target != ubw:
			*read = append(*read, target)
			s.Label = "[Arid] UBW"
		case c != nil:
			s.Label, s.Release, s.Seasons, s.Targets = c.Name, c.Name, c.Seasons, c.Targets
			if strings.Contains(c.Name, "NSK") {
				s = compareSource(target, c.Name, 26, 20, 60, "jpn por", "")
				s.Badge, s.Release, s.Seasons, s.Targets = "[Anitsu]", c.Name, c.Seasons, c.Targets
			}
			var parts []string
			for _, p := range c.Targets {
				parts = append(parts, path.Base(path.Dir(p))+"/"+path.Base(p))
			}
			*read = append(*read, strings.Join(parts, " + "))
		case opts.Split && compare.Several(rels):
			return compare.Source{Target: target, Label: s.Label, Badge: s.Badge, Releases: rels}
		default:
			*read = append(*read, "all")
			s.Releases = rels
		}
		return s
	}
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: path.Dir(ubw), Files: []anitsu.FileInfo{{Name: path.Base(ubw), IsDirectory: true}}})
	return m, read
}

func TestCompareAsksWhichReleases(t *testing.T) {
	m, read := pickModel(t, ubwReleases())
	follow(m, keys(m, "F"))
	if m.modal != ModalCompare || m.compare.pick == nil || len(*read) != 0 {
		t.Fatalf("modal %d, list %+v, read %q", m.modal, m.compare.pick, *read)
	}
	// Nothing is marked, and the first long season is in focus.
	if slices.Contains(m.compare.pick.marked, true) {
		t.Fatalf("marked from the start: %v", m.compare.pick.marked)
	}
	wantOnScreen(t, m, "Choose releases", "[Anitsu] [2014] UBW", "[2014.1] UBW Prologue ○ [#AnimeNSK]", "› [2014.2] UBW ○ [#AnimeNSK]", "○ [Anitsu-EA] [BD 1080p x265 FLAC] 12 ep · 3.0 GiB",
		"[2015.1] UBW 2nd Season ○ [#AnimeNSK]", "Sunny Day ○ [Anitsu-EA] [BD 1080p x265 FLAC] 1 video · 256.0 MiB", "↵ Compare")

	follow(m, keys(m, "enter")) // all of the season in focus
	if want := []string{"[2014.2] UBW/NSK", "[2014.2] UBW/EA"}; !slices.Equal(*read, want) || m.compare.pick != nil {
		t.Fatalf("read %q", *read)
	}
	wantOnScreen(t, m, "› 1. [Anitsu] [#AnimeNSK]", "[2014.2] UBW 60/100", "e Releases (7)", "2. [Anitsu] [Anitsu-EA]", "[2014.2] UBW 80/100 (A) ★", "✓ Mux: audio from here", "✓ Mux: video from here")

	// e chooses others. What is compared is marked.
	keys(m, "e")
	wantOnScreen(t, m, "[2014.2] UBW › ● [#AnimeNSK]", "[2015.1] UBW 2nd Season ○ [#AnimeNSK]")
	keys(m, "down", "down", " ") // the whole of the second season
	wantOnScreen(t, m, "[2014.2] UBW ● [#AnimeNSK]", "› [2015.1] UBW 2nd Season ● [#AnimeNSK]")
	*read = nil
	follow(m, keys(m, "enter"))
	if want := []string{"[2014.2] UBW/NSK + [2015.1] UBW 2nd Season/NSK", "[2014.2] UBW/EA + [2015.1] UBW 2nd Season/EA"}; !slices.Equal(*read, want) {
		t.Fatalf("read %q", *read)
	}
	wantOnScreen(t, m, "2 seasons 60/100", "2 seasons 80/100")

	// A merge gets the folders of both seasons, and so does what else is done
	// with a release.
	keys(m, "enter")
	folders := func(release string) []string {
		return []string{ubw + "/[2014.2] UBW/" + release, ubw + "/[2015.1] UBW 2nd Season/" + release}
	}
	if s := &m.mux; m.modal != ModalMux || !slices.Equal(s.src[muxVideo], folders("EA")) || !slices.Equal(s.src[muxAudio], folders("NSK")) || len(s.src[muxSubs]) != 0 {
		t.Fatalf("modal %d, sources %q", m.modal, s.src)
	}
	keys(m, "esc", "s")
	if m.modal != ModalStream || !slices.Equal(m.streamTargets, folders("NSK")) {
		t.Fatalf("modal %d, %q", m.modal, m.streamTargets)
	}

	// Nothing marked is the one in focus, and what was read isn't read again.
	keys(m, "esc")
	m.modal = ModalCompare
	keys(m, "e", "a", "a")
	if slices.Contains(m.compare.pick.marked, true) {
		t.Fatalf("a marks %v", m.compare.pick.marked)
	}
	*read = nil
	follow(m, keys(m, "enter"))
	if len(*read) != 0 || len(m.compare.rows) != 1 || !slices.Equal(m.compare.rows[0].from(), []string{ubw + "/[2014.2] UBW/NSK"}) {
		t.Fatalf("read %q, %d rows", *read, len(m.compare.rows))
	}
	keys(m, "e", "a", "x", "esc")
	if len(m.compare.rows) != 1 || m.modal != ModalCompare || m.compare.pick != nil {
		t.Fatalf("Esc changed the comparison: %d rows, modal %d", len(m.compare.rows), m.modal)
	}
	keys(m, "e", "F")
	if m.modal != ModalNone || m.compare.pick != nil {
		t.Fatalf("F leaves the list at modal %d", m.modal)
	}
}

// Who left the list without choosing sees that there is a choice.
func TestCompareSeveralReleasesLater(t *testing.T) {
	m, read := pickModel(t, ubwReleases())
	follow(m, keys(m, "F"))
	keys(m, "esc")
	wantOnScreen(t, m, "1. [Anitsu] [2014] UBW", "7 releases in 4 seasons", "↵ Choose")
	keys(m, "v")
	if m.compare.role != [muxRoles]string{} || !m.statusIsErr {
		t.Fatalf("a source that has to be chosen from was picked: %q", m.compare.role)
	}
	keys(m, "enter")
	if m.compare.pick == nil {
		t.Fatal("Enter doesn't choose")
	}
	keys(m, "esc", "esc", "F") // again, with the answer known
	if m.compare.pick == nil || len(*read) != 0 {
		t.Fatalf("F again doesn't ask, read %q", *read)
	}
	keys(m, "esc", "esc")

	// With others, or once the user is somewhere else, it doesn't come up.
	m, _ = pickModel(t, ubwReleases())
	follow(m, m.openCompare([]string{ubw, "nyaa:5"}))
	if m.compare.pick != nil {
		t.Fatal("the list opened over a comparison of several")
	}
	wantOnScreen(t, m, "7 releases in 4 seasons", "2. [Anitsu] [Arid] UBW")
	m, _ = pickModel(t, ubwReleases())
	cmd := keys(m, "F")
	keys(m, "f")
	follow(m, cmd)
	if m.compare.pick != nil || !m.compare.typing {
		t.Fatal("the list opened over the search")
	}
	m, _ = pickModel(t, ubwReleases())
	cmd = keys(m, "F")
	keys(m, "esc")
	follow(m, cmd)
	if m.compare.pick != nil || m.modal != ModalNone || !strings.Contains(m.statusMsg, "Several releases") {
		t.Fatalf("closed: modal %d, %q", m.modal, m.statusMsg)
	}
}

// The releases of a single season are what one wants to compare.
func TestCompareReleasesOfOneSeason(t *testing.T) {
	rels := ubwReleases()[2:4]
	for i := range rels {
		rels[i].SeasonNo, rels[i].Season = 0, ""
	}
	m, read := pickModel(t, rels)
	cmd := keys(m, "F")
	m.compare.cur = 1 // on the search
	follow(m, cmd)
	if want := []string{"[2014.2] UBW/NSK", "[2014.2] UBW/EA"}; !slices.Equal(*read, want) || m.compare.pick != nil || len(m.compare.rows) != 2 {
		t.Fatalf("read %q, %d rows", *read, len(m.compare.rows))
	}
	if m.compare.cur != 2 {
		t.Errorf("the cursor went from the search to %d", m.compare.cur)
	}
	keys(m, "g", "e")
	wantOnScreen(t, m, "Mark the releases to compare. › ● [#AnimeNSK]")
	keys(m, "esc", "x", "x")
	if len(m.compare.rows) != 0 {
		t.Fatalf("%d rows left", len(m.compare.rows))
	}

	// One release is read as before, and its seasons can be told apart.
	one := []compare.Release{ubwReleases()[2], ubwReleases()[4]}
	one[0].SeasonNo, one[1].SeasonNo = 0, 1
	m, read = pickModel(t, one)
	follow(m, keys(m, "F"))
	if !slices.Equal(*read, []string{"all"}) || m.compare.pick != nil {
		t.Fatalf("read %q", *read)
	}
	m.compare.want = 12
	asked := m.compare.wantSeq
	keys(m, "e", "down", "down", " ") // not the second season
	follow(m, keys(m, "enter"))
	if !slices.Equal(*read, []string{"all", "[2014.2] UBW/NSK"}) {
		t.Fatalf("read %q", *read)
	}
	if m.compare.want != 0 { // the 12 were those of the folder
		t.Errorf("%d episodes expected", m.compare.want)
	}
	m.Update(msgCompareWant{seq: m.compare.seq, wantSeq: asked, episodes: 26})
	if m.compare.want != 0 {
		t.Error("a late answer about another season counts")
	}
	keys(m, "e", "a", "enter") // all of it again
	if r := m.compare.rows; len(r) != 1 || !slices.Equal(r[0].from(), []string{ubw}) || !r[0].src.OK() {
		t.Fatalf("%+v", r)
	}
}

func TestChooseReleasesByTouch(t *testing.T) {
	m, read := pickModel(t, ubwReleases())
	follow(m, keys(m, "F"))
	y := rowOf(t, m, "[2015.1]")
	tap(m, 10, y)
	if m.compare.pick.cur != 6 || m.compare.cur != 0 || slices.Contains(m.compare.pick.marked[4:], true) {
		t.Fatalf("a tap went to %d, and %d under it, and marked %v", m.compare.pick.cur, m.compare.cur, m.compare.pick.marked)
	}
	tap(m, 10, y) // the second one marks the season
	follow(m, keys(m, "enter"))
	if want := []string{"[2015.1] UBW 2nd Season/NSK", "[2015.1] UBW 2nd Season/EA"}; !slices.Equal(*read, want) {
		t.Fatalf("read %q", *read)
	}
}

// Many releases of a single season are asked about too, with none marked.
func TestCompareManyReleasesOfOneSeason(t *testing.T) {
	var rels []compare.Release
	for _, g := range []string{"A", "B", "C", "D", "E", "F", "G"} {
		rels = append(rels, compare.Release{Name: "[" + g + "] [BD]", Targets: []string{ubw + "/UBW/" + g}, Episodes: 12, Videos: 12, Size: 3 << 30})
	}
	m, read := pickModel(t, rels)
	follow(m, keys(m, "F"))
	if m.compare.pick == nil || slices.Contains(m.compare.pick.marked, true) {
		t.Fatalf("list %+v", m.compare.pick)
	}
	wantOnScreen(t, m, "Mark the releases to compare. › ○ [A] [BD]", "○ [B] [BD]")
	keys(m, "down", " ", "down", "down", " ")
	follow(m, keys(m, "enter"))
	if want := []string{"UBW/B", "UBW/D"}; !slices.Equal(*read, want) {
		t.Fatalf("read %q", *read)
	}
}
