package player

import "testing"

func TestSharedSource(t *testing.T) {
	same := [][2]string{
		{"nyaa:123|ep01.mkv", "nyaa:123|Dub"},
		{"nyaa:123", "nyaa:123|ep01.mkv"},
		{"remote:gdrive:A/Show.tar.enc|Show/ep01.mkv", "remote:gdrive:A/Show.tar.enc"},
	}
	for _, c := range same {
		if a, b := SharedSource(c[0]), SharedSource(c[1]); a == "" || a != b {
			t.Errorf("%q and %q: %q, %q", c[0], c[1], a, b)
		}
	}
	if SharedSource("nyaa:123") == SharedSource("nyaa:124") {
		t.Error("two torrents share a source")
	}
	for _, alone := range []string{"Animes/Letra F/Frieren", "local:/tmp/Frieren", "gdrive:A/Frieren/ep01.mkv"} {
		if k := SharedSource(alone); k != "" {
			t.Errorf("%q = %q, want none", alone, k)
		}
	}
}

func TestSelects(t *testing.T) {
	ep := Item{Path: "Show/Dub/ep01.mkv", Rel: "Show/Dub/ep01.mkv"}
	for target, want := range map[string]bool{
		"nyaa:123":                                       true,
		"nyaa:123|Show/Dub/ep01.mkv":                     true,
		"nyaa:123|Show/Dub":                              true,
		"nyaa:123|Show/Dub/ep02.mkv":                     false,
		"remote:gdrive:A/Show.tar.enc|Show/Dub/ep01.mkv": true,
		"remote:gdrive:A/Show.tar.enc|Show/Dub":          true,
		"remote:gdrive:A/Show.tar.enc|Show/ep01.mkv":     false,
	} {
		if got := Selects(target, ep); got != want {
			t.Errorf("Selects(%q) = %v, want %v", target, got, want)
		}
	}
	moved := Item{Path: "Show/Extras/ep01.mkv", Was: "Show/Dub/ep01.mkv"} // inside the container
	for inner, want := range map[string]bool{"Show/Extras/ep01.mkv": true, "Show/Dub/ep01.mkv": true, "Show/Dub": true, "Show/ep01.mkv": false} {
		if got := Selects("remote:gdrive:A/Show.tar.enc|"+inner, moved); got != want {
			t.Errorf("Selects(%q) = %v of a file that was moved", inner, got)
		}
	}
}
