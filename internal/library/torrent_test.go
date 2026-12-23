package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/config"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

// swarms is a made-up Nyaa. Each of its torrents has a seeder of its own for
// every session that joins it.
type swarms struct {
	t     *testing.T
	asked atomic.Int32 // for what describes a torrent

	mu       sync.Mutex
	releases map[string]*release // by ID
	joined   []string            // IDs
}

type release struct {
	name  string
	files map[string][]byte // "" is that of a torrent that is a single file
	info  metainfo.MetaInfo
	wait  chan struct{} // it is described once this is closed
}

func newSwarms(t *testing.T) *swarms {
	t.Helper()
	sw := &swarms{t: t, releases: make(map[string]*release)}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw.asked.Add(1)
		rel := sw.release(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/download/"), ".torrent"))
		if rel == nil {
			http.NotFound(w, r)
			return
		}
		if rel.wait != nil {
			select {
			case <-rel.wait:
			case <-r.Context().Done():
				return
			}
		}
		_ = rel.info.Write(w)
	}))
	old := testTorrents
	testTorrents = func(target string, opts *player.ResolveOptions) {
		opts.NyaaBaseURL, opts.DisableTorrentNet = site.URL, true
		if opts.ListOnly {
			return
		}
		id := strings.TrimPrefix(target, "nyaa:")
		sw.mu.Lock()
		sw.joined = append(sw.joined, id)
		sw.mu.Unlock()
		if rel := sw.release(id); rel != nil {
			sw.seed(rel, opts)
		}
	}
	t.Cleanup(func() { testTorrents = old; site.Close() })
	return sw
}

func (r *release) write(t *testing.T, dir string) {
	for name, data := range r.files {
		p := filepath.Join(dir, r.name, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Error(err)
		}
	}
}

func (sw *swarms) add(id, name string, files map[string][]byte) *release {
	sw.t.Helper()
	r := &release{name: name, files: files}
	dir := sw.t.TempDir()
	r.write(sw.t, dir)
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(filepath.Join(dir, name)); err != nil {
		sw.t.Fatal(err)
	}
	var err error
	if r.info.InfoBytes, err = bencode.Marshal(info); err != nil {
		sw.t.Fatal(err)
	}
	sw.mu.Lock()
	sw.releases[id] = r
	sw.mu.Unlock()
	return r
}

func (sw *swarms) release(id string) *release {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.releases[id]
}

func (sw *swarms) seed(r *release, opts *player.ResolveOptions) {
	dir := sw.t.TempDir()
	r.write(sw.t, filepath.Join(dir, r.info.HashInfoBytes().HexString()))
	seeder, err := nyaa.NewSession(dir, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		sw.t.Error(err)
		return
	}
	sw.t.Cleanup(func() { seeder.Close(false) })
	st, err := seeder.Client.AddTorrent(&r.info)
	if err == nil {
		err = st.VerifyDataContext(context.Background())
	}
	if err != nil {
		sw.t.Error(err)
	}
	opts.TorrentPeers = seeder.PeerInfo()
}

// wantJoined fails unless those are the torrents that were joined so far.
func (sw *swarms) wantJoined(ids ...string) {
	sw.t.Helper()
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if !slices.Equal(sw.joined, ids) {
		sw.t.Errorf("joined %q, want %q", sw.joined, ids)
	}
}

func saveList(t *testing.T, name string, targets ...string) {
	t.Helper()
	if _, err := lists.Save(name, targets); err != nil {
		t.Fatal(err)
	}
}

// play opens the file at p as an app does, and reads n bytes of it. It stays
// open until close.
func (l *lib) play(p string, n int) (got []byte, close func(), err error) {
	l.t.Helper()
	rs, err := files{l.Server}.Open(l.t.Context(), p)
	if err != nil {
		return nil, nil, err
	}
	got = make([]byte, n)
	if _, err := io.ReadFull(rs, got); err != nil {
		rs.Close()
		return nil, nil, err
	}
	return got, func() { rs.Close() }, nil
}

