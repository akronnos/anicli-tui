package compare

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/player"
)

// What a release has is told by its targets: a folder, some of the files of one, or
// both in several places.
func TestContentsOfARelease(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Show")
	for _, p := range []string{
		"S1/[A] Show [BD]/01.mkv", "S1/[A] Show [BD]/01.ass", "S1/[A] Show [BD]/Fonts/x.ttf", "S1/[B] Show/01.mkv",
		"S2/[A] 01.mkv", "S2/[A] 02.mkv", "S2/[B] 01.mkv", "S2/Extras/NCOP.mkv",
	} {
		p = filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("four"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := func(ps ...string) (out []string) {
		for _, p := range ps {
			out = append(out, "local:"+strings.TrimSuffix(dir+"/"+p, "/"))
		}
		return out
	}
	const a, b = "S1/[A] Show [BD]", "S1/[B] Show"
	for _, c := range []struct {
		what  string
		of    []string
		base  string
		files []string
		names map[string][]string // of paths in it
	}{
		{"all of it", at(""), "", []string{a + "/01.ass", a + "/01.mkv", a + "/Fonts/x.ttf", b + "/01.mkv", "S2/Extras/NCOP.mkv", "S2/[A] 01.mkv", "S2/[A] 02.mkv", "S2/[B] 01.mkv"},
			map[string][]string{"": at(""), "S1": at("S1"), "S2/[A] 01.mkv": at("S2/[A] 01.mkv")}},
		{"a folder", at(a), a, []string{"01.ass", "01.mkv", "Fonts/x.ttf"},
			map[string][]string{"": at(a), "Fonts": at(a + "/Fonts"), "01.mkv": at(a + "/01.mkv")}},
		{"a file", at(a + "/01.mkv"), a, []string{"01.mkv"},
			map[string][]string{"": at(a + "/01.mkv"), "01.mkv": at(a + "/01.mkv")}},
		{"files that share a folder with others", at("S2/[A] 01.mkv", "S2/[A] 02.mkv"), "S2", []string{"[A] 01.mkv", "[A] 02.mkv"},
			map[string][]string{"": at("S2/[A] 01.mkv", "S2/[A] 02.mkv")}},
		// The folder of a season has others, too: it is named by what was asked for.
		{"two seasons", at(a, "S2/[A] 01.mkv", "S2/[A] 02.mkv"), "", []string{a + "/01.ass", a + "/01.mkv", a + "/Fonts/x.ttf", "S2/[A] 01.mkv", "S2/[A] 02.mkv"},
			map[string][]string{"": at(a, "S2/[A] 01.mkv", "S2/[A] 02.mkv"), "S1": at(a), a: at(a), "S2": at("S2/[A] 01.mkv", "S2/[A] 02.mkv"), a + "/Fonts": at(a + "/Fonts"), "S": nil}},
		{"one that is in another", at("S2", "S2/[A] 01.mkv"), "", []string{"S2/Extras/NCOP.mkv", "S2/[A] 01.mkv", "S2/[A] 02.mkv", "S2/[B] 01.mkv"},
			map[string][]string{"": at("S2")}},
	} {
		got, err := ContentsOf(c.of).List(t.Context(), player.ResolveOptions{})
		if err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		var files []string
		for _, f := range got.Files {
			files = append(files, f.Path)
			if f.Size != 4 {
				t.Errorf("%s: %s has %d bytes", c.what, f.Path, f.Size)
			}
		}
		slices.Sort(files)
		if got.Base != at(c.base)[0] || !slices.Equal(files, c.files) {
			t.Errorf("%s: in %s\n got %q\nwant %q", c.what, got.Base, files, c.files)
		}
		for p, want := range c.names {
			if names := got.Targets(p); !slices.Equal(names, want) {
				t.Errorf("%s: %q is\n got %q\nwant %q", c.what, p, names, want)
			}
		}
	}

	// On the clouds and on remotes the paths are other ones.
	for _, c := range []struct{ of, base, name string }{
		{"Animes/Letra S/Show/01.mkv", "Animes/Letra S/Show", "Animes/Letra S/Show/01.mkv"},
		{"worldsub:/0:/S/Show/01.mkv", "worldsub:/0:/S/Show", "worldsub:/0:/S/Show/01.mkv"},
		{"x:Animes/Show/01.mkv", "x:Animes/Show", "x:Animes/Show/01.mkv"},
		{"x:01.mkv", "", "x:01.mkv"},
		{"local:/01.mkv", "local:/", "local:/01.mkv"},
	} {
		if got := ContentsOf([]string{c.of}); got.Base != c.base || !slices.Equal(got.Targets(""), []string{c.name}) {
			t.Errorf("%s: base %q, %q", c.of, got.Base, got.Targets(""))
		}
	}
	if _, err := ContentsOf(at("S3")).List(t.Context(), player.ResolveOptions{}); err == nil {
		t.Error("a folder that is gone has files")
	}
}
