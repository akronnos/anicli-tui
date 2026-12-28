package transfer

import (
	"context"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

// Some folders of the cloud's OSTs have several anime.
func TestOSTsOfOneAnimeOfAShelf(t *testing.T) {
	const shelf, hunter = "OSTs/Animes/F/Fate Stay Night (+ Zero + Prototype)", "OSTs/Animes/C/City Hunter (+ Angel Heart)"
	cat := []catalog.Entry{
		{Path: "Animes/Letra F/Fate (Franquia)", Name: "[2010] Fate-stay night Movie - Unlimited Blade Works", Title: "Fate/stay night: Unlimited Blade Works"},
		{Path: "Animes/Letra F/Fate (Franquia)", Name: "[2011] Fate-Zero", Title: "Fate/Zero"},
		{Path: "Animes/Letra C", Name: "City Hunter", Title: "City Hunter"},
		{Path: "Animes/Letra K", Name: "K-On!", Title: "K-On!"},
	}
	for _, c := range []struct {
		root  string
		songs []string
		looks int // into folders of the shelves
	}{
		{"Fate Stay Night - Unlimited Blade Works", []string{"OST/Soundtrack I/01.mp3", "OST/Soundtrack II/01.mp3"}, 1},
		{"City Hunter", []string{"OST/City Hunter/Vol 1/01.mp3", "OST/Get Wild.mp3"}, 1},
		{"K-On!", nil, 0},
	} {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // the cloud's list of OSTs is kept
		cloud := anitsutest.Serve(t, map[string][]byte{
			shelf + "/Fate-Stay Night - Unlimited Blade Works/Soundtrack I/01.mp3":  make([]byte, 100),
			shelf + "/Fate-Stay Night - Unlimited Blade Works/Soundtrack II/01.mp3": make([]byte, 200),
			shelf + "/Fate-Stay Night/Soundtrack/01.mp3":                            make([]byte, 300),
			shelf + "/Fate-Zero/Soundtrack/01.mp3":                                  make([]byte, 400),
			hunter + "/City Hunter/Vol 1/01.mp3":                                    make([]byte, 500),
			hunter + "/Angel Heart/01.mp3":                                          make([]byte, 600),
			hunter + "/Get Wild.mp3":                                                make([]byte, 700),
		})
		plan := AttachExtrasForRoots(context.Background(), paths.Plan{}, []string{c.root}, nil, PlanExtrasOptions{
			ItemPaths:  []string{c.root + "/" + c.root + " - 01.mkv", c.root + "/" + c.root + " - 02.mkv"},
			Client:     cloud.Client,
			Catalog:    cat,
			IncludeOST: true,
		})
		var got []string
		for _, it := range plan.Items {
			if it.Size == 0 {
				t.Errorf("%s: %s has no size", c.root, it.RelPath)
			}
			got = append(got, strings.TrimPrefix(it.RelPath, c.root+"/"))
		}
		if slices.Sort(got); !slices.Equal(got, c.songs) {
			t.Errorf("%s: %q, want %q", c.root, got, c.songs)
		}
		looked := map[string]bool{}
		for _, dir := range cloud.Listed() {
			for _, s := range []string{shelf, hunter} {
				if in, ok := strings.CutPrefix(strings.Trim(dir, "/"), s+"/"); ok {
					first, _, _ := strings.Cut(in, "/")
					looked[first] = true
				}
			}
		}
		if len(looked) != c.looks {
			t.Errorf("%s: looked into %v, want %d of them", c.root, looked, c.looks)
		}
	}
}
