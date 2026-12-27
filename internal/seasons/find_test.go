package seasons

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"anicli-tui/internal/seasons/seasonstest"
)

func TestSearch(t *testing.T) {
	requests, fail := aniList(t)
	fail.Store(1) // busy: asked again
	found, err := Search(t.Context(), "  re:zero 3rd season ")
	if err != nil || len(found) == 0 {
		t.Fatalf("%v, err %v", found, err)
	}
	i := slices.IndexFunc(found, func(a Anime) bool { return a.MALID == 54857 })
	if i < 0 {
		t.Fatalf("the season isn't among %+v", found)
	}
	a := found[i]
	if a.AniList != seasonstest.AniList(54857) || a.Title != "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season" || a.Episodes != 16 || a.Year != 2024 || a.Month == 0 ||
		a.Image == "" || !a.Series() || a.Film() || a.Titles()[0] != a.Title {
		t.Fatalf("%+v", a)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("%d requests", n)
	}

	if found, err := Search(t.Context(), "no such anime"); err != nil || len(found) != 0 {
		t.Fatalf("%v, err %v", found, err)
	}
	before := requests.Load()
	if _, err := Search(t.Context(), "  "); err == nil || requests.Load() != before {
		t.Fatalf("a search for nothing: err %v, %d requests", err, requests.Load()-before)
	}
	fail.Store(10)
	if _, err := Search(t.Context(), "zero"); err == nil {
		t.Fatal("a site that stays busy gave no error")
	}
}

func TestFamily(t *testing.T) {
	requests, fail := aniList(t)
	of := func(id int64) []Anime {
		t.Helper()
		found, at, err := Family(t.Context(), id)
		if err != nil || time.Since(at) > time.Minute {
			t.Fatalf("%d: err %v, as of %v", id, err, at)
		}
		return found
	}
	found := of(9617) // K-ON!'s film
	if len(found) < 3 || found[0].MALID != 9617 || !found[0].Film() || found[0].Series() {
		t.Fatalf("%+v", found)
	}
	for _, id := range []int64{5680, 7791} {
		if n := len(slices.DeleteFunc(slices.Clone(found), func(a Anime) bool { return a.MALID != id })); n != 1 {
			t.Fatalf("season %d is there %d times", id, n)
		}
	}
	seasons := slices.DeleteFunc(slices.Clone(found), func(a Anime) bool { return a.MALID != 5680 && a.MALID != 7791 })
	slices.SortFunc(seasons, func(a, b Anime) int {
		if a.Before(b) {
			return -1
		}
		return 1
	})
	if seasons[0].MALID != 5680 || seasons[0].Before(seasons[0]) || (Anime{}).Before(seasons[1]) {
		t.Fatalf("order: %+v", seasons)
	}

	before := requests.Load()
	if again := of(9617); len(again) != len(found) || requests.Load() != before {
		t.Fatalf("%d of %d, %d requests: it was known", len(again), len(found), requests.Load()-before)
	}
	if none := of(999_999); len(none) != 0 {
		t.Fatalf("an unknown anime: %+v", none)
	}
	before = requests.Load()
	if none, _, err := Family(t.Context(), 0); len(none) != 0 || err != nil || requests.Load() != before {
		t.Fatalf("no number: %+v, err %v", none, err)
	}

	// What is old is asked again, and still told when nobody answers.
	cache := loadCache()
	for id, f := range cache {
		f.At -= int64((foundTTL + time.Hour).Seconds())
		cache[id] = f
	}
	raw, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fail.Store(100)
	old, at, err := Family(t.Context(), 9617)
	if err == nil || len(old) != len(found) || time.Since(at) < foundTTL {
		t.Fatalf("%d members as of %v, err %v", len(old), at, err)
	}
	fail.Store(0)
	if again := of(9617); len(again) != len(found) {
		t.Fatalf("%+v", again)
	}
}

func TestByMAL(t *testing.T) {
	requests, fail := aniList(t)
	ids := []int64{5680, 7791}
	for i := range int64(60) {
		ids = append(ids, 9_000_000+i) // nobody has these
	}
	fail.Store(1) // it is asked again
	got, err := ByMAL(t.Context(), ids)
	if err != nil || len(got) != 2 || requests.Load() != 3 {
		t.Fatalf("%+v, %v, after %d requests", got, err, requests.Load())
	}
	if a := got[5680]; a.AniList != seasonstest.AniList(5680) || a.Minutes != seasonstest.Minutes || a.Title != "K-ON!" {
		t.Errorf("%+v", a)
	}
	APIURL = "http://127.0.0.1:1"
	if got, err := ByMAL(t.Context(), ids); err == nil || got == nil {
		t.Errorf("%v, %v", got, err)
	}
	if got, err := ByMAL(t.Context(), nil); err != nil || len(got) != 0 {
		t.Errorf("nobody to ask about: %v, %v", got, err)
	}
}
