package nyaa_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/tosho"
)

const toshoRelName = "[SubsPlease] Sousou no Frieren (01-02) (1080p)"

// toshoSwarm is a loopback AnimeTosho release: a seeder for a two-file
// torrent and a stand-in for animetosho.net that serves its .torrent.
type toshoSwarm struct {
	ep1   []byte
	peers []torrent.PeerInfo
	site  string
}

// newToshoSwarm starts a fresh seeder per test. anacrolix refuses every
// connection from an IP block for 15 minutes after one failed handshake,
// so a seeder shared by two leecher sessions in a row can reject the second.
func newToshoSwarm(t *testing.T) toshoSwarm {
	t.Helper()
	seedBase := t.TempDir()
	relRoot := filepath.Join(seedBase, toshoRelName)
	for _, d := range []string{"Season 1", "Extras"} {
		if err := os.MkdirAll(filepath.Join(relRoot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ep1 := bytes.Repeat([]byte("TOSHO-EP01-"), 9000)
	if err := os.WriteFile(filepath.Join(relRoot, "Season 1", "ep01.mkv"), ep1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relRoot, "Extras", "pv.mkv"), bytes.Repeat([]byte("PV-"), 3000), 0o644); err != nil {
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
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	mi.SetDefaults()
	var tb bytes.Buffer
	if err := mi.Write(&tb); err != nil {
		t.Fatal(err)
	}
	torrentBytes := tb.Bytes()

	hashDir := filepath.Join(seedBase, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(relRoot, filepath.Join(hashDir, toshoRelName)); err != nil {
		t.Fatal(err)
	}
	seeder, err := nyaa.NewSession(seedBase, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	seedT, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedT.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The download endpoint redirects to storage, and a legacy slug link
	// redirects to the new release ID, as on animetosho.net.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/777001/torrent":
			http.Redirect(w, r, "/storage/torrents/777001.torrent", http.StatusFound)
		case "/storage/torrents/777001.torrent":
			_, _ = w.Write(torrentBytes)
		case "/view/subsplease-sousou-no-frieren-01-02.n2114808":
			http.Redirect(w, r, "/view/777001", http.StatusMovedPermanently)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	useToshoSite(t, srv.URL)
	return toshoSwarm{ep1: ep1, peers: seeder.PeerInfo(), site: srv.URL}
}

func useToshoSite(t *testing.T, url string) {
	t.Helper()
	oldSite, oldFeed := tosho.SiteURL, tosho.FeedURL
	tosho.SiteURL, tosho.FeedURL = url, url
	tosho.ResetCache()
	t.Cleanup(func() { tosho.SiteURL, tosho.FeedURL = oldSite, oldFeed; tosho.ResetCache() })
}

// AnimeTosho releases ("tosho:<id>") are ordinary torrents to the engine:
// the .torrent comes from the site's download redirect, legacy links are
// resolved first, and only the selected files are placed.
func TestToshoReleaseResolvesAndDownloads(t *testing.T) {
	sw := newToshoSwarm(t)

	spec, err := nyaa.ParseSource("tosho:777001|Season 1", "")
	if err != nil || spec.Kind != nyaa.SourceTosho || spec.ToshoID != 777001 || spec.TorrentURL != sw.site+"/download/777001/torrent" {
		t.Fatalf("ParseSource(tosho:) = %+v, %v", spec, err)
	}
	if _, err := nyaa.ParseSource("tosho:not-an-id", ""); err == nil || !strings.Contains(err.Error(), "AnimeTosho") {
		t.Fatalf("ParseSource(bad tosho) error = %v", err)
	}

	// Peek through a legacy animetosho.org link.
	meta, err := nyaa.FetchTorrentMeta(context.Background(), "https://animetosho.org/view/subsplease-sousou-no-frieren-01-02.n2114808", nyaa.MetaOptions{})
	if err != nil {
		t.Fatalf("FetchTorrentMeta(legacy link): %v", err)
	}
	if meta.Title != toshoRelName || len(meta.Files) != 2 || meta.TorrentURL != sw.site+"/download/777001/torrent" {
		t.Fatalf("legacy link meta = %+v", meta)
	}

	// Download only Season 1, like a Peek selection would.
	cat := []catalog.Entry{{ID: 1, Name: "Sousou no Frieren", Path: "Animes/Letra S", Title: "Sousou no Frieren"}}
	groups := nyaa.GroupTargets([]paths.ParsedTarget{paths.ParseTarget("tosho:777001|Season 1")})
	if len(groups) != 1 || groups[0].Source != "tosho:777001" {
		t.Fatalf("groups = %+v", groups)
	}
	dest := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prep, err := nyaa.PrepareDownload(ctx, groups, filepath.Join(dest, ".anicli-torrents"), nyaa.BuildOptions{
		Catalog:    cat,
		ExtraPeers: sw.peers,
		DisableNet: true,
	})
	if err != nil {
		t.Fatalf("PrepareDownload(tosho): %v", err)
	}
	if err := nyaa.PlaceDownloadedFiles(dest, prep, false, nil); err != nil {
		t.Fatal(err)
	}
	_ = prep.FinishAndCleanup(context.Background(), nil)
	got, err := os.ReadFile(filepath.Join(dest, "Sousou no Frieren", toshoRelName, "Season 1", "ep01.mkv"))
	if err != nil || !bytes.Equal(got, sw.ep1) {
		t.Fatalf("downloaded episode mismatch: %v (len %d, want %d)", err, len(got), len(sw.ep1))
	}
	if _, err := os.Stat(filepath.Join(dest, "Sousou no Frieren", toshoRelName, "Extras", "pv.mkv")); !os.IsNotExist(err) {
		t.Fatalf("unselected Extras/pv.mkv was placed (stat err %v)", err)
	}
}

// The player opens an AnimeTosho episode on demand, and its origin stays a
// "tosho:" target (for marking it watched or queueing it).
func TestToshoReleasePlays(t *testing.T) {
	sw := newToshoSwarm(t)
	groups := nyaa.GroupTargets([]paths.ParsedTarget{paths.ParseTarget("tosho:777001|Season 1/ep01.mkv")})
	pb, err := nyaa.OpenPlayback(context.Background(), groups, nyaa.PlaybackOptions{ExtraPeers: sw.peers, DisableNet: true})
	if err != nil {
		t.Fatalf("OpenPlayback(tosho): %v", err)
	}
	defer pb.Close()
	if len(pb.Files) != 1 || pb.Files[0].Source != "tosho:777001" {
		t.Fatalf("playback files = %+v", pb.Files)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := pb.Files[0].Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	played, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(played, sw.ep1) {
		t.Fatalf("played bytes mismatch: %v (len %d, want %d) · %s", err, len(played), len(sw.ep1), pb.Status())
	}
	if got := paths.FormatNyaaTarget(pb.Files[0].Source, pb.Files[0].DisplayPath); got != "tosho:777001|Season 1/ep01.mkv" {
		t.Fatalf("playback origin target = %q", got)
	}
}

// Without a readable .torrent or a magnet, the error names AnimeTosho and
// the URL tried.
func TestToshoReleaseMissingTorrent(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	useToshoSite(t, srv.URL)

	_, err := nyaa.FetchTorrentMeta(context.Background(), "tosho:5", nyaa.MetaOptions{})
	if err == nil || !strings.Contains(err.Error(), "AnimeTosho") || !strings.Contains(err.Error(), "/download/5/torrent") {
		t.Fatalf("missing torrent error = %v", err)
	}
}
