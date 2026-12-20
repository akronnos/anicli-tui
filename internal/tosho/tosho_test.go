package tosho

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// useServer points the package at srv for one test.
func useServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	oldSite, oldFeed := SiteURL, FeedURL
	SiteURL, FeedURL = srv.URL, srv.URL
	ResetCache()
	t.Cleanup(func() {
		SiteURL, FeedURL = oldSite, oldFeed
		ResetCache()
	})
}

// Fields as the live feed sends them (2026-12-20), including nulls.
const feedPage = `[
 {"id": 686871, "title": "[BlackRabbit] Frieren - S02 [Bluray-1080p]", "link": "https://animetosho.net/view/686871",
  "timestamp": 1788983785, "status": "complete", "is_seadex": true,
  "torrent_url": "STORAGE/torrents/dfc.torrent", "torrent_name": "[BlackRabbit] Frieren - S02",
  "info_hash": "DFCC5849A341DEBC8837ABC29533E46E89632EAB", "magnet_uri": "magnet:?xt=urn:btih:dfcc5849a341debc8837abc29533e46e89632eab",
  "seeders": 33, "leechers": 2, "torrent_downloaded_count": 6, "total_size": 3206420611, "num_files": 10,
  "nyaa_id": null, "nekobt_id": 13643311601668, "article_title": "nBT", "article_url": "https://nekobt.to/torrents/13643311601668",
  "anidb_aid": 18886, "nzb_url": "https://feed.animetosho.net/nzb/686871"},
 {"id": 609815, "title": "[SubsPlease] Sousou no Frieren (01-28) (1080p) [Batch]", "link": "https://animetosho.net/view/609815",
  "timestamp": "1760000000", "torrent_url": null, "magnet_uri": "magnet:?xt=urn:btih:1deb1dd172a50228eb8a94a9535c6d092976ee44",
  "seeders": 116, "leechers": 12, "total_size": 42198053683, "num_files": 28,
  "nyaa_id": 2114808, "article_title": "Nyaa", "anidb_aid": 17617},
 {"id": 683481, "title": "[TearSmith] Frieren S02E10", "seeders": null, "leechers": null, "total_size": 610416654,
  "nekobt_id": 10277445301255, "article_title": null, "anidb_aid": null},
 {"id": 0, "title": "broken row without id"}
]`