func (l *lib) wantOpen(targets ...string) {
	l.t.Helper()
	got := l.Open()
	slices.Sort(got)
	if !slices.Equal(got, targets) {
		l.t.Errorf("open: %q, want %q", got, targets)
	}
}

func inside(t *testing.T, dir string) (names []string) {
	t.Helper()
	found, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		names = append(names, f.Name())
	}
	return names
}

// The torrents of a list are folders like all others. They are joined once an
// app opens a file of them.
func TestTorrentsOfLists(t *testing.T) {
	sw := newSwarms(t)
	ep1, ep2, ova, film := blob("um", 300_000), blob("dois", 250_000), blob("ova", 90_000), blob("filme", 200_000)
	sw.add("1001", "[Grp] Show (1080p)", map[string][]byte{"S1/Show - 01.mkv": ep1, "S1/Show - 02.mkv": ep2, "OVA/Show - OVA.mkv": ova, "leia.txt": []byte("oi")})
	sw.add("1002", "Filme #1 100%.mkv", map[string][]byte{"": film})
	temp := t.TempDir()
	l := start(t, Sources{TempDir: temp})
	saveList(t, "fila", "nyaa:1001", "nyaa:1002", "nyaa:1002|Filme #1 100%.mkv", "nyaa:1002|Outro.mkv", "nyaa:1001|S1", "nyaa:1001|OVA/Show - OVA.mkv", "nyaa:1001|S1/Show - 03.mkv", "nyaa:1001|leia.txt/x", "nyaa:4040")

	l.wantLs("/Listas/fila", "[Grp] Show (1080p)/", "Filme ＃1 100％.mkv 200000", "Filme ＃1 100％ (2).mkv 200000", "S1/", "Show - OVA.mkv 90000")
	l.wantLs("/Listas/fila/[Grp] Show (1080p)", "OVA/", "S1/", "leia.txt 2")
	l.wantLs("/Listas/fila/[Grp] Show (1080p)/S1", "Show - 01.mkv 300000", "Show - 02.mkv 250000")
	l.wantLs("/Listas/fila/S1", "Show - 01.mkv 300000", "Show - 02.mkv 250000")
	if resp, _ := l.do(http.MethodHead, "/Listas/fila/S1/Show - 01.mkv"); resp.ContentLength != 300_000 {
		t.Errorf("HEAD = %s, %d bytes", resp.Status, resp.ContentLength)
	}
	sw.wantJoined()
	if n := sw.asked.Load(); n > 4 { // that which is gone is looked for in two places
		t.Errorf("the site was asked %d times about 3 torrents", n)
	}
	if left := inside(t, temp); len(left) != 0 {
		t.Errorf("listing made %q", left)
	}
	if st := l.Stats(); st.Swarm != "" || !strings.Contains(st.Err, "404") {
		t.Errorf("stats = %+v", st)
	}

	l.wantBytes("/Listas/fila/[Grp] Show (1080p)/S1/Show - 01.mkv", ep1)
	l.wantBytes("/Listas/fila/S1/Show - 02.mkv", ep2)
	l.wantBytes("/Listas/fila/Show - OVA.mkv", ova)
	l.wantBytes("/Listas/fila/Filme ＃1 100％.mkv", film)
	l.wantBytes("/Listas/fila/Filme ＃1 100％ (2).mkv", film)
	sw.wantJoined("1001", "1002")
	l.wantOpen("nyaa:1001", "nyaa:1002")

	got, closeIt, err := l.play("/Listas/fila/S1/Show - 01.mkv", 1000)
	if err != nil || !bytes.Equal(got, ep1[:1000]) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	if st := l.Stats(); strings.Count(st.Swarm, "swarm: ") != 1 { // the other isn't read
		t.Errorf("swarm: %q", st.Swarm)
	}
	closeIt()
	if st := l.Stats(); st.Swarm != "" {
		t.Errorf("swarm once nobody reads: %q", st.Swarm)
	}
	if left := inside(t, temp); len(left) != 2 {
		t.Errorf("played in %q", left)
	}
	if _, _, err := l.play("/Listas/fila/S1/Show - 01.mkv", 1000); err != nil { // and it goes on being read
		t.Fatal(err)
	}
	l.Close()
	if left := inside(t, temp); len(left) != 0 {
		t.Errorf("left on the disk: %q", left)
	}
}

