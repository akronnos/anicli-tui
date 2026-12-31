package backup

import (
	"slices"
	"testing"

	"anicli-tui/internal/catalog"
)

func TestHomesAmong(t *testing.T) {
	const higu = "Higurashi no Naku Koro Ni/"
	season := func(id int64, name string) catalog.Entry {
		return catalog.Entry{ID: id, Name: name, Path: "worldsub:Animes/Letra H", Title: name}
	}
	known := append(boxes(),
		box("Mixed.tar.enc", episodes("Death Note/Death Note - %02d.mkv", 1, 5), []File{{Path: "Tenki no Ko/Tenki no Ko [BD 720p].mkv", Size: 9}}),
		box("DN.tar.enc", episodes("Death Note/Death Note - %02d.mkv", 1, 3)),
		box("DN_all.tar.enc", episodes("Death Note/Death Note - %02d.mkv", 1, 37)),
		box("Kai.tar.enc", episodes(higu+"[2007.2] Higurashi no Naku Koro ni Kai [S2]/Higurashi no Naku Koro ni Kai - %02d [BD].mkv", 1, 1)),
		box("Homemade.tar.enc", episodes("Our Own Thing/Our Own Thing - %02d.mkv", 1, 3)),
		box("Numbers.tar.enc", episodes("Season 1/%02d.mkv", 1, 3)),
		box("K-On.tar.enc"), // of songs, or that couldn't be read
	)
	entries := append(anime(), season(9001, "Higurashi no Naku Koro ni Kai"), season(9002, "2. Chuunibyou demo Koi ga Shitai Ren"))
	asked := 0
	of := HomesAmong(func() []Container { asked++; return known }, func() []catalog.Entry { asked++; return entries })
	for what, c := range map[string]struct {
		name  string
		files []string
		want  []string
	}{
		"another name":                      {"Tenki_no_Ko", []string{"Tenki no Ko/Tenki no Ko.mkv"}, []string{"TNK", "Weathering_with_You", "Mixed"}},
		"its English title":                 {"Weathering", []string{"Weathering with You (2019)/Weathering with You.mkv"}, []string{"TNK", "Weathering_with_You", "Mixed"}},
		"the fullest first, and mixed last": {"Death_Note", []string{"Death Note/Death Note - 01.mkv"}, []string{"DN_all", "DN", "Mixed"}},
		"the same season first":             {"Higurashi", []string{higu + "[2007.2] Higurashi no Naku Koro ni Kai [S2]/Higurashi no Naku Koro ni Kai - 03.mkv"}, []string{"When_They_Cry", "Kai", "Higurashi_1"}},
		"a season of the World Cloud":       {"Kai", []string{"Higurashi no Naku Koro ni Kai/01.mkv"}, []string{"When_They_Cry", "Kai", "Higurashi_1"}},
		"with a number in its list":         {"2", []string{"2. Chuunibyou demo Koi ga Shitai Ren/01.mkv"}, []string{"Chuu"}},
		"one that the catalog lacks":        {"Own", []string{"Our Own Thing/Our Own Thing - 04.mkv"}, []string{"Homemade"}},
		"one that the backup lacks":         {"Yuru_Camp", []string{"Yuru Camp/Yuru Camp - 01.mkv"}, nil},
		"no videos there":                   {"K_On", []string{"K-On/K-On - 01.mkv"}, nil},
		"several anime":                     {"Animes", []string{"Tenki no Ko/Tenki no Ko.mkv", "Death Note/Death Note - 01.mkv"}, nil},
		"no name to go by":                  {"x", []string{"Season 1/01.mkv"}, nil},
		"no video":                          {"Death_Note", []string{"Death Note/OST/01.flac"}, nil},
	} {
		var want []string
		for _, w := range c.want {
			want = append(want, "gdrive:Animes/"+w+".tar.enc")
		}
		if got := of(c.name+".tar.enc", c.files); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	if asked != 2 {
		t.Errorf("the backup and the catalog were read %d times", asked)
	}
	none := HomesAmong(func() []Container { return nil }, func() []catalog.Entry { t.Error("the catalog is read for nothing"); return nil })
	if got := none("Death_Note.tar.enc", []string{"Death Note/Death Note - 01.mkv"}); got != nil {
		t.Errorf("without a backup: %q", got)
	}
}
