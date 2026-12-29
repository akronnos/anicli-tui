package compare

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"golang.org/x/time/rate"

	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/player"
	"anicli-tui/internal/tosho"
	"anicli-tui/internal/traffic"
)

func init() { nyaa.NoSwarms = true } // nobody on the network is asked for what tests make up

func TestQueryDropsTags(t *testing.T) {
	for in, want := range map[string]string{
		"[SubsPlease] Sousou no Frieren S2 - 10 (1080p) [7D35515E].mkv":     "Sousou no Frieren S2",
		"[Judas] Sousou no Frieren (Season 01) [BD 1080p][HEVC x265 10bit]": "Sousou no Frieren",
		"Sousou.No.Frieren.S01.1080p.BluRay.x265":                           "Sousou No Frieren S01",
		"Kage no Jitsuryokusha ni Naritakute! 2nd Season":                   "Kage no Jitsuryokusha ni Naritakute! 2nd Season",
		"[Erai-raws] 86 - Eighty Six - 03 [1080p][HEVC]":                    "86 - Eighty Six",
		"Mob_Psycho_100_[BD]": "Mob Psycho 100",
		"Webtoon Batchelor":   "Webtoon Batchelor", // only whole words are tags
		"[BD][1080p][FLAC]":   "",
		// What can't be in the name of a folder is a hyphen there.
		"[2014] Fate-stay night - Unlimited Blade Works": "Fate stay night - Unlimited Blade Works",
		"Re-Zero kara Hajimeru Isekai Seikatsu":          "Re Zero kara Hajimeru Isekai Seikatsu",
		"[MTBB] K-ON! (BD 1080p)":                        "K-ON!",
		"[DB] D-Frag!+OVA [BD1080p]":                     "D-Frag!+OVA",
		"Yu-Gi-Oh! Zexal-Two 01-12":                      "Yu-Gi-Oh! Zexal Two 01-12",
	} {
		if got := Query(in); got != want {
			t.Errorf("Query(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNameOfTargets(t *testing.T) {
	for _, c := range []struct{ target, title, want string }{
		{"Animes/Letra S/Sousou no Frieren", "", "Sousou no Frieren"},
		{"Animes/Letra S/Sousou no Frieren/Season 1/[X] Frieren - 01.mkv", "", "Sousou no Frieren"},
		{"Animes/Letra F/Fate (Franquia)/[2014] Fate-stay night - Unlimited Blade Works", "", "Fate stay night - Unlimited Blade Works"},
		{"local:/home/x/Kage no Jitsu/S2/", "", "Kage no Jitsu"},
		{"local:/home/x/Kage no Jitsu/[BD]", "", "Kage no Jitsu"},
		{"local:Kage - 01.mkv", "", "Kage"},
		{"remote:gdrive:Animes/Letra N/No Game No Life.tar.enc|", "", "No Game No Life"},
		{"nyaa:12345", "", ""}, // only a number: nothing tells
		{"nyaa:12345", "[A] Bocchi the Rock! [BD 1080p]", "Bocchi the Rock!"},
	} {
		if got := Name(c.target, c.title); got != c.want {
			t.Errorf("Name(%q, %q) = %q, want %q", c.target, c.title, got, c.want)
		}
	}
}

func TestMergeListsReleasesOnce(t *testing.T) {
	ny := func(id, title, hash string, seeders int) nyaa.TorrentItem {
		return nyaa.TorrentItem{ID: id, Title: title, InfoHash: hash, Seeders: seeders, ViewURL: "https://nyaa.si/view/" + id}
	}
	got := merge([]nyaa.TorrentItem{
		ny("1", "[S] Show - 01 (1080p) [AAAAAAAA].mkv", "h1", 500),
		ny("2", "[S] Show - 02 (1080p) [12345678].mkv", "h2", 600),
		ny("3", "[S] Show - 02 (720p) [BBBBBBBB].mkv", "h3", 50), // another release
		ny("4", "[S] Show (01-12) (1080p) [Batch]", "h4", 90),
		ny("5", "[B] Show S01 [BD 1080p]", "h5", 20),
		ny("6", "[E] Show - 01 ~ 12 [1080p]", "h6", 30),
	}, []tosho.Item{
		{Title: "[B] Show S01 [BD 1080p]", InfoHash: "H5", Seeders: 25, SeaDex: true, TorrentURL: "https://x/5.torrent"},
		{Title: "[C] Show S01", InfoHash: "h7", Seeders: 10, TorrentURL: "https://x/7.torrent"},
	}, nil, 20)
	var lines []string
	for _, f := range got {
		lines = append(lines, fmt.Sprintf("%s|%s|%d|%v|%d", f.Title, f.Site, f.Seeders, f.SeaDex, f.Loose))
	}
	want := []string{
		"[B] Show S01 [BD 1080p]|Nyaa|25|true|0",
		"[S] Show (01-12) (1080p) [Batch]|Nyaa|90|false|0",
		"[E] Show - 01 ~ 12 [1080p]|Nyaa|30|false|0",
		"[C] Show S01|AnimeTosho|10|false|0",
		"[S] Show - 02 (1080p) [12345678].mkv|Nyaa|600|false|2",
		"[S] Show - 02 (720p) [BBBBBBBB].mkv|Nyaa|50|false|1",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if n := len(merge(nil, []tosho.Item{{Title: "a"}, {Title: "b"}}, nil, 1)); n != 1 {
		t.Fatalf("limit ignored: %d", n)
	}
	// The one that stands for the loose ones is about as long as most of them.
	var weekly []nyaa.TorrentItem
	for i, mib := range []int64{2700, 1400, 1300, 1450, 1390, 2600} {
		it := ny(fmt.Sprint(i+1), fmt.Sprintf("[S] Show - %02d (1080p).mkv", i+1), fmt.Sprintf("w%d", i), 100-i)
		it.SizeBytes = mib << 20
		weekly = append(weekly, it)
	}
	if of := merge(weekly, nil, nil, 9); len(of) != 1 || of[0].Title != "[S] Show - 02 (1080p).mkv" || of[0].Loose != 6 || of[0].Seeders != 99 {
		t.Fatalf("%+v", of)
	}
	if s := got[4].Summary(); !strings.Contains(s, "600 seeders") || !strings.Contains(s, "2 loose episodes, this is one") {
		t.Fatalf("summary %q", s)
	}
}

func TestLooseEpisodes(t *testing.T) {
	for title, want := range map[string]bool{
		"[S] Mob Psycho 100 - 05 (1080p)": true,
		"[S] Kage 2 - 10 (1080p)":         true,
		"Show S02E05 1080p WEB-DL":        true,
		"[S] Show - 01 ~ 12 [1080p]":      false,
		"[S] Show 01 - 12 [1080p]":        false,
		"[S] Show - 13-24 [1080p]":        false,
		"[S] Show S01 [BD 1080p]":         false,
		"[S] Show - 12 [Batch]":           false,
		// Of a title, what follows a dot isn't the ending of a file.
		"[sam] Dr. STONE - Science Future - S04E32 (WEB 1080p HEVC x265 10-bit EAC-3) [Dual-Audio]": true,
		"[S] Dr. Stone - 05 (1080p) [AAAAAAAA].mkv":                                                 true,
	} {
		if _, got := loose(title); got != want {
			t.Errorf("%q: loose = %v, want %v", title, got, want)
		}
	}
}

func TestSearchSurvivesOneSiteFailing(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "is down", http.StatusInternalServerError)
	}))
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("q"); q != "Show" {
			t.Errorf("searched %q", q)
		}
		fmt.Fprint(w, `[{"id": 7, "title": "[C] Show S01", "seeders": 3, "torrent_url": "https://x/7.torrent"}]`)
	}))
	defer up.Close()

	found, warnings, err := Search(t.Context(), " Show ", SearchOptions{NyaaBaseURL: down.URL, ToshoURL: up.URL})
	if err != nil || len(found) != 1 || found[0].Title != "[C] Show S01" || !strings.HasPrefix(found[0].Target, "tosho:") {
		t.Fatalf("found %+v, err %v", found, err)
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "Nyaa: ") {
		t.Fatalf("warnings %q", warnings)
	}
	if _, _, err := Search(t.Context(), "Show", SearchOptions{NyaaBaseURL: down.URL, ToshoURL: down.URL}); err == nil {
		t.Fatal("both down and no error")
	}
	if _, _, err := Search(t.Context(), "  ", SearchOptions{}); err == nil {
		t.Fatal("empty search accepted")
	}
}