func TestTorrentsOverSMB(t *testing.T) {
	needRclone(t)
	sw := newSwarms(t)
	ep := blob("um", 2_500_000)
	sw.add("1001", "[Grp] Show", map[string][]byte{"Show - 01.mkv": ep, "Show - 02.mkv": blob("dois", 70_000)})
	l := start(t, Sources{TempDir: t.TempDir()})
	saveList(t, "fila", "nyaa:1001")
	out, err := l.smbRun(User, pass, "lsf", "-R", "--format", "ps", ":smb:"+Share+"/Listas")
	if err != nil || !strings.Contains(out, "fila/[Grp] Show/Show - 01.mkv;2500000\n") {
		t.Fatalf("lsf: %v\n%s", err, out)
	}
	sw.wantJoined()
	for _, off := range []int{0, 1<<20 + 1, len(ep) - 10} {
		got, err := l.smbRun(User, pass, "cat", "--offset", fmt.Sprint(off), ":smb:"+Share+"/Listas/fila/[Grp] Show/Show - 01.mkv")
		if err != nil || got != string(ep[off:]) {
			t.Errorf("from %d: %d bytes, %v", off, len(got), err)
		}
	}
	sw.wantJoined("1001")
}

// quick changes how long torrents may take.
func quick(t *testing.T, wait, retry time.Duration) {
	w, r := torrentWait, torrentRetry
	torrentWait, torrentRetry = wait, retry
	t.Cleanup(func() { torrentWait, torrentRetry = w, r })
}

// A list isn't held up by a torrent that is slow to tell what it has. That is
// there later.
func TestSlowTorrentsComeLater(t *testing.T) {
	quick(t, 300*time.Millisecond, time.Minute)
	sw := newSwarms(t)
	ep := blob("um", 50_000)
	slow := sw.add("1001", "Slow.mkv", map[string][]byte{"": ep})
	slow.wait = make(chan struct{})
	sw.add("1002", "Fast.mkv", map[string][]byte{"": ep[:9]})
	l := start(t, Sources{TempDir: t.TempDir()})
	saveList(t, "fila", "nyaa:1001", "nyaa:1002")

	began := time.Now()
	l.wantLs("/Listas/fila", "Fast.mkv 9")
	if d := time.Since(began); d < 250*time.Millisecond || d > 2*time.Second {
		t.Errorf("the list took %s", d)
	}
	began = time.Now()
	for range 5 {
		l.wantLs("/Listas/fila", "Fast.mkv 9")
	}
	if d := time.Since(began); d > 250*time.Millisecond { // it waited enough already
		t.Errorf("again, it took %s", d)
	}
	if n := sw.asked.Load(); n != 2 {
		t.Errorf("asked %d times about 2 torrents", n)
	}
	// Only so many are asked at once, which doesn't make the list slower.
	// Magnets, which may take longer still, have turns of their own.
	var many []string
	for i := range 12 {
		id := fmt.Sprint(2000 + i)
		sw.add(id, "x.mkv", map[string][]byte{"": ep[:9]}).wait = slow.wait
		many = append(many, "nyaa:"+id)
	}
	saveList(t, "outra", append(many, "nyaa:1002")...)
	began = time.Now()
	l.wantLs("/Listas/outra", "Fast.mkv 9")
	if d := time.Since(began); d > 550*time.Millisecond {
		t.Errorf("a list with 12 slow ones took %s", d)
	}
	saveList(t, "outra", "nyaa:magnet:?xt=urn:btih:nada&tr=http://127.0.0.1:1/announce")
	l.wantLs("/Listas/outra")
	if st := l.Stats(); !strings.Contains(st.Err, "magnet inválido") {
		t.Errorf("the magnet waits for the others: %q", st.Err)
	}
	close(slow.wait)
	for deadline := time.Now().Add(5 * time.Second); len(l.ls("/Listas/fila")) < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	l.wantLs("/Listas/fila", "Fast.mkv 9", "Slow.mkv 50000")
	l.wantBytes("/Listas/fila/Slow.mkv", ep)
}

