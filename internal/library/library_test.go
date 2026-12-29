package library

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

const (
	pass = "app-password"
	key  = "container-password"
)

// blob is content that differs everywhere, so a wrong offset shows.
func blob(name string, n int) []byte {
	out := make([]byte, 0, n+64)
	for i := 0; len(out) < n; i++ {
		out = fmt.Appendf(out, "%s:%d;", name, i)
	}
	return out[:n]
}

// cloud is an Anitsu Cloud with files, by path.
type cloud struct {
	files map[string][]byte
	delay atomic.Int64 // of a listing
	lists atomic.Int32
	down  atomic.Bool

	mu   sync.Mutex
	read []string                                           // what was downloaded
	hold func(ctx context.Context, p string) (refused bool) // asked before each download (nil: none is refused)
}

func (c *cloud) client(t *testing.T) *anitsu.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.Trim(r.URL.Query().Get("path"), "/")
		if r.URL.Path == "/api/download" {
			data, ok := c.files[p]
			c.mu.Lock()
			c.read = append(c.read, p)
			hold := c.hold
			c.mu.Unlock()
			if !ok || hold != nil && hold(r.Context(), p) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			http.ServeContent(w, r, "f.mkv", time.Time{}, bytes.NewReader(data))
			return
		}
		c.lists.Add(1)
		time.Sleep(time.Duration(c.delay.Load()))
		if c.down.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		l, seen := anitsu.DirectoryListing{Path: p}, map[string]bool{}
		for f, data := range c.files {
			rest, ok := strings.CutPrefix(f, strings.TrimPrefix(p+"/", "/"))
			name, _, deep := strings.Cut(rest, "/")
			if !ok || seen[name] {
				continue
			}
			seen[name] = true
			fi := anitsu.FileInfo{Name: name, IsDirectory: deep, Modified: "2024-05-06T07:08:09Z"}
			if !deep {
				fi.Size = int64(len(data))
			}
			l.Files = append(l.Files, fi)
		}
		_ = json.NewEncoder(w).Encode(l)
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// lib is a library that is on, seen by an app.
type lib struct {
	t *testing.T
	*Server
	from Sources
}

// isolate keeps a test away from the user's settings and caches.
func isolate(t *testing.T) {
	t.Helper()
	for _, v := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(v, t.TempDir())
	}
}

func start(t *testing.T, from Sources, with ...func(*Options)) *lib {
	t.Helper()
	isolate(t)
	// The World Cloud's catalog comes from a site: never the real one.
	site := httptest.NewServer(http.NotFoundHandler())
	real := catalog.WorldfansubBaseURL
	catalog.WorldfansubBaseURL = site.URL
	t.Cleanup(func() { catalog.WorldfansubBaseURL = real; site.Close() })
	l := &lib{t: t, from: from}
	ln, err := player.Listen("", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Password: pass, Sources: func() Sources { return l.from }}
	for _, w := range with {
		w(&opts)
	}
	l.Server = serve(context.Background(), ln, opts)
	t.Cleanup(func() {
		l.Close()
		archive.CloseWarmServes()
	})
	return l
}

