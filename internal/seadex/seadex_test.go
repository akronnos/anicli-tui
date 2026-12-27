package seadex_test

import (
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
)

const hash = "0123456789abcdef0123456789ABCDEF01234567"

func TestFind(t *testing.T) {
	want := seadex.Release{Group: "Grp", Best: true, Dual: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/12", Hash: hash, Tags: []string{"VFR"}, Files: []seadex.File{{Name: "Extras/NCOP.mkv", Size: 1}, {Name: "01.mkv", Size: 6 << 30}}}
	srv := seadextest.Serve(t, seadex.Entry{AniList: 7, Releases: []seadex.Release{want}}, seadex.Entry{AniList: 60})
	ids := make([]int64, 90)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	got, err := seadex.Find(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[60].AniList != 60 || len(got[7].Releases) != 1 {
		t.Fatalf("found %+v", got)
	}
	r := got[7].Releases[0]
	if !slices.Equal(r.Files, want.Files) || !slices.Equal(r.Tags, want.Tags) || r.Group != "Grp" || !r.Best || !r.Dual || r.Tracker != "Nyaa" || r.URL != want.URL || r.Hash != hash {
		t.Errorf("got %+v", r)
	}
	if asked := srv.Asked(); len(asked) != 3 || len(asked[0]) != 40 || len(asked[2]) != 10 {
		t.Errorf("asked %v", asked)
	}

	srv.Fail(true)
	if got, err := seadex.Find(t.Context(), ids[:1]); err == nil || !strings.Contains(err.Error(), "SeaDex: HTTP 502") || got == nil {
		t.Errorf("%v, %v", got, err)
	}
	seadex.URL = "http://127.0.0.1:1"
	if _, err := seadex.Find(t.Context(), ids[:1]); err == nil || strings.Contains(err.Error(), "alID") {
		t.Errorf("the address says nothing to people: %v", err)
	}
	if got, err := seadex.Find(t.Context(), nil); err != nil || len(got) != 0 {
		t.Errorf("nobody to ask about: %v, %v", got, err)
	}
}

func TestTarget(t *testing.T) {
	for _, c := range []struct {
		r    seadex.Release
		want string
	}{
		{seadex.Release{Tracker: "Nyaa", URL: "https://nyaa.si/view/12", Hash: hash}, "nyaa:https://nyaa.si/view/12"},
		{seadex.Release{Tracker: "Nyaa", URL: "https://elsewhere.example/view/12", Hash: hash}, "nyaa:" + hash},
		{seadex.Release{Tracker: "AnimeTosho", URL: "https://animetosho.xyz/view/2", Hash: hash}, "nyaa:" + hash},
		{seadex.Release{Tracker: "AB", URL: "/torrents.php?id=1"}, ""},
	} {
		if got := c.r.Target(); got != c.want {
			t.Errorf("%+v is %q, want %q", c.r, got, c.want)
		}
	}
	// What a private tracker has in place of the hash isn't one.
	seadextest.Serve(t, seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "Grp", Tracker: "AB", URL: "/torrents.php?id=1"}}})
	if got, err := seadex.Find(t.Context(), []int64{1}); err != nil || got[1].Releases[0].Target() != "" {
		t.Errorf("%+v, %v", got, err)
	}
}
