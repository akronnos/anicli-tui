package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/config"
)

// made-up folders of the cloud, some of which it doesn't list.
type cloudTree struct {
	mu      sync.Mutex
	folders []string
	refused map[string]bool
	asked   []string
	stamps  map[string]string // of some folders
}

func (c *cloudTree) list(_ context.Context, dir string) (items []CloudDirItem, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, dir)
	if c.refused[dir] {
		return nil, errors.New("HTTP 429")
	}
	for _, f := range c.folders {
		in := f
		if dir != "" {
			var ok bool
			if in, ok = strings.CutPrefix(f, dir+"/"); !ok {
				continue
			}
		}
		name, _, _ := strings.Cut(in, "/")
		if item := (CloudDirItem{Name: name, IsDirectory: true, Stamp: c.stamps[strings.TrimPrefix(dir+"/"+name, "/")]}); !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	return items, nil
}

func foldersOf(entries []Entry) (out []string) {
	for _, e := range entries {
		out = append(out, e.Folder())
	}
	slices.Sort(out)
	return out
}

func TestTheIndexKnowsWhatIsMissingInIt(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	cloud := &cloudTree{folders: []string{
		"OSTs/Animes/A/Angel Beats!", "OSTs/Animes/A/Angel Heart", "OSTs/Animes/B/Bakemonogatari", "OSTs/Filmes Japoneses/Nana", "OSTs/Jogos",
	}}
	fetch := func(force bool, want string, wantErr bool, asked ...string) {
		t.Helper()
		cloud.asked = nil
		got, err := FetchCloudOSTFolders(t.Context(), force, cloud.list)
		if s := strings.Join(foldersOf(got), " | "); s != want || (err != nil) != wantErr {
			t.Errorf("got %s, %v\nwant %s", s, err, want)
		}
		if slices.Sort(cloud.asked); !slices.Equal(cloud.asked, asked) {
			t.Errorf("asked for %q, want %q", cloud.asked, asked)
		}
	}

	// Most of it is missing, which doesn't last.
	cloud.refused = map[string]bool{"OSTs/Animes": true}
	fetch(false, "OSTs/Filmes Japoneses/Nana | OSTs/Jogos", true, "", "OSTs", "OSTs/Animes", "OSTs/Filmes Japoneses")
	cloud.refused = map[string]bool{"OSTs/Animes/A": true}
	fetch(false, "OSTs/Animes/B/Bakemonogatari | OSTs/Filmes Japoneses/Nana | OSTs/Jogos", true, "OSTs/Animes", "OSTs/Animes/A", "OSTs/Animes/B")
	cloud.refused = nil
	const all = "OSTs/Animes/A/Angel Beats! | OSTs/Animes/A/Angel Heart | OSTs/Animes/B/Bakemonogatari | OSTs/Filmes Japoneses/Nana | OSTs/Jogos"
	fetch(false, all, false, "OSTs/Animes/A")
	fetch(false, all, false)

	// What was known of a folder isn't lost, nor what isn't there kept.
	cloud.folders = append(slices.Clone(cloud.folders[1:]), "OSTs/Animes/B/Blame!")
	cloud.refused = map[string]bool{"OSTs/Animes/B": true}
	fetch(true, "OSTs/Animes/A/Angel Heart | OSTs/Animes/B/Bakemonogatari | OSTs/Filmes Japoneses/Nana | OSTs/Jogos", true,
		"", "OSTs", "OSTs/Animes", "OSTs/Animes/A", "OSTs/Animes/B", "OSTs/Filmes Japoneses")
	cloud.refused = map[string]bool{"": true} // only what is missing is asked for
	const now = "OSTs/Animes/A/Angel Heart | OSTs/Animes/B/Bakemonogatari | OSTs/Animes/B/Blame! | OSTs/Filmes Japoneses/Nana | OSTs/Jogos"
	fetch(false, now, false, "OSTs/Animes/B")
	fetch(true, now, true, "")

	// The indexes that were kept before don't tell what is missing in them.
	old := `{"version":2,"fetched_at":9999999999,"entries":[{"name":"Jogos","path":"OSTs","title":"Jogos"}]}`
	if err := os.WriteFile(config.CloudOSTFoldersCachePath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cloud.refused = nil
	fetch(false, now, false, "", "OSTs", "OSTs/Animes", "OSTs/Animes/A", "OSTs/Animes/B", "OSTs/Filmes Japoneses")
}

// Of a folder that didn't change since, what is in it is known.
func TestTheIndexAsksForWhatChanged(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	cloud := &cloudTree{
		folders: []string{"OSTs/Animes/A/Angel Beats!", "OSTs/Animes/B/Bakemonogatari", "OSTs/Animes/C/Charlotte"},
		stamps:  map[string]string{"OSTs": "1", "OSTs/Animes": "1", "OSTs/Animes/A": "1", "OSTs/Animes/B": "1"},
	}
	later := func(kept, listed time.Duration) {
		t.Helper()
		var c cloudFoldersCache
		raw, err := os.ReadFile(config.CloudOSTFoldersCachePath())
		if err == nil {
			err = json.Unmarshal(raw, &c)
		}
		if err != nil {
			t.Fatal(err)
		}
		c.FetchedAt -= int64(kept.Seconds())
		for dir, l := range c.Listed {
			l.At -= int64(listed.Seconds())
			c.Listed[dir] = l
		}
		if raw, err = json.Marshal(c); err == nil {
			err = os.WriteFile(config.CloudOSTFoldersCachePath(), raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(force bool, want string, asked ...string) {
		t.Helper()
		cloud.asked = nil
		got, err := FetchCloudOSTFolders(t.Context(), force, cloud.list)
		if s := strings.Join(foldersOf(got), " | "); s != want || err != nil {
			t.Errorf("got %s, %v\nwant %s", s, err, want)
		}
		if slices.Sort(cloud.asked); !slices.Equal(cloud.asked, asked) {
			t.Errorf("asked for %q, want %q", cloud.asked, asked)
		}
	}
	every := []string{"", "OSTs", "OSTs/Animes", "OSTs/Animes/A", "OSTs/Animes/B", "OSTs/Animes/C"}
	const all = "OSTs/Animes/A/Angel Beats! | OSTs/Animes/B/Bakemonogatari | OSTs/Animes/C/Charlotte"
	fetch(false, all, every...)

	// Those with others in them are always asked for, as is one without a date.
	later(3*time.Hour, 0)
	fetch(false, all, "", "OSTs", "OSTs/Animes", "OSTs/Animes/C")
	cloud.folders = append(cloud.folders, "OSTs/Animes/B/Blame!")
	cloud.stamps["OSTs/Animes/B"] = "2"
	later(3*time.Hour, 0)
	const more = "OSTs/Animes/A/Angel Beats! | OSTs/Animes/B/Bakemonogatari | OSTs/Animes/B/Blame! | OSTs/Animes/C/Charlotte"
	fetch(false, more, "", "OSTs", "OSTs/Animes", "OSTs/Animes/B", "OSTs/Animes/C")
	later(3*time.Hour, 0)
	fetch(false, more, "", "OSTs", "OSTs/Animes", "OSTs/Animes/C")

	// Who wants it anew gets it so, and a week is the most.
	fetch(true, more, every...)
	later(3*time.Hour, 8*24*time.Hour)
	fetch(false, more, every...)

	// One that wasn't listed doesn't count as known.
	cloud.folders = append(cloud.folders, "OSTs/Animes/A/Angel Heart")
	cloud.stamps["OSTs/Animes/A"] = "2"
	cloud.refused = map[string]bool{"OSTs/Animes/A": true}
	later(3*time.Hour, 0)
	if got, err := FetchCloudOSTFolders(t.Context(), false, cloud.list); err == nil || len(got) != 4 {
		t.Errorf("without A %q, %v", foldersOf(got), err)
	}
	cloud.refused = nil
	fetch(false, "OSTs/Animes/A/Angel Beats! | OSTs/Animes/A/Angel Heart | OSTs/Animes/B/Bakemonogatari | OSTs/Animes/B/Blame! | OSTs/Animes/C/Charlotte", "OSTs/Animes/A")
	later(3*time.Hour, 0)
	fetch(false, "OSTs/Animes/A/Angel Beats! | OSTs/Animes/A/Angel Heart | OSTs/Animes/B/Bakemonogatari | OSTs/Animes/B/Blame! | OSTs/Animes/C/Charlotte",
		"", "OSTs", "OSTs/Animes", "OSTs/Animes/A", "OSTs/Animes/C")
}

// For the anime, what there is will do.
func TestAPartOfTheFoldersIsNoError(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	cloud := &cloudTree{folders: []string{"Animes/Letra A/Angel Beats", "Animes/Letra B/Blame!"}, refused: map[string]bool{"Animes/Letra B": true}}
	if got, err := FetchCloudFolders(t.Context(), false, cloud.list); err != nil || !slices.Equal(foldersOf(got), []string{"Animes/Letra A/Angel Beats"}) {
		t.Errorf("%q, %v", foldersOf(got), err)
	}
	cloud.refused = nil
	if got, err := FetchCloudFolders(t.Context(), false, cloud.list); err != nil || len(got) != 2 {
		t.Errorf("then %q, %v", foldersOf(got), err)
	}
	if err := os.Remove(config.CloudFoldersCachePath()); err != nil {
		t.Fatal(err)
	}
	cloud.refused = map[string]bool{"Animes": true}
	if got, err := FetchCloudFolders(t.Context(), false, cloud.list); err == nil || len(got) != 0 {
		t.Errorf("without any, %q, %v", foldersOf(got), err)
	}
}