// do sends a request the way mpvRex does: the path goes into the URL as it is.
func (l *lib) do(method, p string, header ...string) (*http.Response, []byte) {
	l.t.Helper()
	req, err := http.NewRequest(method, strings.TrimSuffix(l.URL(), "/")+p, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	req.SetBasicAuth(User, pass)
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

type multistatus struct {
	Responses []struct {
		Href string `xml:"href"`
		Prop struct {
			Length string    `xml:"getcontentlength"`
			Mod    string    `xml:"getlastmodified"`
			Folder *struct{} `xml:"resourcetype>collection"`
		} `xml:"propstat>prop"`
	} `xml:"response"`
}

// ls lists a folder: "name/" for the folders, "name size" for the files.
func (l *lib) ls(p string) []string {
	l.t.Helper()
	resp, body := l.do("PROPFIND", p, "Depth", "1")
	if resp.StatusCode != http.StatusMultiStatus {
		l.t.Fatalf("PROPFIND %s = %s: %s", p, resp.Status, body)
	}
	var ms multistatus
	if err := xml.Unmarshal(body, &ms); err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for i, r := range ms.Responses {
		href, err := url.PathUnescape(r.Href)
		if err != nil {
			l.t.Fatal(err)
		}
		if i == 0 { // apps drop the first: it must be the folder itself
			if strings.Trim(href, "/") != strings.Trim(p, "/") {
				l.t.Fatalf("PROPFIND %s starts with %s", p, href)
			}
			continue
		}
		name := filepath.Base(href)
		if r.Prop.Folder != nil {
			name += "/"
		} else {
			name += " " + r.Prop.Length
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (l *lib) wantLs(p string, want ...string) {
	l.t.Helper()
	slices.Sort(want)
	if got := l.ls(p); !slices.Equal(got, want) {
		l.t.Errorf("%s has %q, want %q", p, got, want)
	}
}

// wantBytes plays p from the start, from the middle and at the end.
func (l *lib) wantBytes(p string, want []byte) {
	l.t.Helper()
	if resp, got := l.do(http.MethodGet, p); resp.StatusCode != http.StatusOK || !bytes.Equal(got, want) {
		l.t.Fatalf("GET %s = %s, %d bytes, want %d: %.80s", p, resp.Status, len(got), len(want), got)
	}
	for _, off := range []int{len(want) / 3, len(want) - 7} {
		resp, got := l.do(http.MethodGet, p, "Range", fmt.Sprintf("bytes=%d-", off))
		if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, want[off:]) {
			l.t.Fatalf("GET %s from %d = %s, %d bytes, want %d", p, off, resp.Status, len(got), len(want)-off)
		}
	}
}

// upload backs files up into remote as the container of the folder show.
func upload(t *testing.T, remote, show string, files map[string][]byte) {
	t.Helper()
	src := filepath.Join(t.TempDir(), show)
	for rel, data := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: remote, Password: key, DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
}

func needRclone(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
}

func TestBackupIsBrowsedAndPlayed(t *testing.T) {
	needRclone(t)
	l := start(t, Sources{})
	ep1, ep2, ep3 := blob("one", 400_000), blob("two", 300_000), blob("three", 200_000)
	dir := t.TempDir()
	remote := ":local:" + dir
	upload(t, remote, "Frieren", map[string][]byte{"S1/ep01.mkv": ep1, "S1/ep02.mkv": ep2})
	upload(t, remote, "Frieren", map[string][]byte{"S1/ep03.mkv": ep3})
	if err := os.WriteFile(filepath.Join(dir, "Letra F", "extra.mkv"), ep2, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".anicli"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.from = Sources{RemoteDir: remote, Password: key}

	l.wantLs("/", "Backup/")
	l.wantLs("/Backup", "Letra F/")
	l.wantLs("/Backup/Letra F/", "Frieren/", "extra.mkv 300000")
	l.wantLs("/Backup/Letra F/Frieren", "S1/") // both parts, without the folder said twice
	l.wantLs("/Backup/Letra F/Frieren/S1", "ep01.mkv 400000", "ep02.mkv 300000", "ep03.mkv 200000")
	l.wantBytes("/Backup/Letra F/Frieren/S1/ep01.mkv", ep1)
	l.wantBytes("/Backup/Letra F/Frieren/S1/ep03.mkv", ep3)
	l.wantBytes("/Backup/Letra F/extra.mkv", ep2)

	// Apps ask for the size of a file by listing it.
	if resp, body := l.do("PROPFIND", "/Backup/Letra F/Frieren/S1/ep03.mkv", "Depth", "1"); resp.StatusCode != http.StatusMultiStatus || !bytes.Contains(body, []byte("<D:getcontentlength>200000<")) {
		t.Errorf("PROPFIND of a file = %s: %s", resp.Status, body)
	}
	if st := l.Stats(); st.Last != "extra.mkv" || st.Active != 0 || st.Served < int64(len(ep1)+len(ep2)+len(ep3)) {
		t.Errorf("stats = %+v", st)
	}
}

// A player that listed a container goes on finding its files after they were moved
// in there.
func TestWhatIsMovedIsStillFound(t *testing.T) {
	needRclone(t)
	old := idleClose
	idleClose = 50 * time.Millisecond
	defer func() { idleClose = old }()
	l := start(t, Sources{})
	one, two := blob("one", 100_000), blob("two", 90_000)
	remote := ":local:" + t.TempDir()
	upload(t, remote, "Show", map[string][]byte{"S1/ep01.mkv": one, "S1/ep02.mkv": two})
	l.from = Sources{RemoteDir: remote, Password: key}
	l.wantBytes("/Backup/Letra S/Show/S1/ep01.mkv", one)
	target := remote + "/Letra S/Show.tar.enc"
	idx, err := archive.Peek(t.Context(), target, archive.PeekOptions{Password: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.EditContainer(t.Context(), idx, archive.Edit{Move: []archive.MoveTo{{From: "Show/S1/ep01.mkv", To: "Show/Extras/NCOP.mkv"}}}, archive.EditOptions{Password: key}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); len(l.Open()) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still open")
		}
	}
	l.wantBytes("/Backup/Letra S/Show/S1/ep01.mkv", one) // by where it was
	l.wantBytes("/Backup/Letra S/Show/S1/ep02.mkv", two)
}

func TestContainerIsClosedWhenNobodyReadsIt(t *testing.T) {
	needRclone(t)
	old := idleClose
	idleClose = 50 * time.Millisecond
	defer func() { idleClose = old }()
	l := start(t, Sources{})
	ep := blob("one", 100_000)
	remote := ":local:" + t.TempDir()
	upload(t, remote, "Show", map[string][]byte{"ep01.mkv": ep})
	l.from = Sources{RemoteDir: remote, Password: key}
	if got := l.Open(); len(got) != 0 {
		t.Errorf("open before anyone asked: %q", got)
	}
	l.wantBytes("/Backup/Letra S/Show/ep01.mkv", ep)
	if got := l.Open(); len(got) > 1 || len(got) == 1 && got[0] != remote+"/Letra S/Show.tar.enc" {
		t.Errorf("open: %q", got)
	}
	for deadline := time.Now().Add(5 * time.Second); len(l.Open()) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still open")
		}
	}
	l.wantBytes("/Backup/Letra S/Show/ep01.mkv", ep) // opens it again
}

func TestWrongPasswordSaysSo(t *testing.T) {
	needRclone(t)
	l := start(t, Sources{})
	remote := ":local:" + t.TempDir()
	upload(t, remote, "Show", map[string][]byte{"ep01.mkv": blob("one", 5000)})
	for _, p := range []string{"", "another"} {
		l.from = Sources{RemoteDir: remote, Password: p}
		if resp, body := l.do("PROPFIND", "/Backup/Letra S/Show", "Depth", "1"); resp.StatusCode != http.StatusBadGateway || !strings.Contains(strings.ToLower(string(body)), "password") {
			t.Errorf("password %q: %s: %s", p, resp.Status, body)
		}
	}
	l.from.Password = key // set while the library is on
	l.wantLs("/Backup/Letra S/Show", "ep01.mkv 5000")
}

func TestCloudAndNamesThatBreakURLs(t *testing.T) {
	ep := blob("ep", 50_000)
	c := &cloud{files: map[string][]byte{
		"Animes/Letra C/[#AnimeNSK]_Corpse_Party/ep 01 [100%].mkv":       ep,
		"Animes/Letra C/[#AnimeNSK]_Corpse_Party/Where is the café?.mkv": ep[:100],
		"Animes/Letra C/＃1/a.mkv":                                        ep[:200],
		"Animes/Letra C/#1/b.mkv":                                        ep[:300],
	}}
	l := start(t, Sources{Client: c.client(t)})
	l.wantLs("/", "Anitsu/", "World Cloud/")
	l.wantLs("/Anitsu/Animes/Letra C", "[＃AnimeNSK]_Corpse_Party/", "＃1/", "＃1 (2)/")
	dir := "/Anitsu/Animes/Letra C/[＃AnimeNSK]_Corpse_Party"
	l.wantLs(dir, "ep 01 [100％].mkv 50000", "Where is the café？.mkv 100")
	l.wantBytes(dir+"/ep 01 [100％].mkv", ep)
	l.wantBytes(dir+"/Where is the café？.mkv", ep[:100])

	n := c.lists.Load()
	l.wantLs(dir, "ep 01 [100％].mkv 50000", "Where is the café？.mkv 100")
	if got := c.lists.Load(); got != n {
		t.Errorf("listed the cloud again %d time(s)", got-n)
	}
	if resp, _ := l.do("PROPFIND", "/Anitsu/Animes/nothing", "Depth", "1"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing folder = %s", resp.Status)
	}
}

// The World Cloud doesn't list its top folder: it comes from the catalog.
func TestWorldCloud(t *testing.T) {
	ep := blob("ep", 3000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/0:/Ano [BD]/":
			fmt.Fprint(w, `{"data":{"files":[{"name":"ep01.mkv","mimeType":"video/x-matroska","size":"3000"}]}}`)
		case r.Method == http.MethodPost:
			fmt.Fprint(w, "OK")
		case r.URL.Path == "/0:/Ano [BD]/ep01.mkv":
			http.ServeContent(w, r, "f.mkv", time.Time{}, bytes.NewReader(ep))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := anitsu.NewPublicClient("")
	client.SetWorldsubBase(srv.URL)
	l := start(t, Sources{Client: client})
	if err := catalog.SaveWorldsubCache([]catalog.Entry{
		{Title: "Ano", Path: "worldsub:/0:", Name: "Ano [BD]"}, {Title: "Bo", Path: "worldsub:/0:/Filmes", Name: "Bo"},
	}); err != nil {
		t.Fatal(err)
	}
	l.wantLs("/", "World Cloud/") // not signed in: no Anitsu
	l.wantLs("/World Cloud", "Ano [BD]/", "Filmes∕Bo/")
	l.wantLs("/World Cloud/Ano [BD]", "ep01.mkv 3000")
	l.wantBytes("/World Cloud/Ano [BD]/ep01.mkv", ep)
}

// An app that gives up on a slow listing finds it ready the next time, and
// an old listing does while the source is down.
func TestSlowAndFailingListings(t *testing.T) {
	c := &cloud{files: map[string][]byte{"Animes/a.mkv": blob("a", 10)}}
	l := start(t, Sources{Client: c.client(t)})
	c.delay.Store(int64(400 * time.Millisecond))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := l.at(ctx, "/Anitsu/Animes"); err == nil {
		t.Fatal("the slow listing was not slow")
	}
	time.Sleep(600 * time.Millisecond)
	began := time.Now()
	if _, err := l.at(context.Background(), "/Anitsu/Animes"); err != nil || time.Since(began) > 200*time.Millisecond {
		t.Errorf("second try: %v after %s", err, time.Since(began))
	}
	c.delay.Store(0)
	l.wantLs("/Anitsu/Animes", "a.mkv 10")

	c.down.Store(true)
	dir := l.cloudDir("Animes")
	dir.mu.Lock()
	dir.at = time.Now().Add(-time.Hour)
	dir.mu.Unlock()
	l.wantLs("/Anitsu/Animes", "a.mkv 10")
	if resp, _ := l.do("PROPFIND", "/World Cloud", "Depth", "1"); resp.StatusCode == http.StatusMultiStatus {
		t.Error("a folder never listed can't be made up")
	}
}

func TestListsShowWhatTheyPointTo(t *testing.T) {
	needRclone(t)
	ep, song := blob("ep", 9000), blob("song", 4000)
	c := &cloud{files: map[string][]byte{"Animes/Letra F/Frieren/ep01.mkv": ep, "Animes/Letra F/Frieren/ep02.mkv": ep[:500], "Animes/Letra M/Movie.mkv": ep[:700]}}
	l := start(t, Sources{Client: c.client(t)})
	remote, local := ":local:"+t.TempDir(), t.TempDir()
	upload(t, remote, "Show", map[string][]byte{"S1/ep01.mkv": ep, "OST/01.flac": song})
	if err := os.WriteFile(filepath.Join(local, "here.mkv"), song, 0o644); err != nil {
		t.Fatal(err)
	}
	l.from.RemoteDir, l.from.Password = remote, key
	box := remote + "/Letra S/Show.tar.enc"
	if _, err := lists.Save("todo", []string{
		"Animes/Letra F/Frieren", "Animes/Letra M/Movie.mkv", "Animes/Letra M/Gone.mkv", "nyaa:1234567",
		"remote:" + box, "remote:" + box + "|Show/OST", "remote:" + box + "|Show/S1/ep01.mkv",
		"local:" + filepath.Join(local, "here.mkv"),
	}); err != nil {
		t.Fatal(err)
	}
	l.wantLs("/Lists", "todo/")
	l.wantLs("/Lists/todo", "Frieren/", "Movie.mkv 700", "Show/", "OST/", "ep01.mkv 9000", "here.mkv 4000")
	l.wantLs("/Lists/todo/Frieren", "ep01.mkv 9000", "ep02.mkv 500")
	l.wantBytes("/Lists/todo/Frieren/ep01.mkv", ep)
	l.wantBytes("/Lists/todo/OST/01.flac", song)
	l.wantBytes("/Lists/todo/ep01.mkv", ep)
	l.wantBytes("/Lists/todo/here.mkv", song)

	// The bytes in RAM belong to the entry: each request must find the same.
	ids := map[int]bool{}
	for _, p := range []string{"/Lists/todo/ep01.mkv", "/Lists/todo/ep01.mkv", "/Lists/todo/Show/S1/ep01.mkv", "/Backup/Letra S/Show/S1/ep01.mkv"} {
		c, err := l.at(context.Background(), p)
		if err != nil {
			t.Fatal(p, err)
		}
		ids[c.id] = true
	}
	if len(ids) != 1 {
		t.Errorf("one file is %d entries", len(ids))
	}

	// Saved again, or pointing elsewhere: seen at once.
	if _, err := lists.Save("todo", []string{"Animes/Letra M/Movie.mkv"}); err != nil {
		t.Fatal(err)
	}
	l.wantLs("/Lists/todo", "Movie.mkv 700")
	l.from.LocalDir = local
	l.wantLs("/Downloads", "here.mkv 4000")
	l.from.LocalDir = t.TempDir()
	l.wantLs("/Downloads")
}

func TestDownloadsFolder(t *testing.T) {
	dir := t.TempDir()
	ep := blob("ep", 6000)
	for name, data := range map[string][]byte{"Show/ep01.mkv": ep, ".tmp/x.mkv": ep, "Box.tar.enc": ep, "Box.part2.tar.enc": ep} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := start(t, Sources{LocalDir: dir})
	l.wantLs("/Downloads", "Show/", "Box/")
	l.wantBytes("/Downloads/Show/ep01.mkv", ep)
	for _, p := range []string{"/Downloads/../../etc/passwd", "/Downloads/.tmp/x.mkv", "/Downloads/Show/ep01.mkv/x"} {
		if resp, _ := l.do(http.MethodGet, strings.ReplaceAll(p, "..", "%2e%2e")); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %s", p, resp.Status)
		}
	}
}

// Players see nothing of what is beside a song, so its cover is inside: then it
// is as long as every listing says, however it is read.
func TestSongsCarryTheirCover(t *testing.T) {
	needRclone(t)
	isolate(t)
	var drawn bytes.Buffer
	if err := jpeg.Encode(&drawn, image.NewGray(image.Rect(0, 0, 200, 200)), nil); err != nil {
		t.Fatal(err)
	}
	pic, song := drawn.Bytes(), append(albumstest.MP3("TIT2", "Title"), blob("song", 1_500_000)...)
	files := map[string][]byte{"OST/Album/01.mp3": song, "OST/Album/02.ogg": song, "OST/Album/cover.jpg": pic}
	dir, remote := t.TempDir(), ":local:"+t.TempDir()
	for p, data := range files {
		p = filepath.Join(dir, "Show", p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, data, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	upload(t, remote, "Show", files)
	l := start(t, Sources{LocalDir: dir, RemoteDir: remote, Password: key}, func(o *Options) { o.CoverSongs = true })
	size := len(song) + albums.Room
	for _, album := range []string{"/Downloads/Show/OST/Album", "/Backup/Letra S/Show/OST/Album"} {
		l.wantLs(album, fmt.Sprintf("01.mp3 %d", size), fmt.Sprintf("02.ogg %d", len(song)), fmt.Sprintf("cover.jpg %d", len(pic)))
		if _, page := l.do(http.MethodGet, album+"/"); !bytes.Contains(page, []byte(transfer.FormatBytes(int64(size)))) {
			t.Errorf("%s: the page tells another length", album)
		}
		resp, whole := l.do(http.MethodGet, album+"/01.mp3")
		if resp.StatusCode != http.StatusOK || len(whole) != size || bytes.Count(whole, pic) != 1 || !bytes.HasSuffix(whole, song[1000:]) {
			t.Fatalf("%s: %s, %d bytes, not %d with the cover inside", album, resp.Status, len(whole), size)
		}
		l.wantBytes(album+"/01.mp3", whole)
		l.wantBytes(album+"/02.ogg", song)
		out, err := l.smbRun(User, pass, "lsf", "--format", "ps", ":smb:"+Share+album)
		if err != nil || !strings.Contains(out, fmt.Sprintf("01.mp3;%d\n", size)) {
			t.Errorf("%s over SMB: %q, %v", album, out, err)
		}
		for _, off := range []int{0, 1<<20 + 1} {
			if got, err := l.smbRun(User, pass, "cat", "--offset", strconv.Itoa(off), ":smb:"+Share+album+"/01.mp3"); err != nil || got != string(whole[off:]) {
				t.Errorf("%s over SMB from %d gave %d bytes, %v", album, off, len(got), err)
			}
		}
	}
}

func TestOnlyReadsAndOnlySignedIn(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.mkv"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := start(t, Sources{LocalDir: dir})
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPost, "MKCOL", "MOVE", "COPY", "PROPPATCH", "LOCK"} {
		if resp, _ := l.do(m, "/Downloads/a.mkv", "Destination", l.URL()+"b.mkv"); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s = %s", m, resp.Status)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "a.mkv")); err != nil || string(b) != "abc" {
		t.Errorf("the file changed: %q %v", b, err)
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND"} {
		for _, auth := range [][2]string{{}, {User, "wrong"}, {"other", pass}, {User, ""}} {
			req, _ := http.NewRequest(m, l.URL()+"Downloads/a.mkv", nil)
			if auth[0] != "" {
				req.SetBasicAuth(auth[0], auth[1])
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") || bytes.Contains(body, []byte("abc")) {
				t.Errorf("%s as %q = %s", m, auth, resp.Status)
			}
		}
	}
	if resp, _ := l.do(http.MethodOptions, "/"); resp.Header.Get("DAV") != "1" || strings.Contains(resp.Header.Get("Allow"), "PUT") {
		t.Errorf("OPTIONS = %v", resp.Header)
	}
	if resp, body := l.do("PROPFIND", "/", "Depth", "infinity"); resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("propfind-finite-depth")) {
		t.Errorf("everything at once = %s: %s", resp.Status, body)
	}
	if resp, _ := l.do(http.MethodHead, "/Downloads"); resp.StatusCode != http.StatusOK {
		t.Errorf("HEAD of a folder = %s", resp.Status)
	}
	if resp, _ := l.do(http.MethodHead, "/Downloads/a.mkv"); resp.StatusCode != http.StatusOK || resp.ContentLength != 3 {
		t.Errorf("HEAD of a file = %s, %d bytes", resp.Status, resp.ContentLength)
	}
	if resp, body := l.do(http.MethodGet, "/Downloads/"); resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`href="/Downloads/a.mkv"`)) {
		t.Errorf("page = %s: %s", resp.Status, body)
	}
}

// rclone has a WebDAV client that apps don't share code with.
func TestRcloneReadsTheLibrary(t *testing.T) {
	needRclone(t)
	ep := blob("ep", 70_000)
	c := &cloud{files: map[string][]byte{"Animes/[#x] a b/ep 01.mkv": ep}}
	l := start(t, Sources{Client: c.client(t)})
	hidden, err := exec.Command("rclone", "obscure", pass).Output()
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("rclone", append(args, "--webdav-url", l.URL(), "--webdav-user", User, "--webdav-pass", strings.TrimSpace(string(hidden)), "--config", os.DevNull)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("rclone %q: %v", args, err)
		}
		return out
	}
	if out := string(run("lsf", "-R", "--format", "ps", ":webdav:Anitsu")); !strings.Contains(out, "Animes/[＃x] a b/ep 01.mkv;70000\n") {
		t.Errorf("lsf:\n%s", out)
	}
	if out := run("cat", "--offset", "1000", ":webdav:Anitsu/Animes/[＃x] a b/ep 01.mkv"); !bytes.Equal(out, ep[1000:]) {
		t.Errorf("cat gave %d bytes", len(out))
	}
}

