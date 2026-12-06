package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorldsubCatalogCrawlCacheAndCoverMatching(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/wp-json/wp/v2/series":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-WP-TotalPages", "2")
			page := r.URL.Query().Get("page")
			if page == "1" {
				_ = json.NewEncoder(w).Encode([]wpSeriesPost{
					{
						ID:   101,
						Slug: "seitokai-ni-mo-ana-wa-aru",
						Link: srv.URL + "/serie/seitokai-ni-mo-ana-wa-aru/",
						Title: struct {
							Rendered string `json:"rendered"`
						}{Rendered: "Seitokai ni mo Ana wa Aru!"},
					},
					{
						ID:   202,
						Slug: "tensei-ken",
						Link: srv.URL + "/serie/tensei-ken/",
						Title: struct {
							Rendered string `json:"rendered"`
						}{Rendered: "Tensei Shitara Ken Deshita&#8217;s Tale"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]wpSeriesPost{
				{
					ID:   303,
					Slug: "no-cloud-links",
					Link: srv.URL + "/serie/no-cloud-links/",
					Title: struct {
						Rendered string `json:"rendered"`
					}{Rendered: "Sem Nuvem"},
				},
			})
			return

		case r.URL.Path == "/serie/seitokai-ni-mo-ana-wa-aru/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `
				<html><head><meta property="og:image" content="https://worldfansub.xyz/wp-content/uploads/logo.png"></head>
				<body>
					<img src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx171234-cover.jpg">
					<a href="https://cloud.worldsub.workers.dev/0:/Seitokai%20ni%20mo%20Ana%20wa%20Aru!%20%5BTV%5D/">Baixar</a>
					<a href="https://cloud.worldsub.workers.dev/download.aspx?file=abc">Ignore</a>
				</body></html>`)
			return

		case r.URL.Path == "/serie/tensei-ken/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `
				<html><head><meta property="og:image" content="https://worldfansub.xyz/wp-content/uploads/tensei-poster.jpg"></head>
				<body>
					<a href="https://cloud.worldsub.workers.dev/0:/Tensei%20Shitara%20Ken%20Deshita/S01/">S01</a>
					<a href="https://cloud.worldsub.workers.dev/0:/Tensei%20Shitara%20Ken%20Deshita/S02/">S02</a>
				</body></html>`)
			return

		case r.URL.Path == "/serie/no-cloud-links/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>Sem links ainda</body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	entries, err := LoadOrFetchWorldsubFrom(context.Background(), srv.URL, true, nil)
	if err != nil {
		t.Fatalf("LoadOrFetchWorldsubFrom error = %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 World Cloud entries (1 + 2 seasons, ignoring missing/download.aspx), got %d: %+v", len(entries), entries)
	}

	var foundSeitokai bool
	for _, e := range entries {
		if e.ID >= 0 {
			t.Fatalf("expected negative World Cloud Entry ID to avoid cover cache collisions, got %d (%+v)", e.ID, e)
		}
		if e.Folder() == "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]" {
			foundSeitokai = true
			if e.Image != "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx171234-cover.jpg" {
				t.Fatalf("unexpected AniList cover URL: %q", e.Image)
			}
		}
		if strings.Contains(e.Folder(), "Tensei Shitara Ken Deshita") {
			if len(e.AltTitles) == 0 || !strings.Contains(e.AltTitles[0], "’") {
				t.Fatalf("expected HTML entity unescaped alt title on multi-season entry: %+v", e)
			}
			if e.Image != "https://worldfansub.xyz/wp-content/uploads/tensei-poster.jpg" {
				t.Fatalf("expected og:image fallback poster, got %q", e.Image)
			}
		}
	}
	if !foundSeitokai {
		t.Fatalf("missing Seitokai entry in %+v", entries)
	}

	// Verify cache round-trip and stale fallback.
	cached, ok := LoadWorldsubCache(time.Hour)
	if !ok || len(cached) != len(entries) {
		t.Fatalf("LoadWorldsubCache failed: ok=%v len=%d", ok, len(cached))
	}

	matched := MatchCovers(entries, []string{"worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv"})
	if len(matched) != 1 {
		t.Fatalf("expected MatchCovers to match World Cloud episode path, got %+v", matched)
	}

	hits := Search(entries, "Seitokai")
	if len(hits) != 1 || hits[0].Folder() != "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]" {
		t.Fatalf("unexpected World Cloud catalog Search result: %+v", hits)
	}
}
