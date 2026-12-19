package anitsu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorldsubPublicClientListPaginatedScanProbeAndRangeDownload(t *testing.T) {
	const payloadBytes = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var sawCookie atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			sawCookie.Store(true)
		}
		if r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/0:/":
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = io.WriteString(w, "OK")
				return
			case "/0:/Seitokai ni mo Ana wa Aru! [TV]/":
				var req gdiListRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if req.PageIndex == 0 {
					tok := "page2"
					_ = json.NewEncoder(w).Encode(gdiListResponse{
						NextPageToken: &tok,
						CurPageIndex:  0,
						Data: struct {
							Files []gdiFile `json:"files"`
						}{
							Files: []gdiFile{
								{
									Name:          "ep01.mkv",
									MimeType:      "video/x-matroska",
									Size:          json.RawMessage(`"36"`),
									FileExtension: "mkv",
								},
								{
									Name:     "Extras",
									MimeType: "application/vnd.google-apps.folder",
								},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(gdiListResponse{
					NextPageToken: nil,
					CurPageIndex:  1,
					Data: struct {
						Files []gdiFile `json:"files"`
					}{
						Files: []gdiFile{
							{
								Name:          "ep02.mkv",
								MimeType:      "video/x-matroska",
								Size:          json.RawMessage(`36`),
								FileExtension: "mkv",
							},
						},
					},
				})
				return
			case "/0:/Seitokai ni mo Ana wa Aru! [TV]/Extras/":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(gdiListResponse{
					Data: struct {
						Files []gdiFile `json:"files"`
					}{
						Files: []gdiFile{
							{
								Name:          "NCOP.mkv",
								MimeType:      "video/x-matroska",
								Size:          json.RawMessage(`"36"`),
								FileExtension: "mkv",
							},
						},
					},
				})
				return
			case "/0:/Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv/":
				// GDI returns literal "OK" when listing a file path with trailing slash.
				w.Header().Set("Content-Type", "text/plain")
				_, _ = io.WriteString(w, "OK")
				return
			default:
				http.NotFound(w, r)
				return
			}
		}

		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/0:/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<html><body>GDI SPA</body></html>")
				return
			case "/0:/ProtectedFolder":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<html><body>GDI Folder SPA</body></html>")
				return
			case "/0:/Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv":
				rng := r.Header.Get("Range")
				switch rng {
				case "bytes=0-0":
					w.Header().Set("Content-Range", "bytes 0-0/36")
					w.WriteHeader(http.StatusPartialContent)
					_, _ = io.WriteString(w, payloadBytes[:1])
				case "bytes=10-19":
					w.Header().Set("Content-Range", "bytes 10-19/36")
					w.WriteHeader(http.StatusPartialContent)
					_, _ = io.WriteString(w, payloadBytes[10:20])
				default:
					_, _ = io.WriteString(w, payloadBytes)
				}
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewPublicClient("")
	c.SetWorldsubBase(srv.URL)
	if !c.IsPublicOnly() {
		t.Fatalf("expected NewPublicClient to report IsPublicOnly() = true")
	}

	ctx := context.Background()

	// Private Anitsu API calls must fail cleanly without hitting the network when public-only
	// against an Anitsu base URL; Worldsub bases route relative paths to /0:/<path>/.
	anitsuPublic := NewPublicClient("https://nuvem.twicestans.moe")
	if _, err := anitsuPublic.List(ctx, "Animes/Letra A"); err != ErrUnauthorized {
		t.Fatalf("expected ErrUnauthorized on Anitsu private path with public client, got %v", err)
	}
	directWorldsub := NewPublicClient(srv.URL)
	if dl, err := directWorldsub.List(ctx, "Seitokai ni mo Ana wa Aru! [TV]"); err != nil || len(dl.Files) != 3 {
		t.Fatalf("expected relative path against Worldsub base URL to list 3 files, got dl=%+v err=%v", dl, err)
	}

	// Protected GDI root /0:/ returns error on List and HTML error on Probe.
	if _, err := c.List(ctx, "worldsub:/0:"); err == nil {
		t.Fatalf("expected List(worldsub:/0:) on OK-only root to return error")
	}
	if _, err := c.Probe(ctx, "worldsub:/0:/ProtectedFolder"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "pasta") {
		t.Fatalf("expected HTML Probe error on folder, got %v", err)
	}

	// Paginated folder listing via GDI URL input.
	dirURL := srv.URL + "/0:/Seitokai%20ni%20mo%20Ana%20wa%20Aru!%20%5BTV%5D/"
	listing, err := c.List(ctx, dirURL)
	if err != nil {
		t.Fatalf("List(%q) error = %v", dirURL, err)
	}
	if listing.Path != "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]" || len(listing.Files) != 3 {
		t.Fatalf("unexpected paginated listing: %+v", listing)
	}
	if listing.Files[0].Size != 36 || !listing.Files[1].IsDirectory || listing.Files[2].Size != 36 {
		t.Fatalf("unexpected GDI decoded files: %+v", listing.Files)
	}

	// Recursive scan finds both root episodes and Extras/NCOP.mkv.
	scanned, err := c.ScanFolder(ctx, "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]", nil)
	if err != nil {
		t.Fatalf("ScanFolder error = %v", err)
	}
	if len(scanned) != 3 {
		t.Fatalf("expected 3 recursive files, got %+v", scanned)
	}

	// Direct file URL: List fails ("OK"), ResolveTargets falls through cleanly to Probe.
	fileTarget := "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv"
	resolved, err := c.ResolveTargets(ctx, []string{fileTarget}, nil)
	if err != nil {
		t.Fatalf("ResolveTargets(file) error = %v", err)
	}
	if len(resolved) != 1 || resolved[0].RemotePath != fileTarget || resolved[0].Size != 36 {
		t.Fatalf("unexpected ResolveTargets result: %+v", resolved)
	}

	// Byte-range download verifies 206 Partial Content slice and zero Cookie leakage.
	resp, err := c.OpenDownload(ctx, fileTarget, 10, 19)
	if err != nil {
		t.Fatalf("OpenDownload error = %v", err)
	}
	gotBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(gotBytes) != "ABCDEFGHIJ" {
		t.Fatalf("Range 10-19 got %q, want ABCDEFGHIJ", string(gotBytes))
	}
	if sawCookie.Load() {
		t.Fatalf("World Cloud client leaked Cookie header")
	}
}

// Search hits can sit anywhere in the drive, so their paths must come from the
// index's /0:id2path, as its own web app does, not from the drive root plus the
// item's name.
func TestWorldsubSearchResolvesNestedHitPaths(t *testing.T) {
	// Answers as the Google Drive Index worker (2.3.7) does: "/<drive>:" plus the
	// encodeURIComponent'd names joined by "/", folders ending in "/".
	indexPaths := map[string]string{
		"enc-folder": "/0:/Letra%20N/No%20Game%20No%20Life/",
		"enc-ep":     "/0:/Letra%20N/No%20Game%20No%20Life/%5BAnitsu%5D%20NGNL%20-%2001%20(BD).mkv",
		"enc-top":    "/0:/No%20Game%20No%20Life%20Zero/",
		"enc-broken": "/undefined:undefined",
	}
	var id2pathCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/0:search":
			_, _ = io.WriteString(w, `{"nextPageToken":null,"curPageIndex":0,"data":{"files":[
				{"id":"enc-folder","name":"No Game No Life","mimeType":"application/vnd.google-apps.folder"},
				{"id":"enc-top","name":"No Game No Life Zero","mimeType":"application/vnd.google-apps.folder"},
				{"id":"enc-gone","name":"No Game No Life OST","mimeType":"application/vnd.google-apps.folder"},
				{"id":"enc-broken","name":"NGNL Extras","mimeType":"application/vnd.google-apps.folder"},
				{"id":"enc-ep","name":"[Anitsu] NGNL - 01 (BD).mkv","mimeType":"video/x-matroska","size":"36"}]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/0:id2path":
			id2pathCalls.Add(1)
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			p, ok := indexPaths[req.ID]
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"Request Failed or Path Not Found","error":"not found"}`)
				return
			}
			_, _ = io.WriteString(w, `{"path": "`+p+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewPublicClient("")
	c.SetWorldsubBase(srv.URL)
	res, err := c.Search(context.Background(), "No Game No Life")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	want := []SearchResult{
		{Name: "No Game No Life", Path: "worldsub:/0:/Letra N/No Game No Life", Kind: "pasta"},
		{Name: "No Game No Life Zero", Path: "worldsub:/0:/No Game No Life Zero", Kind: "pasta"},
		// The index could not place these two: they keep the drive-root guess.
		{Name: "No Game No Life OST", Path: "worldsub:/0:/No Game No Life OST", Kind: "pasta"},
		{Name: "NGNL Extras", Path: "worldsub:/0:/NGNL Extras", Kind: "pasta"},
		{Name: "[Anitsu] NGNL - 01 (BD).mkv", Path: "worldsub:/0:/Letra N/No Game No Life/[Anitsu] NGNL - 01 (BD).mkv", Kind: "arquivo"},
	}
	if len(res.Results) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(res.Results), len(want), res.Results)
	}
	for i := range want {
		if res.Results[i] != want[i] {
			t.Errorf("result %d = %+v, want %+v", i, res.Results[i], want[i])
		}
	}
	if id2pathCalls.Load() < int32(len(want)) {
		t.Errorf("id2path called %d times, want one lookup per hit (%d)", id2pathCalls.Load(), len(want))
	}
}
