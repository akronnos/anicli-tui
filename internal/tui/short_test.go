package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

func TestAlikeStarts(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string // what is left of each
	}{
		{[]string{"[G] Show - 09 [BD].mkv", "[G] Show - 10 [BD].mkv", "[G] Show - 11 [BD].mkv"}, "09 [BD].mkv|10 [BD].mkv|11 [BD].mkv"},
		{[]string{"[G] Show S01E05.mkv", "[G] Show S01E06.mkv"}, "S01E05.mkv|S01E06.mkv"},
		// Subtitles of the same episode, a picture and an extra beside them.
		{[]string{"Show - 01.mkv", "Show - 01.ass", "Show - 02.mkv", "Show - 02.ass", "cover.jpg", "Show - NCOP.mkv"}, "01.mkv|01.ass|02.mkv|02.ass|cover.jpg|NCOP.mkv"},
		{[]string{"Show - 01.mkv", "Show - 01.ass"}, "01.mkv|01.ass"},
		{[]string{"Show A - 01", "Show A - 02", "Show B"}, "01|02|B"},
		{[]string{"Show [BD]", "Show [BD] Extras"}, "BD]|BD] Extras"}, // something is left
		{[]string{"Show", "Show 2nd Season"}, "Show|Show 2nd Season"},
		{[]string{"[2007.04.25] Vol 1", "[2007.04.28] Vol 2"}, "[2007.04.25] Vol 1|[2007.04.28] Vol 2"},
		{[]string{"魔法使いの夜第01話.mkv", "魔法使いの夜第02話.mkv"}, "01話.mkv|02話.mkv"},
		{[]string{"1-01 A.mp3", "1-02 B.mp3"}, "1-01 A.mp3|1-02 B.mp3"}, // too little to leave out
		{[]string{"Alone in its folder.mkv"}, "Alone in its folder.mkv"},
		{[]string{"Show - 01.mkv", "Show - 01.mkv"}, "Show - 01.mkv|Show - 01.mkv"}, // from two folders
		// Two seasons in a folder each have their own.
		{[]string{"Show A - 01", "Show A - 02", "Show A - 03", "Other - 01", "Other - 02", "Other - 03"}, "01|02|03|01|02|03"},
	} {
		alike := alikeStarts(c.names)
		var got []string
		for _, n := range c.names {
			got = append(got, string([]rune(n)[alike[n].start:]))
		}
		if strings.Join(got, "|") != c.want {
			t.Errorf("%q: %q, want %q", c.names, got, c.want)
		}
	}
}

func TestShortName(t *testing.T) {
	const ep = "[G] Classroom 2nd Season - 06 [BD 1080p x265].mkv" // 27 runes in common
	for _, c := range []struct {
		p     string
		start int
		w     int
		want  string
	}{
		{ep, 27, 60, ep},
		{ep, 27, 20, "…06 [BD 1080p x265]…"},
		{ep, 0, 20, "[G] Classroom 2nd S…"},
		{"COTE/S2/" + ep, 27, 20, "…om 2nd Season - 06…"},
		{ep, 27, 30, "[G] Classroom 2nd Season - 06…"}, // no other begins like this
		{"COTE/S2/" + ep, 27, 30, "[G] Classroom 2nd Season - 06…"},
		{"COTE/S2/[G] Classroom 2nd Season - 06.mkv", 27, 20, "…2nd Season - 06.mkv"},
		{"COTE/S2/" + ep, 0, 20, "[G] Classroom 2nd S…"},
		{"A/OST/Album/05 - Song.flac", 0, 20, "…lbum/05 - Song.flac"},
		{"A/OST/Album/05 - Song.flac", 5, 14, "05 - Song.flac"},
		{"A/Um show - Encerramento.mkv", 10, 12, "…Encerramen…"},
	} {
		got := shortName(c.p, alike{c.start, c.start + 1}, c.w)
		if ansi.StringWidth(got) > c.w {
			t.Errorf("%q is wider than %d", got, c.w)
		}
		if got != c.want {
			t.Errorf("shortName(%q, %d, %d) = %q, want %q", c.p, c.start, c.w, got, c.want)
		}
	}
	for _, c := range []struct {
		p     string
		start int
		w     int
		want  string
	}{
		{"OST/", 0, 30, "OST/ (12·3 GiB)"},
		{"A/B/C/Album um/", 0, 24, "…/C/Album um/ (12·3 GiB)"},
		{"A/Album de nome longo/", 0, 24, "Album de nome longo/ (1…"},
		{"[G] Show 2nd Season [BD 1080p]/", 9, 24, "…2nd Season [BD 1080p]/"},
	} {
		if got := shortFolder(c.p, " (12·3 GiB)", alike{c.start, c.start + 15}, c.w); got != c.want {
			t.Errorf("shortFolder(%q, %d, %d) = %q, want %q", c.p, c.start, c.w, got, c.want)
		}
	}
}