func TestPasswordsAreEasyToType(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		p := NewPassword()
		if len(p) != 14 || p[4] != '-' || p[9] != '-' || strings.Trim(p, "abcdefghjkmnpqrstuvwxyz23456789-") != "" || seen[p] {
			t.Fatalf("password %q", p)
		}
		seen[p] = true
	}
}

func TestPortInUse(t *testing.T) {
	l := start(t, Sources{})
	port := 0
	fmt.Sscan(l.Port(), &port)
	_, err := Start(context.Background(), Options{Port: port, Password: pass, Sources: func() Sources { return Sources{} }})
	if err == nil || !strings.Contains(err.Error(), "library_port") {
		t.Errorf("err = %v", err)
	}
}

func TestBackupOnSeveralRemotes(t *testing.T) {
	needRclone(t)
	l := start(t, Sources{})
	one, two := ":local:"+t.TempDir(), ":local:"+t.TempDir()
	ep1, ep2, other := blob("one", 100_000), blob("two", 90_000), blob("x", 5000)
	upload(t, one, "Frieren", map[string][]byte{"ep01.mkv": ep1})
	upload(t, two, "Akira", map[string][]byte{"movie.mkv": other})
	archive.SetBackupRemotes([]string{one, two})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	src := filepath.Join(t.TempDir(), "Frieren")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ep02.mkv"), ep2, 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: two, RemoteChosen: true, Password: key, DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
	l.from = Sources{RemoteDir: one, Password: key}

	l.wantLs("/Backup", "Letra A/", "Letra F/")
	l.wantLs("/Backup/Letra A", "Akira/")
	l.wantLs("/Backup/Letra F/Frieren", "ep01.mkv 100000", "ep02.mkv 90000") // half on each
	l.wantBytes("/Backup/Letra F/Frieren/ep01.mkv", ep1)
	l.wantBytes("/Backup/Letra F/Frieren/ep02.mkv", ep2)
	l.wantBytes("/Backup/Letra A/Akira/movie.mkv", other)
}

