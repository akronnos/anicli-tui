package mux

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

func TestPlaceMatchesWhereDownloadsGo(t *testing.T) {
	for _, tc := range []struct {
		target, path, rel, release string
		source                     player.SourceKind
		want                       string
		keep                       int // names in want that are not the release's
	}{
		// Folders keep what is below them.
		{target: "/v/Frieren", path: "/v/Frieren/Season 1/ep01.mp4", rel: "Season 1/ep01.mp4", source: player.SourceLocal, want: "Frieren/Season 1/ep01.mkv"},
		{target: "/v/Frieren/Season 2", path: "/v/Frieren/Season 2/ep01.mkv", rel: "ep01.mkv", source: player.SourceLocal, want: "Frieren/Season 2/ep01.mkv"},
		{target: "/v/Animes", path: "/v/Animes/Frieren/01.mkv", rel: "Frieren/01.mkv", source: player.SourceLocal, want: "Frieren/01.mkv"},
		{target: "/v/Animes", path: "/v/Animes/[G] Frieren - 01.mkv", rel: "[G] Frieren - 01.mkv", source: player.SourceLocal, want: "Frieren/[G] Frieren - 01.mkv"},
		{target: "gdrive:Frieren", path: "gdrive:Frieren/01.mkv", rel: "01.mkv", source: player.SourceRclone, want: "Frieren/01.mkv"},
		// Single files go in a folder named after the anime.
		{target: "/v/[G] Frieren - 01 (1080p).mkv", path: "/v/[G] Frieren - 01 (1080p).mkv", rel: "[G] Frieren - 01 (1080p).mkv", source: player.SourceLocal, want: "Frieren/[G] Frieren - 01 (1080p).mkv"},
		{target: "/v/Frieren/S2/ep01.mkv", path: "/v/Frieren/S2/ep01.mkv", rel: "ep01.mkv", source: player.SourceLocal, want: "Frieren/S2/ep01.mkv"},
		{target: "gdrive:ep01.mkv", path: "gdrive:ep01.mkv", rel: "ep01.mkv", source: player.SourceRclone, want: "Mux/ep01.mkv"},
		{target: "Animes/Letra F/Frieren/Season 1", path: "Animes/Letra F/Frieren/Season 1/ep01.mkv", rel: "ep01.mkv", source: player.SourceAnitsu, want: "Frieren/Season 1/ep01.mkv"},
		{target: "nyaa:1", path: "[G] Frieren (1080p)/Frieren - 01.mkv", rel: "Frieren - 01.mkv", release: "[G] Frieren (1080p)", source: player.SourceTorrent, want: "Frieren/[G] Frieren (1080p)/Frieren - 01.mkv"},
		{target: "remote:gdrive:F.tar.enc", path: "Frieren/S1/01.mkv", rel: "Frieren/S1/01.mkv", source: player.SourceArchive, want: "Frieren/S1/01.mkv"},
		// "=> dest" renames.
		{target: "/v/Frieren => Sousou no Frieren/S1", path: "/v/Frieren/01.mkv", rel: "01.mkv", source: player.SourceLocal, want: "Sousou no Frieren/S1/01.mkv", keep: 2},
		{target: "nyaa:1 => Sousou no Frieren", path: "[G] Frieren/01.mkv", rel: "01.mkv", release: "[G] Frieren", source: player.SourceTorrent, want: "Sousou no Frieren/01.mkv", keep: 1},
	} {
		f := &file{item: player.Item{Name: path.Base(tc.path), Path: strings.TrimPrefix(tc.path, "gdrive:"), Rel: tc.rel, Release: tc.release, Source: tc.source}}
		if tc.source == player.SourceRclone {
			f.item.Path = tc.path
		}
		(&Plan{}).place([]*file{f}, paths.ParseTarget(tc.target))
		keep := tc.keep
		if tc.source == player.SourceAnitsu {
			keep = 1
		}
		if f.rel != tc.want || f.keep != keep {
			t.Errorf("%s (%s): %q (keeps %d), want %q (%d)", tc.target, tc.path, f.rel, f.keep, tc.want, keep)
		}
	}
}

