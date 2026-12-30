package nyaa_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/transfer"
)

func hashOf(t *testing.T, torrentFile string) string {
	t.Helper()
	mi, err := metainfo.LoadFromFile(torrentFile)
	if err != nil {
		t.Fatal(err)
	}
	return mi.HashInfoBytes().HexString()
}

// onSeaDex has a stand-in say that of the torrent.
func onSeaDex(t *testing.T, torrentFile string, tags ...string) *seadextest.Server {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	return seadextest.Serve(t, seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "Grp", Best: true, Hash: hashOf(t, torrentFile), Tags: tags}}})
}

func placesOf(items []paths.PlannedItem) (out []string) {
	for _, it := range items {
		out = append(out, it.RelPath)
	}
	slices.Sort(out)
	return out
}

func TestFolderOfAReleaseToDeband(t *testing.T) {
	const with, without = "Show/" + loopbackRelName + " [Deband]/", "Show/" + loopbackRelName + "/"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for name, c := range map[string]struct {
		tags   []string
		silent bool
		there  string // a file that is at the destination
		dest   string // chosen by the user
		want   string
	}{
		"required":                   {tags: []string{"Deband Required"}, want: with},
		"recommended":                {tags: []string{"VFR", "Deband Recommended"}, want: with},
		"other tags":                 {tags: []string{"VFR", "Broken"}, want: without},
		"part of it is there":        {tags: []string{"Deband Required"}, there: without + "ep02.mkv", want: without},
		"part of it is there, noted": {tags: []string{"Deband Required"}, there: with + "ep02.mkv", want: with},
		"to a folder of the user's":  {tags: []string{"Deband Required"}, dest: "Mine", want: "Mine/" + loopbackRelName + " [Deband]/"},
		"without an answer":          {tags: []string{"Deband Required"}, silent: true, want: without},
	} {
		t.Run(name, func(t *testing.T) {
			sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
			srv := onSeaDex(t, sw.torrentFile, c.tags...)
			srv.Fail(c.silent)
			groups := []nyaa.GroupedTarget{{Source: sw.torrentFile, DestOverride: c.dest}}
			tracker := transfer.NewTracker("dl", nil)
			prep, err := nyaa.PrepareDownload(ctx, groups, filepath.Join(t.TempDir(), "stage"), nyaa.BuildOptions{
				ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker,
				Has: func(it paths.PlannedItem) bool { return it.RelPath == c.there },
			})
			if err != nil {
				t.Fatal(err)
			}
			prep.Session.Close(true)
			if got := placesOf(prep.Plan.Items); !slices.Equal(got, []string{c.want + "ep01.mkv", c.want + "ep02.mkv"}) {
				t.Errorf("goes to %q, want them in %q", got, c.want)
			}
			var shown []string
			for _, f := range tracker.Snapshot().Files {
				shown = append(shown, f.Name)
			}
			if slices.Sort(shown); !slices.Equal(shown, placesOf(prep.Plan.Items)) {
				t.Errorf("the progress is of %q", shown)
			}
			warned := slices.ContainsFunc(tracker.Snapshot().Warnings, func(w string) bool { return strings.Contains(w, "SeaDex didn't answer") })
			if warned != c.silent {
				t.Errorf("warnings: %q", tracker.Snapshot().Warnings)
			}
			if c.there != "" {
				return
			}
			// An upload has the same folders, and tells of them beforehand.
			prep, err = nyaa.PrepareStream(ctx, groups, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
			if err != nil {
				t.Fatal(err)
			}
			prep.Session.Close(true)
			ahead, err := nyaa.ListStream(ctx, groups, nyaa.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for what, items := range map[string][]paths.PlannedItem{"sent": prep.Plan.Items, "told": ahead.Items} {
				if got := placesOf(items); !slices.Equal(got, []string{c.want + "ep01.mkv", c.want + "ep02.mkv"}) {
					t.Errorf("%s: %q", what, got)
				}
				for _, it := range items {
					if noted := strings.Contains(c.want, "[Deband]"); (it.Plain != "") != noted || noted && it.Plain != strings.Replace(it.RelPath, " [Deband]", "", 1) {
						t.Errorf("%s: %q would be %q", what, it.RelPath, it.Plain)
					}
				}
			}
			if n := len(srv.AskedTorrents()); n != 1 {
				t.Errorf("SeaDex was asked %d times", n)
			}
		})
	}
}

// What was chosen of a torrent for a folder of the user's stays there.
func TestChosenPartOfAReleaseToDeband(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
	onSeaDex(t, sw.torrentFile, "Deband Required")
	plan, err := nyaa.ListStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile, DestOverrides: map[string]string{"ep01.mkv": "Mine/first.mkv", "ep02.mkv": "Mine/" + loopbackRelName + "/second.mkv"}}}, nyaa.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := placesOf(plan.Items); !slices.Equal(got, []string{"Mine/" + loopbackRelName + "/second.mkv", "Mine/first.mkv"}) {
		t.Errorf("goes to %q", got)
	}
}

func TestNotedRelPath(t *testing.T) {
	for _, c := range [][3]string{
		{"Show", "[G] Show (BD)/S1/01.mkv", "Show/[G] Show (BD) [Deband]/S1/01.mkv"},
		{"Show", "[G] Show - The Film (BD).mkv", "Show/[G] Show - The Film (BD) [Deband]/[G] Show - The Film (BD).mkv"},
		{"Show", "Show/01.mkv", "Show/Show [Deband]/01.mkv"},
		{"Show", "[G] Show [Deband]/01.mkv", "Show/[G] Show [Deband]/01.mkv"},
	} {
		if got := nyaa.NotedRelPath(c[0], c[1]); got != c[2] {
			t.Errorf("%s: %q, want %q", c[1], got, c[2])
		}
	}
}

// Downloads go on in the folder that a release is in, whatever SeaDex says of it
// by now.
func TestDownloadGoesOnInTheFolderThatIsThere(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	_ = config.Save(config.DefaultSettings())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, folder := range []string{loopbackRelName, loopbackRelName + " [Deband]"} {
		sw := newLoopbackSwarm(t, loopbackRelName, twoEpisodes())
		onSeaDex(t, sw.torrentFile, "Deband Required")
		dest := t.TempDir()
		for ep, data := range twoEpisodes() {
			p := filepath.Join(dest, "Show", folder, ep)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// Nobody has the pieces: it ends well only if there is nothing to fetch.
		tracker := transfer.NewTracker("dl", nil)
		if err := archive.DownloadMixed(ctx, nil, []string{"nyaa:" + sw.torrentFile}, archive.MixedDownloadOptions{DestDir: dest, Tracker: tracker}); err != nil {
			t.Fatalf("%s: %v", folder, err)
		}
		dirs, _ := os.ReadDir(filepath.Join(dest, "Show"))
		if len(dirs) != 1 || dirs[0].Name() != folder {
			t.Errorf("there are %v, want only %q", dirs, folder)
		}
	}
}
