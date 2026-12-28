package catalog

import "testing"

func TestLengthOf(t *testing.T) {
	for _, c := range []struct {
		what  string
		files []string
		want  length
	}{
		{"nothing known", nil, anyLength},
		{"no videos", []string{"Show/01.ass", "Show/02.ass"}, anyLength},
		{"titles after the number", []string{"Show - 00 - Prologue [8E7D2A91].mkv", "Show - 01 - A Winter Day.mkv"}, several},
		{"S01E01", []string{"Show.S01E01.1080p.BluRay.x265.mkv", "Show.S01E02.1080p.BluRay.x265.mkv"}, several},
		{"nothing but numbers", []string{"Show/01.mkv", "Show/02.mkv"}, several},
		{"in brackets", []string{"[G][Show][01][1080p].mp4", "[G][Show][02][1080p].mp4"}, several},
		{"a number in the title", []string{"Show 2 - 05 [1080p].mkv", "Show 2 - 06 [1080p].mkv"}, several},
		{"versions of one episode", []string{"Show - 05 [1080p].mkv", "Show - 05v2 [1080p].mkv"}, anyLength},
		{"one episode", []string{"Show - 05 [1080p].mkv"}, anyLength},
		{"a film", []string{"[G] The Film (2010) [BD 1080p 5.1].mkv"}, single},
		{"a film with numbers in its tags", []string{"[G] The Film [AAC 2 0].mkv"}, single},
		{"a film with dots", []string{"The.Film.2010.1080p.BluRay.DTS.5.1.x264.mkv"}, single},
		{"a film, and what comes with it", []string{"Film/Film.mkv", "Film/Extras/Interview 1.mkv", "Film/Extras/Interview 2.mkv", "Film/Trailer 01.mkv", "Film/Trailer 02.mkv", "Film/[G] Film - NCOP1.mkv", "Film/[G] Film - Menu 03.mkv"}, single},
	} {
		if got := lengthOf(c.files); got != c.want {
			t.Errorf("%s: %d, want %d", c.what, got, c.want)
		}
	}
}

func TestMatchAFilmAndASeriesOfOneTitle(t *testing.T) {
	n := func(n int64) *int64 { return &n }
	const ubw = "Fate/stay night: Unlimited Blade Works"
	entries := []Entry{
		{Name: "[2010] UBW Movie", Title: ubw, AltTitles: []string{"Fate/stay night UBW", "Fate/stay night Movie: UBW"}, Type: "Movie", Episodes: n(1), Fame: 1162, Image: "i"},
		{Name: "[2014] UBW", Title: "Fate/stay night [Unlimited Blade Works]", Type: "TV", Episodes: n(12), Fame: 142, Image: "i"},
		{Name: "Colorful (Filme)", Title: "Colorful", Type: "Movie", Episodes: n(1), Fame: 1305, Image: "i"},
		{Name: "Colorful TV", Title: "Colorful", Type: "TV", Fame: 4652, Image: "i"}, // on air: nobody knows how many
		{Name: "Hunter x Hunter", Title: "Hunter x Hunter", Type: "TV", Episodes: n(62), Fame: 378, Image: "i"},
		{Name: "Hunter x Hunter 2011", Title: "Hunter x Hunter", Type: "TV", Episodes: n(148), Fame: 8, Image: "i"},
		{Name: "Look Back", Title: "Look Back", AltTitles: []string{"Rukku Bakku"}, Type: "Movie", Episodes: n(1), Fame: 1143, Image: "i"},
		{Name: "Look Back [BD]", Path: "worldsub:/0:", Title: "Look Back", Image: "i"},
		{Name: "Pupa", Title: "Pupa", Type: "TV", Episodes: n(12), Fame: 0, Image: "i"},
		{Name: "Pupa (Movie)", Title: "Pupa", Type: "Movie", Fame: 14117, Image: "i"},
		{Name: "Odd", Title: "Odd", Type: "TV", Episodes: n(12), Fame: 9, Image: "i"},
		{Name: "Odd 2", Title: "Odd", Type: "OVA", Fame: 1, Image: "i"},
		{Name: "Kin (Movie)", Title: "Kin", Type: "Movie", Episodes: n(1), Fame: 5, Image: "i"},
		{Name: "Kin", Title: "Kin", Type: "TV", Episodes: n(12), Image: "i"}, // nobody knows how famous
		{Name: "Lone Film", Title: "Lone Film", Type: "Movie", Episodes: n(1), Fame: 50, Image: "i"},
		{Name: "Genma", Title: "Harmagedon", AltTitles: []string{"Genma Wars"}, Type: "Movie", Episodes: n(1), Fame: 50, Image: "i"},
		{Name: "Genma Shinwa", Title: "Genma Wars", Type: "TV", Episodes: n(13), Fame: 60, Image: "i"},
		{Name: "Cloud [BD]", Path: "worldsub:/0:", Title: "Cloud", AltTitles: []string{"Look Back"}, Image: "i"},
		{Name: "Bare", Title: "Bare", Type: "TV", Episodes: n(12), Fame: 9},
		{Name: "Bare 2", Title: "Bare", Type: "TV", Episodes: n(12), Fame: 10, Image: "i"},
	}
	episodes, film := []string{"X/X - 01.mkv", "X/X - 02.mkv"}, []string{"X/X.mkv"}
	for _, c := range []struct {
		title string
		files []string
		want  string
	}{
		{ubw, episodes, "[2014] UBW"},
		{ubw, film, "[2010] UBW Movie"},
		{ubw, nil, "[2014] UBW"}, // the one that more people know
		{"[2010] UBW Movie", episodes, "[2010] UBW Movie"},
		{"Fate Stay Night UBW", episodes, "[2014] UBW"}, // by a title that only the film has
		{"Fate Stay Night UBW", film, "[2010] UBW Movie"},
		{"Fate Stay Night UBW", nil, "[2010] UBW Movie"},
		{"Fate Stay Night Movie - UBW", episodes, "[2010] UBW Movie"}, // in parts
		{"Lone Film", episodes, "Lone Film"},
		{"Odd", nil, "Odd"},
		{"Kin", nil, "Kin (Movie)"},
		{"Colorful", episodes, "Colorful TV"},
		{"Colorful", film, "Colorful (Filme)"},
		{"Colorful", nil, "Colorful (Filme)"},
		{"Hunter x Hunter", nil, "Hunter x Hunter"}, // the folder of that name, whatever is more famous
		{"Hunter x Hunter", episodes, "Hunter x Hunter"},
		{"Look Back", episodes, "Look Back"}, // World Cloud doesn't tell how long its is
		{"Rukku Bakku", nil, "Look Back"},
		{"Cloud", film, "Cloud [BD]"},
		{"Harmagedon", episodes, "Genma Shinwa"},
		{"Genma", episodes, "Genma"}, // the film's own folder
		{"Pupa", film, "Pupa (Movie)"},
		{"Pupa", nil, "Pupa"},
		{"Bare", nil, "Bare 2"}, // with a cover
	} {
		if got, _ := MatchVideosByHints([]string{"", c.title}, c.files, entries); got.Name != c.want {
			t.Errorf("%s with %q: %s, want %s", c.title, c.files, got.Name, c.want)
		}
	}
}