// The folder of a torrent is that of the anime, which a film and a series may
// both be called.
func TestPlaceOfAFilmOrASeries(t *testing.T) {
	one, many := int64(1), int64(12)
	p := &Plan{opts: Options{Catalog: []catalog.Entry{
		{ID: 1, Name: "[2010] UBW Movie", Title: "UBW", Type: "Movie", Episodes: &one, Fame: 1},
		{ID: 2, Name: "[2014] UBW", Title: "UBW", Type: "TV", Episodes: &many, Fame: 2},
	}}}
	const series, film = "[Arid] UBW [Dual-Audio][BD 1080p]", "[G] UBW (BD 1080p)"
	var files []*file
	for _, it := range [][2]string{{series, series + "/[Arid] UBW - 01 - Title.mkv"}, {series, series + "/[Arid] UBW - 02 - Title.mkv"}, {film, "[G] UBW (BD 1080p).mkv"}} {
		files = append(files, &file{item: player.Item{Name: path.Base(it[1]), Path: it[1], Release: it[0], Source: player.SourceTorrent}})
	}
	p.place(files, paths.ParseTarget("nyaa:1"))
	for i, want := range []string{"[2014] UBW/", "[2014] UBW/", "[2010] UBW Movie/"} {
		if !strings.HasPrefix(files[i].rel, want) {
			t.Errorf("%s goes to %s, want %s", files[i].item.Path, files[i].rel, want)
		}
	}
}

func TestUniqueRel(t *testing.T) {
	taken := make(map[string]bool)
	for _, want := range []string{"A/01.mkv", "A/01 (2).mkv", "A/01 (3).mkv"} {
		if got := uniqueRel("A/01.mkv", taken); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// The episodes and the OVA of a release may be two torrents: they go to one
// folder, and so to one container.
func TestPlaceOfAnOVAInATorrentOfItsOwn(t *testing.T) {
	const episodes, ova = "Elfen.Lied.S01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose", "Elfen.Lied.S00E01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv"
	first := episodes + "/Elfen.Lied.S01E01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv"
	eps := int64(13)
	for what, c := range map[string]struct {
		known []catalog.Entry
		dir   string
	}{
		"in the catalog":      {[]catalog.Entry{{ID: 1, Name: "Elfen Lied", Title: "Elfen Lied", Type: "TV", Episodes: &eps}}, "Elfen Lied"},
		"without the catalog": {nil, "Elfen Lied S01"},
	} {
		p := &Plan{opts: Options{Catalog: c.known}}
		var got []string
		for _, it := range [][2]string{{episodes, first}, {ova, ova}, {"Other.Show.S01E01.1080p.mkv", "Other.Show.S01E01.1080p.mkv"}} {
			f := &file{item: player.Item{Name: path.Base(it[1]), Path: it[1], Release: it[0], Source: player.SourceTorrent}}
			f.describe()
			p.place([]*file{f}, paths.ParseTarget("nyaa:1"))
			dir, _, _ := strings.Cut(f.rel, "/")
			got = append(got, dir)
		}
		if got[0] != c.dir || got[1] != c.dir || got[2] == c.dir {
			t.Errorf("%s: folders %q, want the first two to be %q", what, got, c.dir)
		}
	}

	// What the catalog knows goes to its own folder, whatever came before.
	p := &Plan{opts: Options{Catalog: []catalog.Entry{{ID: 1, Name: "Show 2nd Season", Title: "Show 2nd Season", Type: "TV", Episodes: &eps}}}}
	var dirs []string
	for _, it := range [][2]string{{"[G] Show [BD]", "[G] Show [BD]/[G] Show - 01.mkv"}, {"[G] Show 2nd Season [BD]", "[G] Show 2nd Season [BD]/[G] Show - 01.mkv"}} {
		f := &file{item: player.Item{Name: path.Base(it[1]), Path: it[1], Release: it[0], Source: player.SourceTorrent}}
		f.describe()
		p.place([]*file{f}, paths.ParseTarget("nyaa:1"))
		dir, _, _ := strings.Cut(f.rel, "/")
		dirs = append(dirs, dir)
	}
	if !slices.Equal(dirs, []string{"Show", "Show 2nd Season"}) {
		t.Errorf("one the catalog knows: folders %q", dirs)
	}

	// The same after they were downloaded.
	dir := t.TempDir()
	folder, second, loose, other := filepath.Join(dir, episodes), filepath.Join(dir, "BlackRose 2"), filepath.Join(dir, ova), filepath.Join(dir, "Other.Show.S01E01.1080p.mkv")
	for _, f := range []string{filepath.Join(folder, path.Base(first)), filepath.Join(second, "Elfen.Lied.S01E02.1080p.mkv"), loose, other} {
		write(t, f, "x")
	}
	p, err := Prepare(context.Background(), Options{Video: []string{paths.FormatLocalTarget(folder), paths.FormatLocalTarget(second), paths.FormatLocalTarget(loose), paths.FormatLocalTarget(other)}, Subs: TrackSource{Targets: []string{paths.FormatLocalTarget(folder)}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	var got []string
	for _, f := range p.videos {
		got = append(got, path.Dir(f.rel))
	}
	if len(got) != 4 || got[0] != episodes || got[1] != "BlackRose 2" || got[2] != episodes || got[3] == episodes {
		t.Errorf("local: folders %q", got)
	}
}
