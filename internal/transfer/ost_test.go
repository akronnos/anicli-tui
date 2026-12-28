package transfer

import (
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
)

// Albums have dates in their names, which may be those of a season. Their songs
// aren't put together in it for that, as "86 Eighty-Six" once had them.
func TestAlbumsOfASeasonStayApart(t *testing.T) {
	const (
		show = "Animes/0-9/86 Eighty-Six"
		ost  = "OSTs/Animes/0-9/86 Eighty Six/"
		op   = "2021.06.02 - 86 Eighty Six OP1 - 00-03-29 (AICL-4066) TVA"
		all  = "2021.07.07 - 86 Eighty Six Original Soundtrack (SVWC-70532) TVA"
	)
	year := int64(2021)
	for name, c := range map[string]struct {
		seasons []string // the folders with the episodes that go
		others  []string // the others that the cloud has
		songs   []string // in that of the OST
		want    []string // in that of the anime
	}{
		"dated albums": {[]string{"[Anitsu] 86 Eighty Six S01 [BD]"}, []string{"[Other] 86 Eighty Six S01 [WEB]", "Extras"},
			[]string{op + "/01 - A.flac", op + "/folder.jpg", op + "/MP3/Versão 02/01 - A.mp3", all + "/folder.jpg", all + "/CD 01/01 - B.flac", all + "/CD 02/MP3/01 - C.mp3"},
			[]string{"OST/*"}},
		"one dated album": {[]string{"[Anitsu] 86 Eighty Six S01 [BD]"}, nil,
			[]string{op + "/01 - A.flac", op + "/MP3/01 - A.mp3"},
			[]string{"OST/*"}},
		"one season of two": {[]string{"[Anitsu] 86 Eighty Six S01 [BD]"}, []string{"[Anitsu] 86 Eighty Six S02 [BD]"},
			[]string{op + "/01 - A.flac", all + "/CD 01/01 - B.flac"},
			[]string{"[Anitsu] 86 Eighty Six S01 [BD]/OST/*"}},
		"folders of seasons": {[]string{"Season 1", "Season 2"}, nil,
			[]string{"Season 1/One/01.flac", "Season 1/Two/02.flac", "Season 2/03.flac"},
			[]string{"Season 1/OST/One/01.flac", "Season 1/OST/Two/02.flac", "Season 2/OST/03.flac"}},
		"two folders of one season": {[]string{"Season 1", "Season 2"}, nil,
			[]string{"Season 1 Openings/01.flac", "Season 1 Endings/02.flac", "Season 2/03.flac"},
			[]string{"Season 1/OST/Season 1 Openings/01.flac", "Season 1/OST/Season 1 Endings/02.flac", "Season 2/OST/03.flac"}},
		"dated albums that name their season": {[]string{"Season 1", "Season 2"}, nil,
			[]string{"2020.07.08 - 86 2nd Season OP1/01.flac", "Season 1/02.flac"},
			[]string{"Season 2/OST/2020.07.08 - 86 2nd Season OP1/01.flac", "Season 1/OST/02.flac"}},
		"one folder for each season": {[]string{"Season 1", "Season 2"}, nil,
			[]string{"Season 1 OST/01.flac", "Season 2 Singles/02.flac"},
			[]string{"Season 1/OST/01.flac", "Season 2/OST/02.flac"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			cloud := map[string][]byte{}
			for _, s := range c.songs {
				cloud[ost+s] = []byte(s)
			}
			var episodes []anitsu.RemoteFile
			for _, s := range c.seasons {
				episodes = append(episodes, anitsu.RemoteFile{RemotePath: show + "/" + s + "/86 - 01.mkv", Size: 7})
			}
			for _, s := range append(c.others, c.seasons...) {
				cloud[show+"/"+s+"/86 - 01.mkv"] = []byte("episode")
			}
			plan := BuildPlanWithExtras(t.Context(), episodes, PlanExtrasOptions{
				Client:     anitsutest.Serve(t, cloud).Client,
				Catalog:    []catalog.Entry{{ID: 1, Name: "86 Eighty-Six", Path: "Animes/0-9", Title: "86 Eighty-Six", Year: &year}},
				IncludeOST: true,
			})
			var got, want []string
			for _, it := range plan.Items {
				if strings.HasPrefix(it.RemotePath, "OSTs/") {
					got = append(got, strings.TrimPrefix(it.RelPath, "86 Eighty-Six/"))
				}
			}
			for _, w := range c.want {
				if place, ok := strings.CutSuffix(w, "*"); ok {
					for _, s := range c.songs {
						want = append(want, place+s)
					}
				} else {
					want = append(want, w)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("the songs go to\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
