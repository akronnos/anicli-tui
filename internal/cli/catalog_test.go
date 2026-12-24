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
		{"", "Catálogo: 4 anime(s)\n   1. Frieren (2023 • 28 eps • ★9.3)\n      Animes/Letra S/Sousou no Frieren\n   2. Paprika", "Madhouse"},
		{"--genre drama", "Catálogo: 2 anime(s) · Drama\n   1. Frieren|TV · Aventura, Drama, Shounen · Madhouse|2. Toradora!", "Paprika"},
		{"-g drama -g comedia", "Catálogo: 1 anime(s) · Drama · Comédia\n   1. Toradora!", ""},
		{"--studio mad --type filme --synopsis", "Catálogo: 1 anime(s) · Madhouse · Filme\n   1. Paprika|      Dreams.\n", ""},
		{"--studio mad --studio staff --sort popularidade --limit 2", "3 anime(s) · Madhouse ou J.C.Staff · por popularidade\n   1. Toradora!|2. Frieren|(mostrando 2 de 3;", "Paprika"},
		{"--year 2000-2007,2023 --sort ano", "2 anime(s) · 2000 a 2007 ou 2023 · por ano\n   1. Frieren|2. Paprika", ""},
		{"--score 8.1 --sort nota", "2 anime(s) · nota 8.1 ou mais · por nota\n   1. Frieren|2. Paprika", "Toradora"},
		{"--genres --studio madhouse", "    1  Aventura (Adventure)\n    1  Drama\n    1  Ficção científica (Sci-Fi)\n    1  Shounen\n", "Romance"},
		{"--studios", "    2  Madhouse\n    1  J.C.Staff\n", "anime(s)"},
		{"sousou", "Catálogo: 1 anime(s)\n   1. Frieren", ""},
		{"--letter p", "Catálogo: 1 anime(s)\n   1. Paprika", ""},
		{"--worldsub --genre romance --synopsis", "Catálogo: 1 anime(s) · Romance\n   1. Toradora! (2008 • ★8.0)\n      worldsub:/0:/Toradora [BD]\n      TV · Comédia, Drama, Romance · J.C.Staff\n      Two neighbours.\n", ""},
		{"info frieren", "Frieren (2023 • 28 eps • ★9.3)\nOutros nomes: Sousou no Frieren\nTipo: TV\nGêneros: Aventura, Drama, Shounen\nEstúdio: Madhouse\nPasta: Animes/Letra S/Sousou no Frieren\n\nThe party won, and the elf goes on.\n", ""},
		{"info unknown", "Unknown\nPasta: Animes/Letra U/Unknown\n", "Tipo"},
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
	for args, want := range map[string]string{"--genre xyz": "gênero desconhecido", "--type xyz": "tipo desconhecido", "--year 12": "ano inválido",
		"--sort xyz": "ordem desconhecida", "--studio xyz": "nenhum estúdio", "info xyz": "nenhum anime"} {
		if _, err := run(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
}