// What couldn't be found isn't looked for at once again: apps list a folder
// for each file they open there.
func TestTorrentsThatFailedAreAskedAgainLater(t *testing.T) {
	quick(t, 5*time.Second, 400*time.Millisecond)
	sw := newSwarms(t)
	l := start(t, Sources{TempDir: t.TempDir()})
	saveList(t, "fila", "nyaa:1001")
	l.wantLs("/Listas/fila")
	n := sw.asked.Load()
	for range 5 {
		l.wantLs("/Listas/fila")
	}
	if again := sw.asked.Load(); n == 0 || again != n {
		t.Errorf("asked %d times, then %d", n, again)
	}
	sw.add("1001", "Show.mkv", map[string][]byte{"": blob("um", 10)})
	l.wantLs("/Listas/fila")
	time.Sleep(450 * time.Millisecond)
	l.wantLs("/Listas/fila", "Show.mkv 10")
}

// Each open torrent takes a session and what came of it on the disk, so the
// one left longest ago makes way for the next. One that is read stays.
func TestFewTorrentsAreOpen(t *testing.T) {
	sw := newSwarms(t)
	temp := t.TempDir()
	l := start(t, Sources{TempDir: temp})
	var targets []string
	for i := 1; i <= 6; i++ {
		id := fmt.Sprint(1000 + i)
		sw.add(id, "Show - "+id+".mkv", map[string][]byte{"": blob(id, 40_000)})
		targets = append(targets, "nyaa:"+id)
	}
	saveList(t, "fila", targets...)
	play := func(id string) (close func()) {
		t.Helper()
		got, closeIt, err := l.play("/Listas/fila/Show - "+id+".mkv", 40_000)
		if err != nil || !bytes.Equal(got, blob(id, 40_000)) {
			t.Fatalf("%s: %d bytes, %v", id, len(got), err)
		}
		return closeIt
	}
	if err := os.WriteFile(filepath.Join(temp, "aqui.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.from.LocalDir = temp
	first := play("1001") // and it goes on being read
	play("1002")()
	play("1003")()
	l.wantOpen("nyaa:1001", "nyaa:1002", "nyaa:1003")
	if _, closeIt, err := l.play("/Baixados/aqui.mkv", 1); err != nil { // only torrents make way, and only for each other
		t.Fatal(err)
	} else {
		closeIt()
	}
	l.wantOpen("local:"+temp+"/aqui.mkv", "nyaa:1001", "nyaa:1002", "nyaa:1003")
	l.from.LocalDir = ""
	for src := range maps.Keys(l.opened) {
		if !src.torrent {
			src.close()
		}
	}
	play("1002")() // so it isn't the one left longest ago
	play("1004")()
	l.wantOpen("nyaa:1001", "nyaa:1002", "nyaa:1004")
	fourth, fifth := play("1004"), play("1005")
	l.wantOpen("nyaa:1001", "nyaa:1004", "nyaa:1005")
	sixth := play("1006") // the others are all read
	l.wantOpen("nyaa:1001", "nyaa:1004", "nyaa:1005", "nyaa:1006")
	if n := len(inside(t, temp)); n != 4+1 {
		t.Errorf("%d torrents on the disk", n-1)
	}
	for _, done := range []func(){first, fourth, fifth, sixth} {
		done()
	}
	play("1002")()
	l.wantOpen("nyaa:1002", "nyaa:1005", "nyaa:1006")
	sw.wantJoined("1001", "1002", "1003", "1004", "1005", "1006", "1002")
}

// Torrents that nobody reads are closed for one there is no room for.
func TestTorrentsMakeRoomForEachOther(t *testing.T) {
	sw := newSwarms(t)
	sw.add("1001", "Um.mkv", map[string][]byte{"": blob("um", 300_000)})
	sw.add("1002", "Dois.mkv", map[string][]byte{"": blob("dois", 200_000)})
	sw.add("1003", "Três", map[string][]byte{"a.mkv": blob("a", 40_000), "b.mkv": blob("b", 250_000)})
	temp := t.TempDir()
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room {
		n := int64(400_000)
		_ = filepath.WalkDir(temp, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				n -= transfer.OnDisk(p)
			}
			return nil
		})
		return transfer.Room{Bytes: max(0, n)}
	}
	l := start(t, Sources{TempDir: temp})
	saveList(t, "fila", "nyaa:1001", "nyaa:1002", "nyaa:1003")

	_, closeIt, err := l.play("/Listas/fila/Um.mkv", 300_000)
	if err != nil {
		t.Fatal(err)
	}
	var full *transfer.NoRoomError
	if _, _, err := l.play("/Listas/fila/Dois.mkv", 10); !errors.As(err, &full) {
		t.Errorf("without room, while the other is read: %v", err)
	}
	if st := l.Stats(); !strings.Contains(st.Err, "Dois.mkv não cabe em ") {
		t.Errorf("trouble: %q", st.Err)
	}
	closeIt()
	l.wantBytes("/Listas/fila/Dois.mkv", blob("dois", 200_000))
	l.wantOpen("nyaa:1002")

	// The same once a torrent is open, for a file of it.
	if _, closeIt, err = l.play("/Listas/fila/Três/a.mkv", 40_000); err != nil {
		t.Fatal(err)
	}
	closeIt()
	l.wantOpen("nyaa:1002", "nyaa:1003")
	l.wantBytes("/Listas/fila/Três/b.mkv", blob("b", 250_000))
	l.wantOpen("nyaa:1003")
	sw.wantJoined("1001", "1002", "1002", "1002", "1003")
}