func TestSearchQueryDecodeSortAndCache(t *testing.T) {
	var hits atomic.Int32
	var lastQ atomic.Value
	lastQ.Store("")
	lastQuery := func() string { return lastQ.Load().(string) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		lastQ.Store(r.URL.RawQuery)
		if ua := r.Header.Get("User-Agent"); strings.Contains(strings.ToLower(ua), "anicli") {
			t.Errorf("request identifies the client: User-Agent %q", ua)
		}
		_, _ = fmt.Fprint(w, strings.ReplaceAll(feedPage, "STORAGE", "http://"+r.Host+"/storage"))
	}))
	defer srv.Close()
	useServer(t, srv)
	ctx := context.Background()

	res, err := Search(ctx, SearchOptions{Query: "frieren  aid:17617", Sort: "size-d", Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"q=frieren", "aids=17617", "order=size-d", "page=2"} {
		if !strings.Contains(lastQuery(), want) {
			t.Errorf("query %q lacks %q", lastQuery(), want)
		}
	}
	if res.Query != "frieren" || res.AniDBID != 17617 || res.Page != 2 || res.HasNextPage {
		t.Errorf("result header = %+v", res)
	}
	if len(res.Items) != 3 {
		t.Fatalf("got %d items, want 3 (row without id dropped)", len(res.Items))
	}
	br := res.Items[0]
	if br.ID != 686871 || !br.SeaDex || br.Origin != "nekoBT" || br.AniDBID != 18886 ||
		br.SizeBytes != 3206420611 || br.NumFiles != 10 || br.Seeders != 33 || br.Downloads != 6 ||
		br.InfoHash != "dfcc5849a341debc8837abc29533e46e89632eab" || br.Date.Unix() != 1788983785 {
		t.Errorf("first item decoded as %+v", br)
	}
	if br.Source() != "tosho:686871" {
		t.Errorf("Source() = %q", br.Source())
	}
	sp := res.Items[1]
	if sp.Origin != "Nyaa" || sp.TorrentURL != "" || sp.Date.Unix() != 1760000000 {
		t.Errorf("string timestamp / null torrent_url decoded as %+v", sp)
	}
	ts := res.Items[2]
	if ts.Origin != "nekoBT" || ts.Seeders != 0 || ts.ViewURL != srv.URL+"/view/683481" {
		t.Errorf("null fields decoded as %+v", ts)
	}

	// A search learns where each .torrent lives.
	if got := TorrentURL(686871); got != srv.URL+"/storage/torrents/dfc.torrent" {
		t.Errorf("TorrentURL(known) = %q", got)
	}
	if got := TorrentURL(609815); got != srv.URL+"/download/609815/torrent" {
		t.Errorf("TorrentURL(no stored torrent) = %q", got)
	}

	// Same search again: answered from memory. Seeders re-sorts the page
	// locally, so it reuses the cached date-ordered page too.
	before := hits.Load()
	again, err := Search(ctx, SearchOptions{Query: "frieren aid:17617", Sort: "size-d", Page: 2})
	if err != nil || !again.Cached || hits.Load() != before {
		t.Fatalf("repeat search: cached=%v err=%v hits %d->%d", again.Cached, err, before, hits.Load())
	}
	if _, err := Search(ctx, SearchOptions{Query: "frieren"}); err != nil {
		t.Fatal(err)
	}
	bySeeds, err := Search(ctx, SearchOptions{Query: "frieren", Sort: "seeders"})
	if err != nil || !bySeeds.Cached {
		t.Fatalf("seeders sort should reuse the cached page: cached=%v err=%v", bySeeds.Cached, err)
	}
	if strings.Contains(lastQuery(), "order=") {
		t.Errorf("seeders sort must not send an order to the feed: %q", lastQuery())
	}
	if bySeeds.Items[0].ID != 609815 || bySeeds.Items[1].ID != 686871 {
		t.Errorf("seeders order = %d, %d", bySeeds.Items[0].ID, bySeeds.Items[1].ID)
	}
	plain, _ := Search(ctx, SearchOptions{Query: "frieren"})
	if plain.Items[0].ID != 686871 {
		t.Errorf("sorting a page must not reorder the cached copy, got first %d", plain.Items[0].ID)
	}
	before = hits.Load()
	if _, err := Search(ctx, SearchOptions{Query: "frieren", Refresh: true}); err != nil || hits.Load() != before+1 {
		t.Errorf("Refresh should hit the feed: err=%v hits %d->%d", err, before, hits.Load())
	}
}

