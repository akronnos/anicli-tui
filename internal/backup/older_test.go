package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// indexOf is a container with files.
func indexOf(files ...[]File) *archive.ArchiveIndex {
	idx := &archive.ArchiveIndex{Name: "Show.tar.enc", Target: "gdrive:Animes/Show.tar.enc"}
	for _, f := range slices.Concat(files...) {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: f.Path, Size: f.Size})
	}
	return idx
}

func TestOlder(t *testing.T) {
	const (
		higu = "Higurashi no Naku Koro Ni/"
		s1   = higu + "Higurashi no Naku Koro ni [Blue] [DVD 480p]/[Blue] Higurashi no Naku Koro ni - %02d [DVD 480p][ABCDEF01].mkv"
		nc   = higu + "Higurashi no Naku Koro ni [Blue] [DVD 480p]/NC/[Blue] Higurashi no Naku Koro ni - NCOP%d.mkv"
		s2   = higu + "[2007.2] Higurashi no Naku Koro ni Kai [Green] [DVD 480p]/Higurashi no Naku Koro ni Kai - %02d [DVD].mkv"
		me1  = higu + "Higurashi no Naku Koro ni [BD 1080p] [Me]/[Me] Higurashi no Naku Koro ni - S01E%02d [BD 1080p][CRC32].mkv"
		note = "Death Note + OVA [Red] [BD 1080p]/Death Note - %02d [BD 1080p x265][Red].mkv"
		dots = "Death Note/Death.Note.S01.1080p.BluRay.Opus2.0.x265-Me/Death.Note.S01E%02d.1080p.BluRay.Opus2.0.x265-Me.mkv"
		ova  = "Death Note/Death.Note.S00E01.1080p.BluRay.Opus2.0.x265-Me.mkv"
		me2  = higu + "Higurashi no Naku Koro ni Kai [BD 1080p] [Me]/[Me] Higurashi no Naku Koro ni Kai - %02d [BD 1080p].mkv"
	)
	both := indexOf(episodes(s1, 1, 26), episodes(nc, 1, 2), episodes(s2, 27, 50), []File{{Path: higu + "cover.jpg", Size: 1}, {Path: higu + "OST/01.flac", Size: 1}, {Path: strings.ReplaceAll(fmt.Sprintf(s1, 7), ".mkv", ".ass"), Size: 1}})
	film := []File{{Path: "Weathering with You (2019) [Green][WEB 720p]/Weathering with You.mkv", Size: 5}, {Path: "Weathering with You (2019) [Green][WEB 720p]/Trailer.mkv", Size: 1}}
	shorts := indexOf(episodes(s1, 1, 26), episodes(higu+"Higurashi no Naku Koro ni [Blue] [DVD 480p]/[Blue] Higurashi no Naku Koro ni - Kitchen Talk - %02d.mkv", 1, 6))
	for name, c := range map[string]struct {
		in   *archive.ArchiveIndex
		made []File
		want []File // the one of each; "" for none
	}{
		"a season":                    {both, episodes(me1, 1, 26), episodes(s1, 1, 26)},
		"an episode":                  {both, episodes(me1, 7, 7), episodes(s1, 7, 7)},
		"numbered on there":           {both, episodes(me2, 1, 24), episodes(s2, 27, 50)},
		"some, numbered on there":     {both, episodes(me2, 3, 4), episodes(s2, 29, 30)},
		"numbered on in both":         {both, episodes(me2, 27, 28), episodes(s2, 27, 28)},
		"numbered on, only here":      {indexOf(episodes(me2, 1, 24)), episodes(s2, 27, 50), episodes(me2, 1, 24)},
		"a season that isn't there":   {indexOf(episodes(s1, 1, 26)), episodes(me2, 1, 24), nil},
		"an episode that isn't there": {indexOf(episodes(s1, 1, 5)), episodes(me1, 6, 6), nil},
		"openings":                    {both, []File{{Path: higu + "Higurashi no Naku Koro ni [BD 1080p] [Me]/NC/[Me] Higurashi no Naku Koro ni - NCOP1.mkv", Size: 0}}, nil},
		"a film":                      {indexOf(film), []File{{Path: "Tenki no Ko/[Me] Tenki no Ko [BD 1080p].mkv", Size: 0}}, film[:1]},
		"beside shorts":               {shorts, episodes(me1, 1, 26), episodes(s1, 1, 26)},
		"another anime":               {indexOf(film, episodes(s1, 1, 26)), episodes("Death Note/[Me] Death Note - %02d.mkv", 1, 13), nil},
		"dots for spaces":             {indexOf(episodes(note, 1, 37)), episodes(dots, 1, 37), episodes(note, 1, 37)},
		"dots for spaces, there":      {indexOf(episodes(dots, 1, 37)), episodes(note, 3, 4), episodes(dots, 3, 4)},
		"an OVA with dots":            {indexOf(episodes(note, 1, 37)), []File{{Path: ova, Size: 0}}, nil},
		"nothing there":               {indexOf(), episodes(me1, 1, 2), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			seasonstest.Serve(t, &seasons.APIURL)
			made := make([]string, len(c.made))
			for i, f := range c.made {
				made[i] = f.Path
			}
			old, warning := OlderAmong(anime())(t.Context(), c.in, made)
			if warning != "" || len(old) != len(made) {
				t.Fatalf("%d answers for %d, and %q", len(old), len(made), warning)
			}
			for i, es := range old {
				var got, want []string
				for _, e := range es {
					got = append(got, fmt.Sprint(e.Path, " ", e.Size))
				}
				if len(c.want) > 0 {
					want = []string{fmt.Sprint(c.want[i].Path, " ", c.want[i].Size)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s takes the place of %q, not of %q", made[i], got, want)
				}
			}
		})
	}

	// Two versions of a season give way together, and an answer that doesn't
	// come is told.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	two := indexOf(episodes(s1, 1, 2), episodes(higu+"Higurashi no Naku Koro ni [Red]/[Red] Higurashi no Naku Koro ni - %02d.mkv", 1, 2))
	made := []string{fmt.Sprintf(me1, 2)}
	if old, _ := Older(t.Context(), two, made, anime()); len(old[0]) != 2 {
		t.Errorf("of two versions, %v", old[0])
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasons.APIURL = "http://127.0.0.1:1"
	if old, warning := Older(t.Context(), both, []string{fmt.Sprintf(me2, 1)}, anime()); len(old[0]) > 0 || !strings.HasPrefix(warning, "AniList didn't answer") {
		t.Errorf("without AniList: %v, %q", old[0], warning)
	}
}

func TestSameEpisodes(t *testing.T) {
	files := func(names ...string) (out []File) {
		for _, n := range names {
			out = append(out, File{Path: "Show/" + n + ".mkv"})
		}
		return out
	}
	for name, c := range map[string]struct {
		a, b []File
		want int
		is   string
	}{
		"the same numbers":                      {files("Show - 01", "Show - 02"), files("Show - 02", "Show - 01"), 12, "[[1] [0]]"},
		"v2":                                    {files("Show - 01v2"), files("Show - 01"), 12, "[[0]]"},
		"halves":                                {files("Show - 06.5"), files("Show - 06", "Show - 06.5"), 12, "[[1]]"},
		"another title":                         {files("Show - 01", "Show - 02"), files("A Show - 01", "A Show - 02"), 0, "[[0] [1]]"},
		"shorts for shorts":                     {files("Show - 01", "Show - Daze - 01", "Show - 02"), files("Show - Daze - 01", "Show - 01", "Show - 02"), 12, "[[1] [0] [2]]"},
		"no shorts there":                       {files("Show - 01", "Show - Daze - 01", "Show - 02"), files("Show - 01", "Show - 02"), 12, "[[0] [] [1]]"},
		"the film, whatever it is called":       {files("Show the Movie"), files("Gekijouban"), 1, "[[0]]"},
		"films by name":                         {files("Show Movie A", "Show Movie B"), files("Show Movie B"), 0, "[[] [0]]"},
		"without numbers, written another way":  {files("Show - Rainy Day", "Show - Sunny Day!"), files("Show - Sunny Day", "Show - 01", "Show - 02"), 0, "[[] [0]]"},
		"13 of a season of 24, or its first":    {files("Show - 13"), episodes("Show/Show - %02d.mkv", 13, 36), 24, "[[]]"},
		"2 of a season that goes on there":      {files("Show - 02"), episodes("Show/Show - %02d.mkv", 13, 36), 24, "[[1]]"},
		"14 of a season that goes on":           {files("Show - 14"), episodes("Show/Show - %02d.mkv", 1, 12), 12, "[[]]"},
		"some that go on, in both":              {files("Show - 14"), files("Show - 13", "Show - 14"), 12, "[[1]]"},
		"30 of a season that goes on there":     {files("Show - 30"), episodes("Show/Show - %02d.mkv", 13, 36), 24, "[[17]]"},
		"13 and 30 of it":                       {files("Show - 13", "Show - 30"), episodes("Show/Show - %02d.mkv", 13, 36), 24, "[[0] [17]]"},
		"2 and 30, which can't be":              {files("Show - 02", "Show - 30"), episodes("Show/Show - %02d.mkv", 13, 36), 24, "[[] []]"},
		"nobody knows how long it is":           {files("Show - 01"), episodes("Show/Show - %02d.mkv", 13, 24), 0, "[[]]"},
		"a season with a gap doesn't tell that": {files("Show - 01"), slices.Concat(episodes("Show/Show - %02d.mkv", 13, 18), episodes("Show/Show - %02d.mkv", 20, 25)), 12, "[[]]"},
	} {
		if got := fmt.Sprint(sameEpisodes(c.a, c.b, c.want)); got != c.is {
			t.Errorf("%s: %s, not %s", name, got, c.is)
		}
	}
}
