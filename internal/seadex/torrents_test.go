package seadex_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
)

func TestTorrents(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("ANICLI_CACHE_DIR", cache)
	h := func(i int) string { return fmt.Sprintf("%040x", i) }
	srv := seadextest.Serve(t,
		seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "A", Best: true, Hash: h(1), Tags: []string{"VFR"}}, {Group: "B", Hash: h(2), Tags: []string{"Deband Required"}}}},
		seadex.Entry{AniList: 2, Releases: []seadex.Release{{Group: "B", Best: true, Dual: true, Hash: h(2), Tags: []string{"Deband Required", "HDR"}}}}, // one torrent for two seasons
	)
	var hashes []string
	for i := range 60 {
		hashes = append(hashes, strings.ToUpper(h(i)))
	}
	got, err := seadex.Torrents(t.Context(), append(hashes, "", "no hash", h(1)))
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	if a, b := got[h(1)], got[h(2)]; !a.Best || a.Dual || a.Deband() || !b.Best || !b.Dual || !b.Deband() || !slices.Equal(b.Tags, []string{"Deband Required", "HDR"}) {
		t.Errorf("%+v, %+v", a, b)
	}
	if asked := srv.AskedTorrents(); len(asked) != 3 || len(asked[0]) != 25 || len(asked[2]) != 10 {
		t.Errorf("asked %v", asked)
	}

	// What was told is known from then on, also that SeaDex doesn't have one.
	srv.Fail(true)
	if got, err := seadex.Torrents(t.Context(), hashes[:3]); err != nil || len(got) != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := seadex.Torrents(t.Context(), []string{h(2), h(99)}); err == nil || !got[h(2)].Deband() {
		t.Errorf("nothing is known of the second: %+v, %v", got, err)
	}
	if n := len(srv.AskedTorrents()); n != 1 {
		t.Errorf("asked %d times", n)
	}
	// It isn't waited for again and again.
	srv.Fail(false)
	if _, err := seadex.Torrents(t.Context(), []string{h(99)}); err == nil || len(srv.AskedTorrents()) != 0 {
		t.Errorf("asked again at once: %v", err)
	}

	// After some days it is asked again, and what it said counts if it's silent.
	p := filepath.Join(cache, "seadex_torrents.json")
	raw, _ := os.ReadFile(p)
	year := strings.Split(strings.Split(string(raw), `"at":"`)[1], "-")[0]
	old := strings.ReplaceAll(string(raw), `"at":"`+year, `"at":"2019`)
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	other := seadextest.Serve(t, seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "A", Hash: h(1)}}})
	other.Fail(true)
	if got, err := seadex.Torrents(t.Context(), hashes[:3]); err != nil || !got[h(2)].Deband() || len(other.AskedTorrents()) != 1 {
		t.Errorf("%+v, %v", got, err)
	}
	last := seadextest.Serve(t, seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "A", Hash: h(1)}}})
	if got, err := seadex.Torrents(t.Context(), hashes[:3]); err != nil || len(got) != 1 || got[h(1)].Best || len(last.AskedTorrents()) != 1 {
		t.Errorf("it changed its mind: %+v, %v", got, err)
	}
	if got, err := seadex.Torrents(t.Context(), nil); err != nil || len(got) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestSays(t *testing.T) {
	for _, c := range []struct {
		says  seadex.Says
		want  string
		place int
	}{
		{seadex.Says{Best: true}, "SeaDex: Best", 0},
		{seadex.Says{}, "SeaDex: Alt", 1},
		{seadex.Says{Best: true, Dual: true, Tags: []string{"VFR", "New Tag", "Deband Recommended"}}, "SeaDex: Best, Deband recommended, VFR, New Tag, dual audio", 0},
		{seadex.Says{Best: true, Tags: []string{"Broken"}}, "SeaDex: Best, broken", 2},
		{seadex.Says{Tags: []string{"Incomplete", "Deband Required"}}, "SeaDex: Alt, incomplete, Deband required", 3},
	} {
		if got := c.says.String(); got != c.want || c.says.Place() != c.place {
			t.Errorf("%+v: %q in place %d, want %q in %d", c.says, got, c.says.Place(), c.want, c.place)
		}
	}
}
