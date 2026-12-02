package catalog

import "testing"

func TestNormalizeAndSearch(t *testing.T) {
	if got := Normalize("Re:Zero"); got != "rezero" {
		t.Fatalf("Normalize(Re:Zero) = %q", got)
	}
	if got := Normalize("Ação & Aventura!"); got != "acaoaventura" {
		t.Fatalf("Normalize(Ação & Aventura!) = %q", got)
	}

	entries := []Entry{
		{ID: 1, Name: "Radiant", Title: "Radiant", Path: "Animes/Letra R"},
		{ID: 2, Name: "Re-Kan", Title: "Re-Kan", Path: "Animes/Letra R"},
		{ID: 3, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Image: "https://cdn.example/rezero.jpg"},
		{ID: 4, Name: "Naruto", Title: "Naruto", Path: "Animes/Letra N", Image: "https://cdn.example/naruto.jpg"},
	}
	hits := Search(entries, "re:zero")
	if len(hits) != 1 || hits[0].ID != 3 {
		t.Fatalf("Search(re:zero) = %+v", hits)
	}

	matched := MatchCovers(entries, []string{
		"Animes/Letra N/Naruto/Season 1/ep01.mkv",
		"Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu/ep01.mkv",
	})
	if len(matched) != 2 {
		t.Fatalf("MatchCovers len = %d, want 2: %+v", len(matched), matched)
	}
	if matched["Animes/Letra N/Naruto"].ID != 4 {
		t.Fatalf("wrong Naruto cover match: %+v", matched)
	}
}

func TestMergeSearchDeduplicatesAndOrdersExactBeforeApprox(t *testing.T) {
	yr := int64(2016)
	local := []Entry{
		{ID: 3, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero", Year: &yr},
	}
	server := []ServerHit{
		{Name: "Re-Zero", Path: "Animes/Letra R/Re-Zero", Kind: "anime"},   // dup of local
		{Name: "Re:Zero Mangá", Path: "Mangas/Re-Zero", Kind: "manga"},     // exact non-anime server hit
		{Name: "Radiant", Path: "Animes/Letra R/Radiant", Kind: "anime"},   // approx server hit
	}
	hits := MergeSearch("re:zero", local, server)
	if len(hits) != 3 {
		t.Fatalf("expected 3 deduplicated hits, got %d: %+v", len(hits), hits)
	}
	if hits[0].Path != "Animes/Letra R/Re-Zero" || hits[0].Approx || hits[0].Year == nil {
		t.Fatalf("hit[0] unexpected: %+v", hits[0])
	}
	if hits[1].Path != "Mangas/Re-Zero" || hits[1].Approx || hits[1].Kind != "manga" {
		t.Fatalf("hit[1] unexpected: %+v", hits[1])
	}
	if hits[2].Path != "Animes/Letra R/Radiant" || !hits[2].Approx {
		t.Fatalf("hit[2] expected approx Radiant, got: %+v", hits[2])
	}
}
