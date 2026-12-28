package transfer

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

const beats = "OSTs/Animes/A/Angel Beats!"

var beatsCatalog = []catalog.Entry{{Path: "Animes/Letra A", Name: "Angel Beats", Title: "Angel Beats!"}}

// beatsCloud has the OST of Angel Beats!, of that many albums with two songs.
func beatsCloud(t *testing.T, albums int) *anitsutest.Server {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // the cloud's list of OSTs is kept
	files := map[string][]byte{"OSTs/Filmes Japoneses/Nana/01.mp3": []byte("a")}
	for i := range albums {
		files[fmt.Sprintf("%s/Album %02d/01.flac", beats, i)] = []byte("b")
		files[fmt.Sprintf("%s/Album %02d/MP3/01.mp3", beats, i)] = []byte("c")
	}
	return anitsutest.Serve(t, files)
}

type ostSearch struct {
	said    []string
	missing []error
}

func (s *ostSearch) of(ctx context.Context, cloud *anitsutest.Server) int {
	s.said, s.missing = nil, nil
	plan := AttachExtrasForRoots(ctx, paths.Plan{}, []string{"Angel Beats"}, nil, PlanExtrasOptions{
		ItemPaths:  []string{"Angel Beats/Angel Beats! - 01.mkv"},
		Client:     cloud.Client,
		Catalog:    beatsCatalog,
		IncludeOST: true,
		OnStatus:   func(text string) { s.said = append(s.said, text) }, // never two at a time
		OnMissing:  func(err error) { s.missing = append(s.missing, err) },
	})
	return len(plan.Items)
}

// The search for an OST waits for the cloud, and tells how long.
func TestAnOSTOfManyAlbums(t *testing.T) {
	cloud := beatsCloud(t, 12)
	cloud.Limit(12, 2*time.Second)
	var s ostSearch
	if n := s.of(t.Context(), cloud); n != 24 || len(s.missing) != 0 {
		t.Errorf("%d songs, %v", n, s.missing)
	}
	waits := func(text string) bool { return strings.HasPrefix(text, "The cloud asks to wait: ") }
	first := slices.IndexFunc(s.said, waits)
	if first < 0 || !strings.HasSuffix(s.said[first], " s…") {
		t.Fatalf("it didn't say that it waits: %q", s.said)
	}
	// What it does comes back when it goes on, even before there is more of it.
	for i, text := range s.said[1:] {
		if waits(s.said[i]) && !waits(text) && !slices.Contains(s.said[:i], text) && !strings.Contains(text, "items found") {
			t.Errorf("after the wait it says %q", text)
		}
	}
	if last := s.said[len(s.said)-1]; last != "OST of Angel Beats!: 48 items found…" {
		t.Errorf("ends with %q", last)
	}
}

// The next search for it hardly asks for anything.
func TestAnOSTIsLookedForAgain(t *testing.T) {
	cloud := beatsCloud(t, 12)
	var s ostSearch
	if n := s.of(t.Context(), cloud); n != 24 || len(s.missing) != 0 {
		t.Fatalf("%d songs, %v", n, s.missing)
	}
	asked := len(cloud.Listed())
	if n := s.of(t.Context(), cloud); n != 24 || len(s.missing) != 0 || len(cloud.Listed()) != asked {
		t.Errorf("then %d songs, %v, and asked for %q", n, s.missing, cloud.Listed()[asked:])
	}

	// Later the list of all the OSTs is looked over, and only where it changed.
	index := config.CloudOSTFoldersCachePath()
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`"fetched_at":\s*\d+`).ReplaceAll(raw, fmt.Appendf(nil, `"fetched_at":%d`, time.Now().Add(-3*time.Hour).Unix()))
	if err := os.WriteFile(index, old, 0o600); err != nil {
		t.Fatal(err)
	}
	cloud.Put("OSTs/Filmes Japoneses/Akira/01.mp3", []byte("a"))
	n := s.of(t.Context(), cloud)
	again := cloud.Listed()[asked:]
	if slices.Sort(again); n != 24 || !slices.Equal(again, []string{"", "OSTs", "OSTs/Animes", "OSTs/Filmes Japoneses"}) {
		t.Errorf("later %d songs, and asked for %q", n, again)
	}
}

// "None" is only said when the cloud was asked.
func TestAnOSTThatTheCloudDoesntList(t *testing.T) {
	for _, dir := range []string{"OSTs/Animes", "OSTs/Animes/A", beats, beats + "/Album 01"} {
		cloud := beatsCloud(t, 2)
		cloud.Refuse(func(p string) (string, bool) { return "3600", p == dir })
		var s ostSearch
		if n := s.of(t.Context(), cloud); n != 0 || len(s.missing) != 1 || !strings.Contains(s.missing[0].Error(), "429") {
			t.Errorf("without %s: %d songs, %v", dir, n, s.missing)
		}
		// Alone, it is an error that has the queue try again.
		opts := PlanExtrasOptions{IncludeOST: true, Catalog: beatsCatalog}
		local := LocalDownloadOptions{DestDir: t.TempDir()}
		if n, err := DownloadExtrasOnly(t.Context(), cloud.Client, []string{"Animes/Letra A/Angel Beats"}, opts, local); n != 0 || err == nil || !strings.Contains(err.Error(), "HTTP 429") {
			t.Errorf("alone without %s: %d, %v", dir, n, err)
		}
		cloud.Refuse(nil)
		if n := s.of(t.Context(), cloud); n != 4 || len(s.missing) != 0 {
			t.Errorf("after %s: %d songs, %v", dir, n, s.missing)
		}
	}

	// Another folder that wasn't listed doesn't matter once it is found, and
	// who stops isn't told of it.
	cloud := beatsCloud(t, 2)
	cloud.Refuse(func(p string) (string, bool) { return "3600", p == "OSTs/Filmes Japoneses" })
	var s ostSearch
	if n := s.of(t.Context(), cloud); n != 4 || len(s.missing) != 0 {
		t.Errorf("%d songs, %v", n, s.missing)
	}
	cloud = beatsCloud(t, 2)
	cloud.Refuse(func(p string) (string, bool) { return "60", p == beats })
	ctx, stop := context.WithTimeout(t.Context(), time.Hour)
	time.AfterFunc(300*time.Millisecond, stop)
	if s.of(ctx, cloud); len(s.missing) != 0 {
		t.Errorf("stopped: %v", s.missing)
	}
}
