package catalog

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"anicli-tui/internal/config"
)

func TestLargeImageURL(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"https://cdn.myanimelist.net/images/anime/1015/138006.jpg", "https://cdn.myanimelist.net/images/anime/1015/138006l.jpg", true},
		{" https://cdn.myanimelist.net/images/anime/12/76049.webp ", "https://cdn.myanimelist.net/images/anime/12/76049l.webp", true},
		{"https://cdn.myanimelist.net/images/anime/1015/138006.jpg?s=x", "https://cdn.myanimelist.net/images/anime/1015/138006l.jpg?s=x", true},
		{"https://cdn.myanimelist.net/images/anime/1015/138006l.jpg", "", false}, // already large
		{"https://cdn.myanimelist.net/images/anime/1015/138006t.jpg", "", false}, // a sized variant
		{"https://cdn.myanimelist.net/r/50x70/images/anime/1015/138006.jpg", "", false},
		{"https://cdn.myanimelist.net/images/anime/1015/138006", "", false},
		{"https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx154587-n1fmjRv4JQUd.jpg", "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx154587-n1fmjRv4JQUd.jpg", true},
		{"https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx154587-n1fmjRv4JQUd.jpg", "", false},
		{"https://media.kitsu.app/anime/poster_images/1/original.jpg", "", false},
		{"https://example.com/images/anime/1/2.jpg", "", false},
		{"", "", false},
		{"::", "", false},
	}
	for _, c := range cases {
		got, ok := LargeImageURL(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("LargeImageURL(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchCoverBytesLargePrefersTheBigRenditionAndFallsBack(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	var mu sync.Mutex
	hits := map[string]int{}
	served := map[string]string{
		"https://cdn.myanimelist.net/images/anime/1/10l.jpg":         "large-10",
		"https://cdn.myanimelist.net/images/anime/1/10.jpg":          "medium-10",
		"https://cdn.myanimelist.net/images/anime/2/20.jpg":          "medium-20", // no large one
		"https://media.kitsu.app/anime/poster_images/3/original.jpg": "kitsu-30",
	}
	old := imageClient
	imageClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		hits[r.URL.String()]++
		mu.Unlock()
		body, ok := served[r.URL.String()]
		status := http.StatusOK
		if !ok {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
	})}
	t.Cleanup(func() { imageClient = old })
	ctx := context.Background()

	e10 := Entry{ID: 10, Image: "https://cdn.myanimelist.net/images/anime/1/10.jpg"}
	for i := 0; i < 2; i++ {
		data, name, err := FetchCoverBytesLarge(ctx, e10)
		if err != nil || string(data) != "large-10" || name != "cover.jpg" {
			t.Fatalf("large cover = %q, %q, %v", data, name, err)
		}
	}
	if hits["https://cdn.myanimelist.net/images/anime/1/10l.jpg"] != 1 || hits["https://cdn.myanimelist.net/images/anime/1/10.jpg"] != 0 {
		t.Fatalf("the large cover must be fetched once and then cached: %v", hits)
	}
	if _, err := os.Stat(filepath.Join(config.CoversCacheDir(), "10-l.jpg")); err != nil {
		t.Fatalf("large cover not cached apart: %v", err)
	}
	// The regular rendition keeps its own cache entry.
	if data, _, err := FetchCoverBytes(ctx, e10); err != nil || string(data) != "medium-10" {
		t.Fatalf("medium cover = %q, %v", data, err)
	}

	// No large rendition: the regular one.
	e20 := Entry{ID: 20, Image: "https://cdn.myanimelist.net/images/anime/2/20.jpg"}
	if data, _, err := FetchCoverBytesLarge(ctx, e20); err != nil || string(data) != "medium-20" {
		t.Fatalf("fallback cover = %q, %v", data, err)
	}
	// Artwork on other hosts is fetched as is.
	e30 := Entry{ID: 30, Image: "https://media.kitsu.app/anime/poster_images/3/original.jpg"}
	if data, _, err := FetchCoverBytesLarge(ctx, e30); err != nil || string(data) != "kitsu-30" {
		t.Fatalf("kitsu cover = %q, %v", data, err)
	}
	if hits["https://cdn.myanimelist.net/images/anime/2/20l.jpg"] != 1 {
		t.Fatalf("expected one try of the missing large cover: %v", hits)
	}

	// A cancelled request does not fall back to another download.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	e40 := Entry{ID: 40, Image: "https://cdn.myanimelist.net/images/anime/4/40.jpg"}
	if _, _, err := FetchCoverBytesLarge(cctx, e40); err == nil {
		t.Fatal("expected the cancellation error")
	}
}
