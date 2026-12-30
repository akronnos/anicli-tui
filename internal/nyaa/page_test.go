package nyaa_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"anicli-tui/internal/nyaa"
)

// As a page was on 2026-12-29, without what surrounds it.
const page = `<html><body><div class="panel panel-success">
	<div class="panel-heading"><h3 class="panel-title">
			[SoM] Cowboy Bebop [v3] &amp; more [Dual Audio]
		</h3></div>
	<div class="panel-body">
		<div class="row"><div class="col-md-1">Category:</div><div class="col-md-5"><a href="/?c=1_0">Anime</a> - <a href="/?c=1_2">English-translated</a></div>
			<div class="col-md-1">Date:</div><div class="col-md-5" data-timestamp="1701867217">2023-12-06 12:53 UTC</div></div>
		<div class="row"><div class="col-md-1">Submitter:</div><div class="col-md-5"><a class="text-default" href="/user/x">x</a></div>
			<div class="col-md-1">Seeders:</div><div class="col-md-5"><span style="color: green;">77</span></div></div>
		<div class="row"><div class="col-md-1">Information:</div><div class="col-md-5">No information.</div>
			<div class="col-md-1">Leechers:</div><div class="col-md-5"><span style="color: red;">36</span></div></div>
		<div class="row"><div class="col-md-1">File size:</div><div class="col-md-5">210.6 GiB</div>
			<div class="col-md-1">Completed:</div><div class="col-md-5">3940</div></div>
		<div class="row"><div class="col-md-offset-6 col-md-1">Info hash:</div><div class="col-md-5"><kbd>DB5F8030511DA8A9A59FE78C939B96415B6D3894</kbd></div></div>
	</div></div>
	<div class="panel panel-default"><h3 class="panel-title">File list</h3></div></body></html>`

func TestPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/view/7000":
			_, _ = w.Write([]byte(page))
		case "/view/8000":
			_, _ = w.Write([]byte("<html><body>Something else</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	it, err := nyaa.Page(t.Context(), "7000", nyaa.MetaOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "[SoM] Cowboy Bebop [v3] & more [Dual Audio]" || it.Seeders != 77 || it.Leechers != 36 || it.SizeBytes>>30 != 210 ||
		it.InfoHash != "db5f8030511da8a9a59fe78c939b96415b6d3894" || it.Date.Unix() != 1701867217 || it.ViewURL != srv.URL+"/view/7000" {
		t.Errorf("%+v", it)
	}
	for _, source := range []string{"8000", "9000", "magnet:?xt=urn:btih:db5f8030511da8a9a59fe78c939b96415b6d3894"} {
		if it, err := nyaa.Page(t.Context(), source, nyaa.MetaOptions{BaseURL: srv.URL}); !errors.Is(err, nyaa.ErrNoPage) {
			t.Errorf("%s: %+v, %v", source, it, err)
		}
	}
}
