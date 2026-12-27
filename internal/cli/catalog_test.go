package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anicli-tui/internal/catalog"
)

const catalogFeed = `{"total":4,"animes":[
 {"id":1,"name":"Sousou no Frieren","path":"Animes/Letra S","jikan":{"title":"Sousou no Frieren","title_english":"Frieren","type":"TV","year":2023,"score":9.3,"episodes":28,"popularity":100,
  "genres":[{"name":"Adventure"},{"name":"Drama"}],"demographics":[{"name":"Shounen"}],"studios":[{"name":"Madhouse"}],"synopsis":"The party won, and the elf goes on."}},
 {"id":2,"name":"Paprika","path":"Animes/Letra P","jikan":{"title":"Paprika","type":"Movie","year":2006,"score":8.1,"popularity":300,"genres":[{"name":"Sci-Fi"}],"studios":[{"name":"Madhouse"}],"synopsis":"Dreams."}},
 {"id":3,"name":"Toradora","path":"Animes/Letra T","jikan":{"title":"Toradora!","type":"TV","year":2008,"score":8.0,"popularity":20,"genres":[{"name":"Comedy"},{"name":"Drama"},{"name":"Romance"}],"studios":[{"name":"J.C.Staff"}],"synopsis":"Two neighbours."}},
 {"id":4,"name":"Unknown","path":"Animes/Letra U"}]}`

func TestCatalogCommand(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(catalogFeed)) }))
	defer srv.Close()
	if _, err := catalog.FetchFrom(t.Context(), srv.URL, nil); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveWorldsubCache([]catalog.Entry{{ID: -1, Name: "Toradora [BD]", Title: "Toradora!", Path: "worldsub:/0:"}}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := NewRootCmd(nil)
		cmd.SetArgs(append([]string{"catalog"}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}
	for _, c := range []struct{ args, want, not string }{
		{"", "Catalog: 4 anime\n   1. Frieren (2023 • 28 eps • ★9.3)\n      Animes/Letra S/Sousou no Frieren\n   2. Paprika", "Madhouse"},
		{"--genre drama", "Catalog: 2 anime · Drama\n   1. Frieren|TV · Adventure, Drama, Shounen · Madhouse|2. Toradora!", "Paprika"},
		{"-g drama -g comedia", "Catalog: 1 anime · Drama · Comedy\n   1. Toradora!", ""},
		{"--studio mad --type movie --synopsis", "Catalog: 1 anime · Madhouse · Movie\n   1. Paprika|      Dreams.\n", ""},
		{"--studio mad --studio staff --sort popularity --limit 2", "3 anime · Madhouse or J.C.Staff · by popularity\n   1. Toradora!|2. Frieren|(showing 2 of 3;", "Paprika"},
		{"--year 2000-2007,2023 --sort year", "2 anime · 2000 to 2007 or 2023 · by year\n   1. Frieren|2. Paprika", ""},
		{"--score 8.1 --sort score", "2 anime · score 8.1 or more · by score\n   1. Frieren|2. Paprika", "Toradora"},
		{"--genres --studio madhouse", "    1  Adventure\n    1  Drama\n    1  Sci-Fi\n    1  Shounen\n", "Romance"},
		{"--studios", "    2  Madhouse\n    1  J.C.Staff\n", "anime"},
		{"sousou", "Catalog: 1 anime\n   1. Frieren", ""},
		{"--letter p", "Catalog: 1 anime\n   1. Paprika", ""},
		{"--worldsub --genre romance --synopsis", "Catalog: 1 anime · Romance\n   1. Toradora! (2008 • ★8.0)\n      worldsub:/0:/Toradora [BD]\n      TV · Comedy, Drama, Romance · J.C.Staff\n      Two neighbours.\n", ""},
		{"info frieren", "Frieren (2023 • 28 eps • ★9.3)\nOther names: Sousou no Frieren\nType: TV\nGenres: Adventure, Drama, Shounen\nStudio: Madhouse\nFolder: Animes/Letra S/Sousou no Frieren\n\nThe party won, and the elf goes on.\n", ""},
		{"info unknown", "Unknown\nFolder: Animes/Letra U/Unknown\n", "Type"},
	} {
		out, err := run(strings.Fields(c.args)...)
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
		}
		for want := range strings.SplitSeq(c.want, "|") {
			if !strings.Contains(out, want) {
				t.Errorf("%q doesn't say %q:\n%s", c.args, want, out)
			}
		}
		if c.not != "" && strings.Contains(out, c.not) {
			t.Errorf("%q says %q:\n%s", c.args, c.not, out)
		}
	}
	if out, err := run("info", "Animes/Letra P/Paprika"); err != nil || !strings.HasPrefix(out, "Paprika (2006") {
		t.Errorf("by its folder: %q, %v", out, err)
	}
	for args, want := range map[string]string{"--genre xyz": "unknown genre", "--type xyz": "unknown type", "--year 12": "invalid year",
		"--sort xyz": "unknown order", "--studio xyz": "no studio", "info xyz": "no anime"} {
		if _, err := run(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
}