// Apps open files to make thumbnails of them: that doesn't fetch them.
func TestLookingIntoATorrentIsCheap(t *testing.T) {
	sw := newSwarms(t)
	temp := t.TempDir()
	ep := bytes.Repeat(blob("um", 1<<20), 24)
	sw.add("1001", "Show.mkv", map[string][]byte{"": ep})
	l := start(t, Sources{TempDir: temp})
	saveList(t, "fila", "nyaa:1001")
	_, closeIt, err := l.play("/Listas/fila/Show.mkv", 1000)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	closeIt()
	var n int64
	_ = filepath.WalkDir(temp, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			n += transfer.OnDisk(p)
		}
		return nil
	})
	if n > 12<<20 {
		t.Errorf("%d MiB came", n>>20)
	}
}

// What a torrent says of its disk and its swarm is there for the window, while
// it is read.
func TestStatsOfTorrents(t *testing.T) {
	l := start(t, Sources{})
	open := func(torrent bool, refs int, status, trouble string) {
		of := &player.Library{}
		of.AddStatus(func() string { return status })
		of.AddTrouble(func() string { return trouble })
		src := l.source(status, 0)
		src.torrent, src.lib, src.refs = torrent, of, refs
		l.track(src)
	}
	open(true, 0, "idle", "idle")
	open(false, 1, "container", "container")
	if st := l.Stats(); st.Swarm != "" || st.Err != "" {
		t.Errorf("stats = %+v", st)
	}
	open(true, 1, "swarm: 3 seeders", "")
	_ = l.note(errors.New("something else"))
	if st := l.Stats(); st.Swarm != "swarm: 3 seeders" || st.Err != "something else" {
		t.Errorf("stats = %+v", st)
	}
	open(true, 2, "swarm: 5 seeders", "disco quase cheio")
	st := l.Stats()
	if st.Err != "disco quase cheio" || st.Swarm != "swarm: 3 seeders · swarm: 5 seeders" {
		t.Errorf("stats = %+v", st)
	}
}