// Only what would look like another loses its beginning.
func TestAlikeSame(t *testing.T) {
	got := alikeStarts([]string{"[2007] Clannad", "[2008] Clannad After Story", "[2008] Clannad OVA", "魔法使い A", "魔法使い B", "魔法使い"})
	for name, want := range map[string]int{"[2007] Clannad": 4, "[2008] Clannad After Story": 15, "[2008] Clannad OVA": 15, "魔法使い A": 9, "魔法使い B": 9, "魔法使い": 8} {
		if got[name].same != want {
			t.Errorf("%q begins like another for %d columns, want %d", name, got[name].same, want)
		}
	}
	if got := alikeStarts([]string{"夜あ", "夜い"})["夜い"].same; got != 2 { // two letters that share some of their bytes
		t.Errorf("Japanese letters are alike for %d columns", got)
	}
	if got := shortName("[2008] Clannad OVA", got["[2008] Clannad OVA"], 17); got != "[2008] Clannad O…" {
		t.Errorf("shortened to %q", got)
	}
	if got := shortName("[2008] Clannad OVA", got["[2008] Clannad OVA"], 16); got != "…OVA" {
		t.Errorf("shortened to %q", got)
	}
}

// On a phone, the files of a season can be told apart without going through all
// of them, in their folder and among what a filter finds in any.
func TestContentsTellFilesApart(t *testing.T) {
	idx := &archive.ArchiveIndex{Target: "g:C/Show.tar.enc"}
	for _, s := range []string{"1st", "2nd"} {
		for i := range 12 {
			idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Size: 1 << 30,
				Path: fmt.Sprintf("Show/%s Season/[Grupo] Um anime de nome longo %s Season - %02d [BD 1080p x265 AAC].mkv", s, s, i+1)})
		}
	}
	m := muxTestModel(t, 42, 37)
	m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, "Show", idx.Target, idx, "Show/2nd Season"
	rows := func(n int) []string {
		t.Helper()
		view := ansi.Strip(m.View())
		assertFits(t, view, 42, 37, "contents")
		var out []string
		for _, l := range strings.Split(view, "\n") {
			if _, l, ok := strings.Cut(l, "  ○ "); ok {
				out = append(out, strings.Trim(l, " │▌"))
			}
		}
		if slices.Sort(out); len(out) != n || len(slices.Compact(slices.Clone(out))) != n {
			t.Errorf("not %d rows that differ:\n%s", n, view)
		}
		return out
	}
	m.rebuildPeekRows()
	if got := rows(11); !strings.HasPrefix(got[0], "…02 [BD") {
		t.Errorf("first of the list: %q", got[0])
	}
	folder := func(want bool) {
		t.Helper()
		if view := ansi.Strip(m.View()); strings.Contains(view, "◂ /Show/2nd Season") != want {
			t.Errorf("the folder is on screen: %v, want %v\n%s", !want, want, view)
		}
	}
	folder(true)
	m.peekFilter = "- 0" // 9 of each season, one of them in focus
	m.rebuildPeekRows()
	folder(false) // they are of any
	if got := rows(17); !strings.Contains(strings.Join(got, "|"), "2nd Season - 07… · 1") {
		t.Errorf("found: %q", got)
	}
	m.peekFilter = "- 07" // nothing beside it was found
	m.rebuildPeekRows()
	rows(1)
}

func TestAlikePaths(t *testing.T) {
	got := alikePaths([]string{"S1/Show - 01.mkv", "", "S1/Show - 02.mkv", "", "S2/Show - 01.mkv", "", ""})
	for i, want := range []int{7, 0, 7, 0, 0, 0, 0} { // S2 has nothing beside it
		if got[i].start != want {
			t.Errorf("file %d: %d in common, want %d", i, got[i].start, want)
		}
	}
	if got := alikePaths([]string{"Show - 01.mkv", "Show - 02.mkv", "", "", "", "", ""}); got[1].start != 7 {
		t.Errorf("what isn't a file counts as one: %v", got)
	}
}

func TestFolderOfTarget(t *testing.T) {
	for raw, want := range map[string]string{
		"Animes/Letra A/Ano/01.mkv":            "Animes/Letra A/Ano",
		"Animes/Letra A/Ano/":                  "Animes/Letra A",
		paths.FormatDirTarget("Ano/Extras"):    "Nova pasta -> Ano/Extras",
		"Animes":                               "",
		"Animes/Ano/01.mkv => X/Y":             "Animes/Ano",
		paths.FormatLocalTarget("/home/x/Ano"): "/home/x",
		paths.FormatLocalTarget("/Ano"):        "/",
		paths.FormatRemotePartialTarget("gdrive:A/Ano.tar.enc", "Ano/S1/01.mkv"): "Ano.tar.enc › Ano/S1",
		paths.FormatRemotePartialTarget("gdrive:A/Ano.tar.enc", "Ano"):           "Ano.tar.enc",
		paths.FormatRemotePartialTarget("gdrive:A/Ano.tar.enc", ""):              "gdrive:A",
		paths.FormatRemotePartialTarget("gdrive:Ano.tar.enc", ""):                "gdrive:",
		"nyaa:https://nyaa.si/view/12":                                           "https://nyaa.si/view/12",
		paths.FormatNyaaTarget("https://nyaa.si/view/12", "S1/01.mkv"):           "12 › S1",
	} {
		if got := folderOfTarget(raw); got != want {
			t.Errorf("%q is in %q, want %q", raw, got, want)
		}
	}
}

