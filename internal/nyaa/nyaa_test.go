package nyaa_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func TestExtractCleanAnimeTitleAndCatalogMatch(t *testing.T) {
	cases := map[string]string{
		"[SubsPlease] Sousou no Frieren - 05 (1080p) [A1B2C3D4].mkv":                               "Sousou no Frieren",
		"[Judas] Re Zero kara Hajimeru Isekai Seikatsu (Season 1-3) [1080p][HEVC x265 10bit].mkv":  "Re Zero kara Hajimeru Isekai Seikatsu",
		"[EMBER] Dandadan S01E01-E12 [1080p HEVC Dual Audio]":                                      "Dandadan",
		"(Hi10) Cowboy Bebop (BD 1080p)":                                                           "Cowboy Bebop",
		"86 Eighty-Six [BDRip 1080p]":                                                              "86 Eighty-Six",
		"Dr.STONE.S01E02.1080p.BluRay.Opus2.0.x265-FLE.mkv":                                        "Dr STONE",
		"When.They.Cry.Higurashi.S03.1080p.BluRay.x265-Y":                                          "When They Cry Higurashi S03",
		"[akronnos] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season (BDRip 1080p HEVC FLAC DUAL)": "Re Zero kara Hajimeru Isekai Seikatsu 3rd Season",
	}
	for in, want := range cases {
		if got := nyaa.ExtractCleanAnimeTitle(in); got != want {
			t.Errorf("ExtractCleanAnimeTitle(%q) = %q, want %q", in, got, want)
		}
	}

	cat := []catalog.Entry{
		{ID: 1, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re-Zero kara Hajimeru Isekai Seikatsu"},
		{ID: 2, Name: "Sousou no Frieren", Path: "Animes/Letra S", Title: "Sousou no Frieren"},
	}
	root, matched := nyaa.ResolveAnimeRoot(
		"[akronnos] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season (BDRip 1080p HEVC FLAC DUAL)",
		"",
		nil,
		cat,
	)
	if root != "Re-Zero kara Hajimeru Isekai Seikatsu" || matched == nil {
		t.Fatalf("ResolveAnimeRoot got (%q, %+v), want catalog Re-Zero", root, matched)
	}
	higu := []catalog.Entry{{ID: 5, Name: "Higurashi no Naku Koro Ni", Title: "Higurashi: When They Cry"}}
	for _, title := range []string{"[G] When They Cry Higurashi S03 (BD 1080p AVC Opus 2.0)", "When.They.Cry.Higurashi.S03.1080p.BluRay.x265-Y"} {
		if root, m := nyaa.ResolveAnimeRoot(title, "", nil, higu); root != "Higurashi no Naku Koro Ni" || m == nil {
			t.Errorf("%s goes to %q", title, root)
		}
	}
	one, many := int64(1), int64(12)
	ubw := []catalog.Entry{{ID: 3, Name: "[2010] UBW Movie", Title: "UBW", Type: "Movie", Episodes: &one, Fame: 1}, {ID: 4, Name: "[2014] UBW", Title: "UBW", Type: "TV", Episodes: &many, Fame: 2}}
	for _, override := range []string{"", "UBW"} {
		title := "[Arid] UBW [BD 1080p]"
		if override != "" {
			title = "[Arid] Something else"
		}
		if _, m := nyaa.ResolveAnimeRoot(title, override, []string{"UBW - 01.mkv", "UBW - 02.mkv"}, ubw); m == nil || m.ID != 4 {
			t.Errorf("%s as %q: %+v, want the series", title, override, m)
		}
	}
	if bucket := paths.AnitsuBucketForName(root); bucket != "Letra R" {
		t.Fatalf("bucket = %q, want Letra R", bucket)
	}

	rel := nyaa.FormatBundleRelPath(root, "[akronnos] Re Zero 3rd Season/Season 3/ep01.mkv")
	wantRel := "Re-Zero kara Hajimeru Isekai Seikatsu/[akronnos] Re Zero 3rd Season/Season 3/ep01.mkv"
	if rel != wantRel {
		t.Fatalf("FormatBundleRelPath = %q, want %q", rel, wantRel)
	}
	relNoDup := nyaa.FormatBundleRelPath("Sousou no Frieren", "Sousou no Frieren/ep01.mkv")
	if relNoDup != "Sousou no Frieren/ep01.mkv" {
		t.Fatalf("expected no double nesting, got %q", relNoDup)
	}
}

func TestSearchHTMLParsingAndQueryParams(t *testing.T) {
	var seenQuery string
	sampleHTML := `<!doctype html><html><body>
<table class="torrent-list"><tbody>
<tr class="success">
  <td><a href="/?c=1_2" title="Anime - English-translated"></a></td>
  <td colspan="2">
    <a href="/view/1891234#comments" class="comments" title="12 comments">12</a>
    <a href="/view/1891234" title="[SubsPlease] Sousou no Frieren (01-28) [1080p]">[SubsPlease] Sousou no Frieren (01-28)</a>
  </td>
  <td class="text-center">
    <a href="/download/1891234.torrent"></a>
    <a href="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Frieren"></a>
  </td>
  <td class="text-center">14.2 GiB</td>
  <td class="text-center" data-timestamp="1730000000">2024-10-27 03:33</td>
  <td class="text-center">250</td>
  <td class="text-center">18</td>
  <td class="text-center">4200</td>
</tr>
<tr class="danger">
  <td><a href="/?c=1_3" title="Anime - Non-English-translated"></a></td>
  <td colspan="2"><a href="/view/1891999" title="[Anon] Remake Test [720p]">[Anon] Remake Test [720p]</a></td>
  <td class="text-center"><a href="/download/1891999.torrent"></a><a href="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"></a></td>
  <td class="text-center">350.0 MiB</td>
  <td class="text-center">2024-11-01 10:00</td>
  <td class="text-center">5</td>
  <td class="text-center">1</td>
  <td class="text-center">10</td>
</tr>
</tbody></table>
<ul class="pagination"><li class="next"><a href="/?p=2">Next</a></li></ul>
</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(sampleHTML))
	}))
	defer srv.Close()

	res, err := nyaa.Search(context.Background(), nyaa.SearchOptions{
		Query:    "frieren",
		BaseURL:  srv.URL,
		Category: "1_0",
		Filter:   "0",
		Sort:     "seeders",
		Order:    "desc",
		Page:     2,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if !strings.Contains(seenQuery, "q=frieren") || !strings.Contains(seenQuery, "c=1_0") || !strings.Contains(seenQuery, "p=2") {
		t.Fatalf("unexpected search query params: %q", seenQuery)
	}
	if !res.HasNextPage || len(res.Items) != 2 {
		t.Fatalf("unexpected SearchResult: %+v", res)
	}
	first := res.Items[0]
	if first.ID != "1891234" || !first.Trusted || first.Remake || first.Seeders != 250 || first.Leechers != 18 || first.Comments != 12 {
		t.Fatalf("first item mismatch: %+v", first)
	}
	if first.InfoHash != "0123456789abcdef0123456789abcdef01234567" || first.SizeBytes < 14<<30 {
		t.Fatalf("hash/size mismatch: %+v", first)
	}
	if !res.Items[1].Remake || res.Items[1].Trusted {
		t.Fatalf("expected danger row Remake=true, got %+v", res.Items[1])
	}
}

func TestLoopbackTorrentPartialDownloadAndDirectStreamToEncryptedArchive(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	// Build a multi-file release folder cleanly inside TempDir.
	seedBase := t.TempDir()
	relName := "[Judas] Sousou no Frieren (1080p)"
	relRoot := filepath.Join(seedBase, relName)
	if err := os.MkdirAll(filepath.Join(relRoot, "Season 1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(relRoot, "Extras"), 0o755); err != nil {
		t.Fatal(err)
	}
	ep1Bytes := bytes.Repeat([]byte("FRIEREN-EP01-STREAM-DATA-"), 4096) // ~100 KiB
	pvBytes := bytes.Repeat([]byte("UNWANTED-EXTRA-PV-"), 2048)
	if err := os.WriteFile(filepath.Join(relRoot, "Season 1", "ep01.mkv"), ep1Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relRoot, "Extras", "pv.mkv"), pvBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var info metainfo.Info
	info.PieceLength = 16 * 1024
	if err := info.BuildFromFilePath(relRoot); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var mi metainfo.MetaInfo
	mi.InfoBytes = infoBytes
	mi.SetDefaults()

	var torrentBuf bytes.Buffer
	if err := mi.Write(&torrentBuf); err != nil {
		t.Fatal(err)
	}
	torrentBytes := torrentBuf.Bytes()

	// Move relRoot under <seedBase>/<infoHash>/<relName> to match NewSession's storage layout cleanly.
	hashDir := filepath.Join(seedBase, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(relRoot, filepath.Join(hashDir, relName)); err != nil {
		t.Fatal(err)
	}

	// Spin up an offline loopback seeder serving those exact hashed pieces.
	// Each session below needs its own: after one failed handshake anacrolix
	// refuses every later connection from the same address.
	seed := func() (peers []torrent.PeerInfo, stop func()) {
		t.Helper()
		sess, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{
			SeedRatio:       -1,
			DisableTrackers: true,
			DisableDHT:      true,
		})
		if err != nil {
			t.Fatal(err)
		}
		stop = func() { sess.Close(false) }
		seedTorrent, err := sess.Client.AddTorrent(&mi)
		if err == nil {
			err = seedTorrent.VerifyDataContext(context.Background())
		}
		if err != nil {
			stop()
			t.Fatalf("seeding failed: %v", err)
		}
		return sess.PeerInfo(), stop
	}
	peerAddrs, stopSeeder := seed()

	// Serve .torrent over HTTP like Nyaa `/download/<id>.torrent`.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/999001.torrent":
			_, _ = w.Write(torrentBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Peek via FetchTorrentMeta over HTTP.
	meta, err := nyaa.FetchTorrentMeta(context.Background(), "999001", nyaa.MetaOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("FetchTorrentMeta failed: %v", err)
	}
	if len(meta.Files) != 2 || !meta.IsMultiFile {
		t.Fatalf("unexpected Meta files: %+v", meta)
	}

	cat := []catalog.Entry{
		{ID: 1, Name: "Sousou no Frieren", Path: "Animes/Letra S", Title: "Sousou no Frieren"},
	}

	// 2. Partial download selecting ONLY Season 1 (skipping Extras/pv.mkv!).
	dlDest := t.TempDir()
	groups := []nyaa.GroupedTarget{{
		Source:      srv.URL + "/download/999001.torrent",
		SelectPaths: []string{"Season 1"},
	}}
	prepDL, err := nyaa.PrepareDownload(context.Background(), groups, filepath.Join(dlDest, ".anicli-torrents"), nyaa.BuildOptions{
		BaseURL:    srv.URL,
		Catalog:    cat,
		ExtraPeers: peerAddrs,
		DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareDownload failed: %v", err)
	}
	if err := nyaa.PlaceDownloadedFiles(dlDest, prepDL, false, nil); err != nil {
		t.Fatalf("PlaceDownloadedFiles failed: %v", err)
	}
	if err := prepDL.FinishAndCleanup(context.Background(), nil); err != nil {
		t.Fatalf("FinishAndCleanup failed: %v", err)
	}
	stopSeeder()

	wantDLPath := filepath.Join(dlDest, "Sousou no Frieren", relName, "Season 1", "ep01.mkv")
	gotDL, err := os.ReadFile(wantDLPath)
	if err != nil || !bytes.Equal(gotDL, ep1Bytes) {
		t.Fatalf("downloaded file mismatch (%v, len=%d vs %d)", err, len(gotDL), len(ep1Bytes))
	}
	unwantedPV := filepath.Join(dlDest, "Sousou no Frieren", relName, "Extras", "pv.mkv")
	if _, err := os.Stat(unwantedPV); !os.IsNotExist(err) {
		t.Fatalf("did not expect unselected Extras/pv.mkv to be placed on disk")
	}

	// 3. Direct sequential OpenStream -> OpenSSL .tar.enc -> rclone rcat `:local:` -> Restore verify!
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	_ = config.Save(config.DefaultSettings())

	peerAddrs, stopSeeder = seed()
	defer stopSeeder()
	prepStr, err := nyaa.PrepareStream(context.Background(), groups, nyaa.BuildOptions{
		BaseURL:    srv.URL,
		Catalog:    cat,
		ExtraPeers: peerAddrs,
		DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareStream failed: %v", err)
	}
	defer func() { _ = prepStr.FinishAndCleanup(context.Background(), nil) }()

	rcloneOut := t.TempDir()
	const pass = "nyaa-stream-pass"
	res, err := transfer.StreamToRemote(context.Background(), nil, prepStr.Plan, transfer.StreamOptions{
		RemoteDir:   ":local:" + rcloneOut,
		Password:    pass,
		RcloneBin:   rcloneBin,
		ChunkSizeMB: 1,
		RAMBufferMB: 8,
	})
	if err != nil {
		t.Fatalf("StreamToRemote over Nyaa OpenStream failed: %v", err)
	}
	if !strings.HasSuffix(res.RemoteTarget, "/Letra S/Sousou_no_Frieren.tar.enc") {
		t.Fatalf("expected bucketed container under Letra S/Sousou_no_Frieren.tar.enc, got %q", res.RemoteTarget)
	}

	verifyOut := t.TempDir()
	if _, err := archive.Restore(context.Background(), res.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("Restore streamed Nyaa .tar.enc failed: %v", err)
	}
	gotStreamed, err := os.ReadFile(filepath.Join(verifyOut, "Sousou no Frieren", relName, "Season 1", "ep01.mkv"))
	if err != nil || !bytes.Equal(gotStreamed, ep1Bytes) {
		t.Fatalf("restored Nyaa stream content mismatch (%v, len=%d vs %d)", err, len(gotStreamed), len(ep1Bytes))
	}
}

func TestBuildClientConfigRouterSafeDefaultsAndCancelCleanup(t *testing.T) {
	cfg := nyaa.BuildClientConfig(nil, nyaa.SessionOptions{})
	if !cfg.DisableUTP {
		t.Fatalf("expected DisableUTP=true by default to prevent NAT/UDP conntrack exhaustion")
	}
	if !cfg.NoDHT {
		t.Fatalf("expected NoDHT=true by default so DHT TableMaintainer does not flood UDP")
	}
	if !cfg.NoDefaultPortForwarding {
		t.Fatalf("expected NoDefaultPortForwarding=true")
	}
	if cfg.PeriodicallyAnnounceTorrentsToDht {
		t.Fatalf("expected PeriodicallyAnnounceTorrentsToDht=false when DHT/seeding is off")
	}
	if cfg.TotalHalfOpenConns > 30 || cfg.HalfOpenConnsPerTorrent > 20 || cfg.EstablishedConnsPerTorrent > 50 {
		t.Fatalf("unexpectedly aggressive connection limits: totalHalf=%d perHalf=%d est=%d",
			cfg.TotalHalfOpenConns, cfg.HalfOpenConnsPerTorrent, cfg.EstablishedConnsPerTorrent)
	}
	if cfg.NominalDialTimeout > 8*time.Second {
		t.Fatalf("expected shorter NominalDialTimeout <= 8s, got %v", cfg.NominalDialTimeout)
	}
	if cfg.DialRateLimiter == nil {
		t.Fatalf("expected DialRateLimiter to be configured")
	}

	dhtCfg := nyaa.BuildClientConfig(nil, nyaa.SessionOptions{EnableDHT: true})
	if dhtCfg.NoDHT {
		t.Fatalf("expected EnableDHT=true to allow DHT for trackerless magnets")
	}
	if !dhtCfg.DisableUTP {
		t.Fatalf("expected DisableUTP=true even when EnableDHT=true")
	}
	if dhtCfg.ConfigureAnacrolixDhtServer == nil {
		t.Fatalf("expected DHT server rate-limit hook when EnableDHT=true")
	}
	var sc dht.ServerConfig
	dhtCfg.ConfigureAnacrolixDhtServer(&sc)
	if !sc.Passive || sc.SendLimiter == nil || sc.SendLimiter.Limit() > 25 {
		t.Fatalf("expected passive rate-limited DHT config (<=25/s), got Passive=%v limit=%v", sc.Passive, sc.SendLimiter)
	}

	offCfg := nyaa.BuildClientConfig(nil, nyaa.SessionOptions{EnableDHT: true, DisableDHT: true})
	if !offCfg.NoDHT {
		t.Fatalf("expected DisableDHT=true to override EnableDHT=true")
	}

	// Verify canceled context before/during PrepareDownload cleans up staging dirs immediately without hanging.
	dlRoot := t.TempDir()
	stageDir := filepath.Join(dlRoot, ".anicli-torrents")
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := nyaa.PrepareDownload(cctx, []nyaa.GroupedTarget{{Source: "999999"}}, "", nyaa.BuildOptions{
		TempDir:    stageDir,
		DisableNet: true,
	})
	if err == nil {
		t.Fatalf("expected error from canceled PrepareDownload")
	}
	if _, statErr := os.Stat(stageDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected canceled PrepareDownload to remove stage dir %s cleanly, statErr=%v", stageDir, statErr)
	}

	// Verify PrepareDownload + SeedRatio=-1 finishes immediately when FinishAndCleanup gets a canceled context.
	seedBase := t.TempDir()
	epPath := filepath.Join(seedBase, "Episode 01.mkv")
	epData := []byte("seed-cancel-test-payload")
	if err := os.WriteFile(epPath, epData, 0o644); err != nil {
		t.Fatal(err)
	}
	var info metainfo.Info
	info.PieceLength = 16 * 1024
	if err := info.BuildFromFilePath(epPath); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var mi metainfo.MetaInfo
	mi.InfoBytes = infoBytes
	mi.SetDefaults()
	torrentFile := filepath.Join(t.TempDir(), "ep.torrent")
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(torrentFile, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	hashDir := filepath.Join(seedBase, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(epPath, filepath.Join(hashDir, "Episode 01.mkv")); err != nil {
		t.Fatal(err)
	}
	seederSess, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{
		SeedRatio:       -1,
		DisableTrackers: true,
		DisableDHT:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer seederSess.Close(false)
	seedT, err := seederSess.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedT.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	seedStageDir := filepath.Join(t.TempDir(), ".seed-stage")
	prepSeed, err := nyaa.PrepareDownload(context.Background(), []nyaa.GroupedTarget{{Source: torrentFile}}, "", nyaa.BuildOptions{
		TempDir:    seedStageDir,
		SeedRatio:  -1,
		ExtraPeers: seederSess.PeerInfo(),
		DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareDownload continuous-seed failed: %v", err)
	}
	finDone := make(chan error, 1)
	go func() {
		finDone <- prepSeed.FinishAndCleanup(cctx, nil)
	}()
	select {
	case ferr := <-finDone:
		if ferr != nil {
			t.Fatalf("expected FinishAndCleanup(canceledCtx) to exit cleanly, got: %v", ferr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("FinishAndCleanup(canceledCtx) hung during SeedRatio=-1")
	}
	if _, statErr := os.Stat(seedStageDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected canceled FinishAndCleanup to remove stage dir %s, statErr=%v", seedStageDir, statErr)
	}

	// Verify DownloadMixed cancels promptly during an active torrent download without leaving staging dirs behind.
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	_ = config.Save(config.DefaultSettings())

	destDir := t.TempDir()
	done := make(chan error, 1)
	mCtx, mCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer mCancel()
	go func() {
		done <- archive.DownloadMixed(mCtx, nil, []string{"nyaa:" + torrentFile}, archive.MixedDownloadOptions{
			DestDir:          destDir,
			TorrentSeedRatio: -1,
		})
	}()
	select {
	case merr := <-done:
		if merr == nil {
			t.Fatalf("expected canceled DownloadMixed to return error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("DownloadMixed blocked instead of closing torrent session promptly on cancel")
	}
	if _, statErr := os.Stat(filepath.Join(destDir, ".anicli-torrents")); !os.IsNotExist(statErr) {
		t.Fatalf("expected canceled DownloadMixed to remove .anicli-torrents, statErr=%v", statErr)
	}

	// Verify Nyaa "=> dest" override rebases streamed items directly into custom nested subfolder without double Extras/Extras.
	ovrTarget := paths.FormatNyaaTarget(torrentFile, "Episode 01.mkv") + " => No Game No Life/[2014] No Game No Life/[Anitsu] NGNL/Extras"
	ovrGroups := nyaa.GroupTargets([]paths.ParsedTarget{paths.ParseTarget(ovrTarget)})
	prepOvr, err := nyaa.PrepareStream(context.Background(), ovrGroups, nyaa.BuildOptions{
		ExtraPeers: seederSess.PeerInfo(),
		DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareStream with => override failed: %v", err)
	}
	defer func() { _ = prepOvr.FinishAndCleanup(context.Background(), nil) }()
	wantOvrRel := "No Game No Life/[2014] No Game No Life/[Anitsu] NGNL/Extras/Episode 01.mkv"
	if len(prepOvr.Plan.Items) != 1 || prepOvr.Plan.Items[0].RelPath != wantOvrRel || !prepOvr.Plan.Items[0].PreserveRelPath {
		t.Fatalf("unexpected Nyaa override plan items: %+v", prepOvr.Plan.Items)
	}
}