func TestSourcesOfSettings(t *testing.T) {
	s := config.Settings{DefaultRemote: "drive:Anime", DownloadDir: "/dl", TempDir: "/big", NyaaBaseURL: "http://nyaa.example", RcloneBin: "rc", RcloneFlags: []string{"-x"}}
	got := SourcesOf(s, nil, "senha")
	if got.Client == nil || !got.Client.IsPublicOnly() {
		t.Error("without a session there is only what is public")
	}
	got.Client = nil
	if want := (Sources{
		RemoteDir: "drive:Anime", LocalDir: "/dl", Password: "senha", RcloneBin: "rc", RcloneFlags: []string{"-x"},
		NyaaBaseURL: "http://nyaa.example", TempDir: "/big", FallbackTempDir: "/dl/.tmp",
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// What is being watched of a torrent is gone on with there. One of a single
// episode has no next.
func TestContinueWithTorrents(t *testing.T) {
	quick(t, 300*time.Millisecond, time.Minute)
	sw := newSwarms(t)
	eps := map[string][]byte{"S1/Show - 01.mkv": blob("um", 9000), "S1/Show - 02.mkv": blob("dois", 9100), "S1/Show - 03.mkv": blob("tres", 9200), "S2/Show - 04.mkv": blob("x", 10)}
	sw.add("1001", "Show", eps)
	sw.add("1002", "Weekly - 05.mkv", map[string][]byte{"": blob("w", 8000)})
	slow := sw.add("1003", "Slow - 01.mkv", map[string][]byte{"": blob("s", 8000)})
	slow.wait = make(chan struct{})
	store := watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	l := start(t, Sources{TempDir: t.TempDir()})
	l.opts.Watch = store
	put := func(anime, target, dir string, watched bool) {
		rel := target[strings.LastIndexAny(target, "/|")+1:]
		store.Put(watch.Episode{Anime: anime, Rel: rel, Target: target, Dir: dir, Watched: watched, At: time.Now()})
	}
	put("Show", "nyaa:1001|S1/Show - 02.mkv", "nyaa:1001|S1", false)
	put("Weekly", "nyaa:1002|Weekly - 05.mkv", "nyaa:1002", false)
	put("Gone", "nyaa:4040|Gone - 01.mkv", "nyaa:4040", false)
	l.wantLs("/", "Continuar assistindo/")
	l.wantLs("/Continuar assistindo", "Gone/", "Show/", "Weekly/")
	if n := sw.asked.Load(); n != 0 {
		t.Errorf("the site was asked %d times for that", n)
	}
	l.wantLs("/Continuar assistindo/Show", "Show - 02.mkv 9100", "Show - 03.mkv 9200")
	l.wantLs("/Continuar assistindo/Weekly", "Weekly - 05.mkv 8000")
	if resp, _ := l.do("PROPFIND", "/Continuar assistindo/Gone", "Depth", "1"); resp.StatusCode == http.StatusMultiStatus {
		t.Errorf("a torrent that is gone = %s", resp.Status)
	}
	l.wantBytes("/Continuar assistindo/Show/Show - 03.mkv", eps["S1/Show - 03.mkv"])

	put("Show", "nyaa:1001|S1/Show - 02.mkv", "nyaa:1001|S1", true)
	put("Weekly", "nyaa:1002|Weekly - 05.mkv", "nyaa:1002", true)
	put("Slow", "nyaa:1003|Slow - 01.mkv", "nyaa:1003", true)
	l.wantLs("/Continuar assistindo", "Gone/", "Show/", "Slow/") // nobody knows yet whether there is more of it
	if resp, _ := l.do("PROPFIND", "/Continuar assistindo/Slow", "Depth", "1"); resp.StatusCode != http.StatusBadGateway || !strings.Contains(l.Stats().Err, "demorando") {
		t.Errorf("a torrent that is slow = %s, %q", resp.Status, l.Stats().Err)
	}
	l.wantLs("/Continuar assistindo/Show", "Show - 03.mkv 9200")
	close(slow.wait)
	for deadline := time.Now().Add(5 * time.Second); len(l.ls("/Continuar assistindo")) > 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	l.wantLs("/Continuar assistindo", "Gone/", "Show/")
	put("Show", "nyaa:1001|S1/Show - 03.mkv", "nyaa:1001|S1", true)
	l.wantLs("/Continuar assistindo", "Gone/")
}