func TestContinueWatching(t *testing.T) {
	l := start(t, Sources{})
	dl := t.TempDir()
	show := filepath.Join(dl, "Sousou no Frieren", "S1")
	if err := os.MkdirAll(show, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ep := range []string{"ep01.mkv", "ep02.mkv", "ep02.ass", "ep03.mkv", "ep10.mkv"} {
		if err := os.WriteFile(filepath.Join(show, ep), []byte(ep), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	l.opts.Watch = store
	l.from = Sources{LocalDir: dl}
	l.wantLs("/", "Downloads/")

	ep2 := filepath.Join(show, "ep02.mkv")
	store.Put(watch.Episode{Anime: "Sousou no Frieren", Rel: "S1/ep02.mkv", Target: ep2, Dir: show, At: time.Now().Add(-time.Hour)})
	store.Put(watch.Episode{Anime: "On another device", Rel: "ep01.mkv", Target: "/home/other/Anime/ep01.mkv", Dir: "/home/other/Anime", At: time.Now()})
	l.wantLs("/", "Continue watching/", "Downloads/")
	l.wantLs("/Continue watching", "Sousou no Frieren/")
	l.wantLs("/Continue watching/Sousou no Frieren", "ep02.mkv 8", "ep02.ass 8", "ep03.mkv 8", "ep10.mkv 8")
	l.wantBytes("/Continue watching/Sousou no Frieren/ep03.mkv", []byte("ep03.mkv"))

	// An app that kept the address from when aniCLI spoke another language.
	defer i18n.Set(i18n.Lang())
	const also = "/Continuar assistindo/Sousou no Frieren/ep03.mkv"
	l.wantBytes(also, []byte("ep03.mkv"))
	l.wantBytes("/Baixados/Sousou no Frieren/S1/ep03.mkv", []byte("ep03.mkv"))
	i18n.Set(i18n.Portuguese)
	l.wantLs("/", "Baixados/", "Continuar assistindo/")
	l.wantBytes(also, []byte("ep03.mkv"))
	l.wantBytes("/Continue watching/Sousou no Frieren/ep03.mkv", []byte("ep03.mkv"))
	i18n.Set(i18n.English)

	store.Put(watch.Episode{Anime: "Sousou no Frieren", Rel: "S1/ep02.mkv", Target: ep2, Dir: show, Watched: true, At: time.Now().Add(-time.Hour)})
	l.wantLs("/Continue watching/Sousou no Frieren", "ep03.mkv 8", "ep10.mkv 8")
}
