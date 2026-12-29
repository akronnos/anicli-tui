package nyaa

import (
	"context"
	"os"
	"slices"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

// What is told of an upload beforehand is what it then sends, for every way of
// choosing files of torrents. No swarm is joined for it, and nothing is left.
func TestListStreamIsWhatPrepareStreamSends(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_TMP_DIR", tmp)
	show := writeMultiTorrent(t, map[string]int{"S1/ep01.mkv": 40, "S1/ep02.mkv": 50, "Extras/NC: OP.mkv": 7, "Extras/NC? OP.mkv": 8, "notes.txt": 3})
	other := writeMultiTorrent(t, map[string]int{"movie.mkv": 90})
	for name, tc := range map[string]struct {
		groups    []GroupedTarget
		container string
		files     int
	}{
		"all of it":                      {groups: []GroupedTarget{{Source: show}}, files: 5},
		"under another name":             {groups: []GroupedTarget{{Source: show}}, container: "Other Name", files: 5},
		"with a name that is a file's":   {groups: []GroupedTarget{{Source: show}}, container: "Other.tar.enc", files: 5},
		"a folder of it":                 {groups: []GroupedTarget{{Source: show, SelectPaths: []string{"S1"}}}, files: 2},
		"a file of it":                   {groups: []GroupedTarget{{Source: show, SelectPaths: []string{"S1/ep02.mkv"}}}, files: 1},
		"to a folder that was chosen":    {groups: []GroupedTarget{{Source: show, DestOverride: "My Anime/Season 1"}}, files: 5},
		"parts of it to other folders":   {groups: []GroupedTarget{{Source: show, DestOverrides: map[string]string{"S1": "A/B", "Extras": "A/C"}}}, files: 5},
		"two of them":                    {groups: []GroupedTarget{{Source: show}, {Source: other}}, container: "Other", files: 6},
		"one of them, in two selections": {groups: []GroupedTarget{{Source: show, SelectPaths: []string{"S1/ep01.mkv"}}, {Source: show, SelectPaths: []string{"S1/ep02.mkv"}}}, files: 2},
	} {
		t.Run(name, func(t *testing.T) {
			opts := BuildOptions{DisableNet: true, ContainerName: tc.container}
			prep, err := PrepareStream(context.Background(), tc.groups, opts)
			if err != nil {
				t.Fatal(err)
			}
			prep.Session.Close(true)
			before, _ := os.ReadDir(tmp)
			plan, err := ListStream(context.Background(), tc.groups, BuildOptions{ContainerName: tc.container}) // NoSwarms would refuse one
			if err != nil {
				t.Fatal(err)
			}
			if after, _ := os.ReadDir(tmp); len(after) != len(before) {
				t.Errorf("it left %v", after)
			}
			type file struct {
				rel      string
				preserve bool
				size     int64
			}
			of := func(p paths.Plan) (out []file) {
				for _, it := range p.Items {
					out = append(out, file{it.RelPath, it.PreserveRelPath, it.Size})
				}
				return out
			}
			if got, want := of(plan), of(prep.Plan); !slices.Equal(got, want) || len(got) != tc.files {
				t.Errorf("listed %d:\n%v\nsent %d:\n%v", len(got), got, len(want), want)
			}
			if plan.CommonDirName != prep.Plan.CommonDirName {
				t.Errorf("as %q, sent as %q", plan.CommonDirName, prep.Plan.CommonDirName)
			}
		})
	}

	// With the songs of its anime, unless its files go to other folders.
	cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Letra S/Show OST/01.flac": make([]byte, 9), "OSTs/Letra S/Show OST/02.flac": make([]byte, 11)})
	entry := []catalog.Entry{{ID: 1, Name: "Show", Title: "Show", Path: "Animes/Letra S"}}
	for name, tc := range map[string]struct {
		group GroupedTarget
		files int
	}{
		"its songs":      {GroupedTarget{Source: show}, 7},
		"other folders":  {GroupedTarget{Source: show, DestOverrides: map[string]string{"S1": "Show/B", "Extras": "Show/C", "notes.txt": "Show/D"}}, 5},
		"some of others": {GroupedTarget{Source: show, DestOverrides: map[string]string{"S1": "Show/B"}}, 7},
	} {
		opts := BuildOptions{Client: cloud.Client, Catalog: entry, IncludeOST: true, ContainerName: "Show"}
		plan, err := ListStream(t.Context(), []GroupedTarget{tc.group}, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.DisableNet = true
		prep, err := PrepareStream(t.Context(), []GroupedTarget{tc.group}, opts)
		if err != nil {
			t.Fatal(err)
		}
		prep.Session.Close(true)
		var got, want []string
		for _, it := range plan.Items {
			got = append(got, it.RelPath)
		}
		for _, it := range prep.Plan.Items {
			want = append(want, it.RelPath)
		}
		if !slices.Equal(got, want) || len(got) != tc.files {
			t.Errorf("%s: listed %d: %q\nsent %d: %q", name, len(got), got, len(want), want)
		}
	}
	cloud.Put("OSTs/Letra S/Show OST/MP3/01.mp3", make([]byte, 3))
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	for format, want := range map[string]int{"": 8, config.OSTFLAC: 7, config.OSTMP3: 7} {
		opts := BuildOptions{Client: cloud.Client, Catalog: entry, IncludeOST: true, OSTFormat: format, ContainerName: "Show"}
		if plan, err := ListStream(t.Context(), []GroupedTarget{{Source: show}}, opts); err != nil || len(plan.Items) != want {
			t.Errorf("OST as %q: listed %d, %v", format, len(plan.Items), err)
		}
	}
	if n := cloud.Reads.Load(); n != 0 {
		t.Errorf("%d songs were read", n)
	}
	if _, err := ListStream(context.Background(), []GroupedTarget{{Source: show, SelectPaths: []string{"S9"}}}, BuildOptions{}); err == nil {
		t.Error("nothing of a torrent was taken for something")
	}
}

// An episode chosen of a series is still of the series, whatever film has its title.
func TestChosenEpisodeOfASeries(t *testing.T) {
	one, many := int64(1), int64(12)
	cat := []catalog.Entry{
		{ID: 1, Name: "[2010] UBW Movie", Title: "UBW", Type: "Movie", Episodes: &one, Fame: 1},
		{ID: 2, Name: "[2014] UBW", Title: "UBW", Type: "TV", Episodes: &many, Fame: 2},
	}
	meta := TorrentMeta{Title: "[Arid] UBW [BD 1080p]", Files: []FileEntry{{Path: "R/UBW - 01.mkv", DisplayPath: "UBW - 01.mkv"}, {Path: "R/UBW - 02.mkv", DisplayPath: "UBW - 02.mkv"}}}
	sel := selectionOf(GroupedTarget{SelectPaths: []string{"UBW - 01.mkv"}}, meta, false, BuildOptions{Catalog: cat})
	if len(sel.selectedEntries) != 1 || sel.animeRoot != "[2014] UBW" || sel.matchedCat == nil || sel.matchedCat.ID != 2 {
		t.Errorf("%d files to %q, %+v", len(sel.selectedEntries), sel.animeRoot, sel.matchedCat)
	}
}