// Under each name of the selection is the folder it is in, not its end again.
func TestSelectionTellsFolders(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	const cont = "gdrive:Animes/Clannad.tar.enc"
	for _, p := range []string{
		"Clannad/[2008] After Story/[Grupo] Clannad After Story [BD 1080p HEVC FLAC]/[Grupo] Clannad After Story - 01 [BD 1080p HEVC FLAC] [8D0E04A1].mkv",
		"Clannad/[2008] After Story/[Grupo] Clannad After Story [BD 1080p HEVC FLAC]/[Grupo] Clannad After Story - 02 [BD 1080p HEVC FLAC] [8D0E04A2].mkv",
		"Clannad/OST/Album de nome longo que não cabe/CD 02/01 - Uma.mp3",
	} {
		m.selected[paths.FormatRemotePartialTarget(cont, p)] = true
	}
	m.openSelectionModal()
	view := func(cur int) string {
		m.selCur = cur
		v := ansi.Strip(m.View())
		assertFits(t, v, 42, 37, "selection")
		return v
	}
	last := view(2)
	if n := strings.Count(last, "[Grupo] Clannad After Story [BD…"); n != 2 || strings.Contains(last, "8D0E04A") {
		t.Errorf("the folder of the episodes is there %d times, or the end of their names:\n%s", n, last)
	}
	first := view(0)
	if !strings.Contains(first, "que não cabe/CD 02 ") || strings.Count(first, "8D0E04A1") != 1 {
		t.Errorf("no folder under a song, or a name twice:\n%s", first)
	}
	if flat := strings.Join(strings.Fields(strings.NewReplacer("│", "", "┃", "", "▌", "").Replace(first)), " "); !strings.Contains(flat, "…/[Grupo] Clannad After Story [BD 1080p HEVC FLAC] 2.") {
		t.Errorf("the folder of the row in focus isn't whole:\n%s", first)
	}
}

// The windows of P and of what is to be downloaded tell files apart too.
func TestListsTellFilesApart(t *testing.T) {
	const dir = "Animes/Letra A/Ano"
	files := make(map[string][]byte)
	for _, s := range []string{"1st", "2nd"} {
		for i := range 5 {
			files[fmt.Sprintf("%s/%s Season/[Grupo] Um anime de nome longo %s Season - %02d [BD 1080p x265 AAC].mkv", dir, s, s, i+1)] = []byte("x")
		}
	}
	m := muxTestModel(t, 42, 37)
	m.client = anitsutest.Serve(t, files).Client
	m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
	check := func(window string, want ...string) {
		t.Helper()
		view := ansi.Strip(m.View())
		assertFits(t, view, 42, 37, window)
		for _, w := range want {
			if strings.Count(view, w) != 1 {
				t.Errorf("%s: %q isn't there once:\n%s", window, w, view)
			}
		}
	}

	second := dir + "/2nd Season"
	m.Update(readyFrom(t, m.startPlay(playRequest{targets: []string{second}})))
	if m.play.sess == nil {
		t.Fatalf("no session: %s", m.play.err)
	}
	m.modal = ModalPlay
	check("a season", "2 …02 [BD", "5 …05 [BD")
	m.play.sess.Close()
	m.Update(readyFrom(t, m.startPlay(playRequest{targets: []string{dir}})))
	if m.play.sess == nil {
		t.Fatalf("no session: %s", m.play.err)
	}
	t.Cleanup(m.play.sess.Close)
	m.modal = ModalPlay
	check("two seasons", "1st Season - 02…", "2nd Season - 02…")

	m.selected["Animes/Letra B/Outro [BD 1080p x265 AAC DUAL].mkv"] = true
	for i := 7; i < 10; i++ { // these are only alike in what the number and the source leave
		m.selected[fmt.Sprintf("Animes/Letra C/Nome de poucas colunas - %02d [BD 1080p x265].mkv", i)] = true
	}
	for p := range files {
		if strings.HasPrefix(p, second) {
			m.selected[p] = true
		}
	}
	m.openSelectionModal()
	check("selection", "[Anitsu] …02 [BD", "[Anitsu] …05 [BD", "[Anitsu] Outro [BD", "[Anitsu] …08 [BD")
	m.openLayoutEditorFrom(ModalNone, m.selectedList())
	check("layout", "[Anitsu] …02 [BD", "[Anitsu] …05 [BD", "[Anitsu] Outro [BD", "[Anitsu] …08 [BD")
}