// src is a read source with the given picture height, languages and total.
func src(height, picture, total int, audio, subs string) Source {
	s := Source{Info: inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "hevc", Height: height, BitDepth: 10}}}}
	s.Info.Score.Total, s.Info.Score.Breakdown.Resolution = total, picture
	for _, l := range strings.Fields(audio) {
		s.Info.Audio = append(s.Info.Audio, inspect.AudioStream{Codec: "aac", Language: l, Channels: 2})
	}
	for _, l := range strings.Fields(subs) {
		s.Info.Subtitles = append(s.Info.Subtitles, inspect.SubtitleStream{Language: l})
	}
	return s
}

func TestSuggest(t *testing.T) {
	failed := Source{Err: "no peers"}
	bd := src(1080, 25, 80, "jpn", "eng")
	dub := src(720, 15, 60, "por jpn", "")
	web := src(1080, 22, 75, "jpn", "por eng")
	full := src(1080, 25, 95, "jpn por", "por")
	subbed := src(1080, 20, 78, "jpn", "por")
	lasting := func(s Source, minutes float64) Source { s.Info.DurationSec = minutes * 60; return s }
	long := func(s Source) Source { return lasting(s, 50) }
	short := func(s Source) Source { return lasting(s, 24) }
	for _, c := range []struct {
		name string
		in   []Source
		want Pick
	}{
		{"both from others", []Source{dub, bd, web}, Pick{Video: 1, Audio: 0, Subs: 2}},
		{"only the subtitles", []Source{bd, web}, Pick{Video: 0, Audio: -1, Subs: 1}},
		{"the best has it all", []Source{bd, full, dub}, Pick{Video: -1, Audio: -1, Subs: -1}},
		{"nobody has it", []Source{bd, bd}, Pick{Video: -1, Audio: -1, Subs: -1}},
		{"failed ones don't count", []Source{failed, dub, failed}, Pick{Video: -1, Audio: -1, Subs: -1}},
		{"past a failed one", []Source{failed, bd, dub}, Pick{Video: 1, Audio: 2, Subs: -1}},
		{"nothing", nil, Pick{Video: -1, Audio: -1, Subs: -1}},
		// Re:Zero: the TV series has the best picture, but only the other
		// director's cut goes with the subtitles at hand.
		{"another edition", []Source{long(subbed), short(full), long(bd)}, Pick{Video: 2, Audio: -1, Subs: 0}},
		{"all of different editions", []Source{long(web), short(bd)}, Pick{Video: -1, Audio: -1, Subs: -1}},
		{"nothing of the first's edition", []Source{long(web), short(bd), short(dub)}, Pick{Video: 1, Audio: 2, Subs: -1}},
		{"unknown length", []Source{long(web), bd}, Pick{Video: 1, Audio: -1, Subs: 0}},
	} {
		if got := Suggest(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestEditions(t *testing.T) {
	min := func(m float64, total int) Source {
		s := src(1080, 25, total, "jpn", "eng")
		s.Info.DurationSec = m * 60
		return s
	}
	all := []Source{{Err: "x"}, min(50, 78), min(23.9, 93), min(52.7, 89)}
	if got := EditionNote(all, 2); got != "Another edition: episodes of 24 min, those of 2 have 50" {
		t.Errorf("note %q", got)
	}
	if EditionNote(all, 3) != "" || EditionNote(all, 0) != "" || EditionNote(all, 1) != "" {
		t.Error("the same edition, or one not read, was told apart")
	}
	if b := Best(all); b != 3 { // not the 93 of the other edition
		t.Errorf("best %d", b)
	}
	for _, c := range []struct {
		a, b float64
		same bool
	}{{23.7, 24.0, true}, {23.7, 21.5, true}, {24, 28, false}, {24, 48, false}, {3, 4, true}, {3, 24, false}, {0, 50, true}} {
		if got := sameCut(min(c.a, 1), min(c.b, 1)); got != c.same {
			t.Errorf("%v and %v min: same = %v", c.a, c.b, got)
		}
	}
	if got := Nothing(all[1:3]); got != "Nothing to merge: each source is of a different edition or season." {
		t.Errorf("why %q", got)
	}
	if Nothing(all[1:2]) != "" || Nothing(all) == "" {
		t.Error("the reason is given at the wrong time")
	}
}

func TestLines(t *testing.T) {
	s := src(1080, 25, 80, "jpn por por", "por eng por")
	s.Info.Audio[0].Channels = 6
	if got := s.VideoLine(); got != "HEVC 1080p 10-bit" {
		t.Errorf("video %q", got)
	}
	if got := s.AudioLine(); got != "jpn AAC 5.1 · por AAC 2.0 ×2" {
		t.Errorf("audio %q", got)
	}
	if got := s.SubsLine(); got != "por ×2 · eng" {
		t.Errorf("subs %q", got)
	}
	if got := (Source{}).AudioLine() + (Source{}).SubsLine() + (Source{}).VideoLine(); got != "———" {
		t.Errorf("empty: %q", got)
	}
}

func makeVideo(t *testing.T, p string, seconds int, size string, langs ...string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=%s:r=25:d=%d", size, seconds)}
	for range langs {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=d=%d", seconds))
	}
	args = append(args, "-map", "0:v")
	for i := range langs {
		args = append(args, "-map", fmt.Sprintf("%d:a", i+1))
	}
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac")
	for i, l := range langs {
		args = append(args, fmt.Sprintf("-metadata:s:a:%d", i), "language="+l)
	}
	if out, err := exec.Command("ffmpeg", append(args, p)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
}

func TestReadSamplesARegularEpisode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "[X] Show")
	makeVideo(t, filepath.Join(dir, "Extras", "NCOP.mkv"), 1, "320x180", "eng")
	makeVideo(t, filepath.Join(dir, "Show - 01.mkv"), 1, "640x360", "jpn", "por")
	makeVideo(t, filepath.Join(dir, "Show - 02.mkv"), 2, "640x360", "jpn", "por")
	makeVideo(t, filepath.Join(dir, "Show - 03.mkv"), 1, "640x360", "jpn", "por")
	if err := os.WriteFile(filepath.Join(dir, "cover.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := map[int]Source{}
	out := ReadAll(t.Context(), []string{"local:" + dir, "local:" + dir + "/missing"}, Options{}, nil)
	for i, s := range out {
		got[i] = s
	}
	s := got[0]
	// The one in the middle is twice as long as the others.
	if !s.OK() || s.Episodes != 3 || s.Videos != 4 || !strings.Contains(s.Sample, "Show - 03.mkv") || s.Info.DurationSec > 1.5 {
		t.Fatalf("%+v", s)
	}
	if s.VideoLine() != "H.264 360p" || s.AudioLine() != "jpn FLAC 1.0 · por FLAC 1.0" || s.PerEpisode() <= 0 {
		t.Fatalf("%q %q %d", s.VideoLine(), s.AudioLine(), s.PerEpisode())
	}
	if got[1].OK() || got[1].Err == "" {
		t.Fatalf("a missing folder was read: %+v", got[1])
	}
}

// The episodes of real releases, in GiB. Both seasons of Unlimited Blade Works
// have 00, 01 and 12 twice as long as the others.
func TestTypicalEpisode(t *testing.T) {
	arid := []float64{4.0, 3.6, 2.2, 2.6, 1.7, 1.5, 2.0, 1.8, 1.7, 1.3, 2.0, 1.5, 3.3, 2.4, 2.4, 2.3, 2.0, 2.7, 2.6, 2.0, 2.5, 2.4, 1.8, 2.4, 2.8, 1.8}
	for _, c := range []struct {
		sizes []float64
		want  int
	}{
		{arid, 13},
		{arid[:13], 6},
		{arid[13:], 6},
		{[]float64{1, 1, 1, 1, 1}, 2},
		{[]float64{2.9, 1.4, 1.5, 1.3}, 1}, // the first of Re:Zero
		{[]float64{3, 1}, 1},
		{[]float64{1}, 0},
		{[]float64{0, 0, 0}, 1}, // not known
		{[]float64{1, 5, 9}, 1}, // no two alike
	} {
		sizes := make([]int64, len(c.sizes))
		for i, s := range c.sizes {
			sizes[i] = int64(s * (1 << 30))
		}
		if got := typical(sizes); got != c.want {
			t.Errorf("%v: %d, want %d", c.sizes, got, c.want)
		}
	}
}

// Only what the header needs leaves the swarm.
func TestReadTorrentFetchesLittle(t *testing.T) {
	src := t.TempDir()
	release := filepath.Join(src, "[Dub] Show (1080p)")
	makeVideo(t, filepath.Join(release, "Show - 01.mkv"), 2, "640x360", "jpn", "por")
	makeVideo(t, filepath.Join(release, "Show - 02.mkv"), 1, "640x360", "jpn")
	// Padding makes the episode read much bigger than its header.
	ep, err := os.OpenFile(filepath.Join(release, "Show - 01.mkv"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ep.Write(bytes.Repeat([]byte("0123456789abcdef"), 2<<20)); err != nil {
		t.Fatal(err)
	}
	if err := ep.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(ep.Name(), filepath.Join(release, "Show - 03.mkv")); err != nil { // most are like it
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 256 << 10}
	if err := info.BuildFromFilePath(release); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "release.torrent")
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	hashDir := filepath.Join(base, mi.HashInfoBytes().HexString())
	if err := os.MkdirAll(hashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(hashDir, filepath.Base(release)), os.DirFS(release)); err != nil {
		t.Fatal(err)
	}
	seeder, err := nyaa.NewSession(base, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	st, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyDataContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	st.SetRateLimiters(rate.NewLimiter(rate.Inf, 0), rate.NewLimiter(4<<20, 256<<10)) // so that who reads waits
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	temp := t.TempDir()
	stood, read := 0, make(chan struct{})
	var looks sync.WaitGroup
	looks.Go(func() { // no transfer has to stand back for that
		for tick := time.NewTicker(5 * time.Millisecond); ; {
			select {
			case <-read:
				tick.Stop()
				return
			case <-tick.C:
				if traffic.StandingBack() {
					stood++
				}
			}
		}
	})
	s := Read(ctx, "nyaa:"+file, Options{Resolve: player.ResolveOptions{TempDir: temp, TorrentPeers: seeder.PeerInfo(), DisableTorrentNet: true}})
	if !s.OK() || s.Label != "[Dub] Show (1080p)" || s.Episodes != 3 || s.VideoLine() != "H.264 360p" {
		t.Fatalf("%+v", s)
	}
	if a, l := s.Portuguese(); !a || l {
		t.Fatalf("portuguese: %v %v", a, l)
	}
	close(read)
	if looks.Wait(); stood > 0 {
		t.Errorf("transfers stood back for a comparison (%d times)", stood)
	}
	stats := st.Stats()
	if sent := stats.BytesWrittenData.Int64(); sent == 0 || sent > 8<<20 {
		t.Errorf("%d MiB of 64 left the seeder", sent>>20)
	}
	if left, _ := os.ReadDir(temp); len(left) > 0 {
		t.Errorf("left in the temporary folder: %v", left)
	}
}

// The user's case: of what "Dr. Stone" finds, nearly all is of the season that is
// airing, and the comparison is of the first two.
func TestSearchForSomeSeasons(t *testing.T) {
	const page = `<table class="torrent-list"><tbody>%s</tbody></table>`
	row := func(id int, title string, seeders int) string {
		return fmt.Sprintf(`<tr class="default"><td><a href="/?c=1_2" title="Anime - English-translated"></a></td><td colspan="2"><a href="/view/%d" title="%s">%s</a></td>`+
			`<td><a href="/download/%d.torrent"></a><a href="magnet:?xt=urn:btih:%040d"></a></td><td>1.0 GiB</td><td data-timestamp="1700000000">x</td><td>%d</td><td>0</td><td>1</td></tr>`, id, title, title, id, id, seeders)
	}
	var (
		mu    sync.Mutex
		asked []string
		fails bool
	)
	ny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, q)
		if q != "Dr. Stone" && !strings.Contains(q, "S3") {
			if fails {
				http.Error(w, "busy", http.StatusTooManyRequests)
				return
			}
			fmt.Fprintf(w, page, row(1, "[J] Dr. Stone (Seasons 1-2) [BD]", 88)+row(2, "[F] Dr. Stone - S01 [BD]", 53)+row(3, "[S] Dr. Stone 2nd Season: Stone Wars", 38))
			return
		}
		fmt.Fprintf(w, page, row(4, "[S] Dr. STONE - Science Future - S04E32 (WEB)", 110)+row(5, "[S] Dr. STONE - Science Future - S04E33 (WEB)", 108)+
			row(6, "[J] Dr Stone - Science Future (Season 04)", 109)+row(1, "[J] Dr. Stone (Seasons 1-2) [BD]", 88)+row(7, "[X] Dr. Stone [BD]", 5))
	}))
	defer ny.Close()
	to := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"id": 7, "title": "[P] Pocket Monsters (Complete)", "seeders": 300, "torrent_url": "https://x/7.torrent"}]`)
	}))
	defer to.Close()
	find := func(query string, seasons ...int) (out []string, warnings []string) {
		t.Helper()
		mu.Lock()
		asked = nil
		mu.Unlock()
		found, warnings, err := Search(t.Context(), query, SearchOptions{NyaaBaseURL: ny.URL, ToshoURL: to.URL, Seasons: seasons})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			out = append(out, f.Title)
		}
		slices.Sort(asked)
		return out, warnings
	}
	const (
		both, first, second = "[J] Dr. Stone (Seasons 1-2) [BD]", "[F] Dr. Stone - S01 [BD]", "[S] Dr. Stone 2nd Season: Stone Wars"
		loose, fourth       = "[S] Dr. STONE - Science Future - S04E32 (WEB)", "[J] Dr Stone - Science Future (Season 04)"
		untold, unlike      = "[X] Dr. Stone [BD]", "[P] Pocket Monsters (Complete)"
	)
	got, _ := find("Dr. Stone", 1, 2)
	if want := []string{both, first, second, untold, unlike, fourth, loose}; !slices.Equal(got, want) {
		t.Errorf("found\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if want := []string{"Dr. Stone", "Dr. Stone (s01|s1|s02|s2|season|seasons)"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	// Without knowing them, or with one in the query, only that is asked.
	if got, _ = find("Dr. Stone"); !slices.Equal(got, []string{fourth, both, untold, loose, unlike}) || len(asked) != 1 {
		t.Errorf("without seasons: %q, asked %q", got, asked)
	}
	if got, _ = find("Dr. Stone S3", 1, 2); len(asked) != 1 || got[0] != untold {
		t.Errorf("the query has the season: %q, asked %q", got, asked)
	}
	fails = true
	if got, warnings := find("Dr. Stone", 1, 2); !slices.Equal(got, []string{both, untold, unlike, fourth, loose}) || len(warnings) != 0 {
		t.Errorf("the second search fails: %q, warnings %q", got, warnings)
	}

	for _, c := range []struct {
		target, title string
		want          []int
	}{
		{"nyaa:1", "[Judas] Dr. Stone (Seasons 1-2) [BD 1080p][HEVC x265 10bit]", []int{1, 2}},
		{"nyaa:1", "", nil},
		{"Animes/Letra D/Dr. Stone/[2021.1] Dr. Stone 2nd Season/[A] [BD 1080p]", "", []int{2}},
		{"Animes/Letra D/Dr. Stone", "", nil},
		{"local:/home/x/Mob Psycho 100/Season 3", "", []int{3}},
		{"remote:x:Animes/Dr_Stone_S2.tar.enc|", "", []int{2}},
		{"remote:x:Animes/Dr_Stone.tar.enc|Dr. Stone/Season 1", "", []int{1}},
	} {
		if got := SeasonsOf(c.target, c.title); !slices.Equal(got, c.want) {
			t.Errorf("SeasonsOf(%q, %q) = %v, want %v", c.target, c.title, got, c.want)
		}
	}
}