func TestSearchFullPageAndErrors(t *testing.T) {
	var mode atomic.Value
	mode.Store("full")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "full":
			var b strings.Builder
			b.WriteString("[")
			for i := 1; i <= PageSize; i++ {
				if i > 1 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"id": %d, "title": "r%d"}`, i, i)
			}
			b.WriteString("]")
			_, _ = fmt.Fprint(w, b.String())
		case "500":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "apierr":
			_, _ = fmt.Fprint(w, `{"error": "query too short"}`)
		}
	}))
	defer srv.Close()
	useServer(t, srv)

	res, err := Search(context.Background(), SearchOptions{})
	if err != nil || len(res.Items) != PageSize || !res.HasNextPage {
		t.Fatalf("full page: n=%d next=%v err=%v", len(res.Items), res.HasNextPage, err)
	}
	mode.Store("500")
	if _, err := Search(context.Background(), SearchOptions{Query: "x"}); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("HTTP 500 error = %v", err)
	}
	mode.Store("apierr")
	if _, err := Search(context.Background(), SearchOptions{Query: "y"}); err == nil || !strings.Contains(err.Error(), "query too short") {
		t.Errorf("API error = %v", err)
	}
}

func TestParseQueryAndSortNames(t *testing.T) {
	if text, aid := ParseQuery(" Sousou  AID:17617 no frieren "); text != "Sousou no frieren" || aid != 17617 {
		t.Errorf("ParseQuery = %q %d", text, aid)
	}
	if text, aid := ParseQuery("anidb:5"); text != "" || aid != 5 {
		t.Errorf("ParseQuery(anidb:) = %q %d", text, aid)
	}
	if text, aid := ParseQuery("aid:abc 86"); text != "aid:abc 86" || aid != 0 {
		t.Errorf("ParseQuery(bad aid) = %q %d", text, aid)
	}
	for in, want := range map[string]string{"": "", "recentes": "", "seeds": "seeders", "size": "size-d", "size-a": "size-a", "old": "date-a"} {
		if got := NormalizeSort(in); got != want {
			t.Errorf("NormalizeSort(%q) = %q, want %q", in, got, want)
		}
	}
	if SortLabel("seeders") != "Seeders (pág.)" || SortLabel("") != "Recentes" {
		t.Errorf("SortLabel mismatch")
	}
}

func TestResolveIDFetchTorrentAndMagnet(t *testing.T) {
	var detailHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/view/frieren-10-1080p.n2090652":
			http.Redirect(w, r, "/view/600233", http.StatusMovedPermanently)
		case r.URL.Path == "/view/served-directly.d42":
			_, _ = fmt.Fprint(w, `<html><a href="/download/777/torrent" class="dllink">Torrent</a></html>`)
		case r.URL.Path == "/view/elsewhere.n1":
			http.Redirect(w, r, "/search?q=x", http.StatusFound)
		case r.URL.Path == "/download/600233/torrent":
			http.Redirect(w, r, "/storage/600233.torrent", http.StatusFound)
		case r.URL.Path == "/storage/600233.torrent":
			_, _ = fmt.Fprint(w, "d8:announce0:e")
		case r.URL.Path == "/json" && r.URL.Query().Get("show") == "torrent":
			detailHits.Add(1)
			_, _ = fmt.Fprintf(w, `{"id": %s, "title": "Detail title", "magnet_uri": "magnet:?xt=urn:btih:abc",
				"files": [{"filename": "Extras/NCOP.mkv", "size": 51632422}, {"name": "ep01.mkv", "size": "856427723"}]}`,
				r.URL.Query().Get("id"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	useServer(t, srv)
	ctx := context.Background()

	if id, err := ResolveID(ctx, nil, "https://animetosho.org/view/frieren-10-1080p.n2090652"); err != nil || id != 600233 {
		t.Errorf("ResolveID(redirect) = %d, %v", id, err)
	}
	if id, err := ResolveID(ctx, nil, "https://animetosho.net/view/served-directly.d42"); err != nil || id != 777 {
		t.Errorf("ResolveID(page) = %d, %v", id, err)
	}
	if _, err := ResolveID(ctx, nil, "https://animetosho.org/view/elsewhere.n1"); err == nil {
		t.Errorf("ResolveID should reject a redirect that is not a release")
	}
	if _, err := ResolveID(ctx, nil, "https://animetosho.org/view/missing.n2"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("ResolveID(404) = %v", err)
	}

	body, from, err := FetchTorrent(ctx, nil, 600233)
	if err != nil || string(body) != "d8:announce0:e" || from != srv.URL+"/download/600233/torrent" {
		t.Errorf("FetchTorrent = %q from %q, %v", body, from, err)
	}
	// A stored copy learned from search that has since moved: the site's
	// download endpoint is tried next.
	remember([]Item{{ID: 600233, TorrentURL: srv.URL + "/storage/gone.torrent", Magnet: "magnet:?xt=urn:btih:known", Title: "Known"}})
	if body, from, err = FetchTorrent(ctx, nil, 600233); err != nil || string(body) != "d8:announce0:e" || from != srv.URL+"/download/600233/torrent" {
		t.Errorf("FetchTorrent after a moved copy = %q from %q, %v", body, from, err)
	}

	if mag, title, err := Magnet(ctx, nil, 600233); err != nil || mag != "magnet:?xt=urn:btih:known" || title != "Known" || detailHits.Load() != 0 {
		t.Errorf("Magnet(known) = %q %q %v (detail hits %d)", mag, title, err, detailHits.Load())
	}
	if mag, title, err := Magnet(ctx, nil, 31337); err != nil || mag != "magnet:?xt=urn:btih:abc" || title != "Detail title" || detailHits.Load() != 1 {
		t.Errorf("Magnet(details) = %q %q %v (detail hits %d)", mag, title, err, detailHits.Load())
	}
	d, err := FetchDetails(ctx, nil, 99)
	if err != nil || len(d.Files) != 2 || d.Files[0].Path != "Extras/NCOP.mkv" || d.Files[1].Path != "ep01.mkv" || d.Files[1].Size != 856427723 {
		t.Errorf("FetchDetails = %+v, %v", d, err)
	}
}
