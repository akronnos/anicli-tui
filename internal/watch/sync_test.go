package watch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// devices are the stores of two devices, each with its own file.
type devices struct {
	pc, phone *marks
}

func newDevices(t *testing.T) devices {
	clk := newClock()
	dev := func() *marks { return &marks{newStore(t, clk, "Sousou no Frieren"), t, clk} }
	return devices{dev(), dev()}
}

func (m *marks) export() []byte {
	m.t.Helper()
	data, err := m.Export()
	if err != nil {
		m.t.Fatal(err)
	}
	return data
}

// sync has both know what each did, and says how many episodes were new to
// the PC and to the phone.
func (d devices) sync() (toPC, toPhone int) {
	t := d.pc.t
	t.Helper()
	a, b := d.pc.export(), d.phone.export()
	both, err := Merge(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if other, _ := Merge(b, a); !bytes.Equal(other, both) {
		t.Errorf("the other way round it is\n%s\nnot\n%s", other, both)
	}
	for _, known := range [][]byte{a, b, both, nil} {
		if again, _ := Merge(both, known); !bytes.Equal(again, both) {
			t.Errorf("with what is known already it is\n%s\nnot\n%s", again, both)
		}
	}
	for _, m := range []*marks{d.pc, d.phone} {
		time.Sleep(5 * time.Millisecond) // a newer modification time
		if err := m.Import(both); err != nil {
			t.Fatal(err)
		}
		if got := m.export(); !bytes.Equal(got, both) {
			t.Errorf("a device has\n%s\nnot\n%s", got, both)
		}
	}
	return News(a, both), News(b, both)
}

func TestWatchedOnTwoDevices(t *testing.T) {
	d := newDevices(t)
	pc, phone := d.pc, d.phone
	want := func(watched, status string) {
		t.Helper()
		pc.want(watched, status)
		phone.want(watched, status)
	}
	news := func(pc, phone int) {
		t.Helper()
		if a, b := d.sync(); a != pc || b != phone {
			t.Errorf("%d new to the PC and %d to the phone, want %d and %d", a, b, pc, phone)
		}
	}
	if data := pc.export(); data != nil {
		t.Errorf("nothing was watched, and it gives %s", data)
	}

	pc.play(ep(4), 24)
	pc.play(ep(5), 12)
	news(0, 2)
	want("4", "Stopped at ep 5, at 12 of 24 min")
	news(0, 0)

	// It goes on there, and then here.
	phone.play(ep(5), 20)
	news(1, 0)
	want("4", "Stopped at ep 5, at 20 of 24 min")
	pc.play(ep(5), 24)
	pc.SetMAL("Sousou no Frieren", func(Episode) bool { return true }, MALDone)
	news(0, 2)
	want("4 5", "Next: ep 6")
	if p := phone.Pending(); len(p) != 0 {
		t.Errorf("the phone asks MAL again of %+v", p)
	}

	// Each did something meanwhile: of each episode, the last thing counts.
	pc.unmark(ep(5))
	phone.mark(ep(7))
	pc.mark(ep(4))
	phone.unmark(ep(4))
	news(2, 1)
	want("7", "Next: ep 8")

	// Taken out of the list there, it is gone here until played again.
	phone.clk.wait(time.Minute)
	phone.Hide("Sousou no Frieren")
	news(0, 0)
	want("7", "")
	phone.play(ep(8), 7)
	pc.Hide("Sousou no Frieren")
	news(1, 0)
	want("7", "")
	pc.play(ep(8), 9)
	news(0, 1)
	want("7", "Stopped at ep 8, at 9 of 24 min")

	// Learned at once in two ways, both keep the same one: of the longer look.
	e := pc.Of(ep(8))[0]
	for _, minute := range []float64{11, 10} {
		e.Position, e.Seen = minute*60, minute*60
		pc.Put(e)
		e.Position, e.Seen = 10.5*60, 10.5*60
		phone.Put(e)
		d.sync()
		if a, b := pc.Of(ep(8))[0], phone.Of(ep(8))[0]; a != b || a.Seen < 10.5*60 {
			t.Errorf("the PC has %+v, the phone %+v", a, b)
		}
	}
	e.Position = 0
	pc.Put(e)
	d.sync()
	want("7", "Stopped at ep 8, at 10 of 24 min")

	// What can't be read changes nothing.
	was := pc.export()
	if err := pc.Import([]byte(`{"episodes":[{"anime`)); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Errorf("error %v", err)
	}
	if _, err := Merge(was, []byte("[]")); err == nil {
		t.Error("a list was taken for what was watched")
	}
	if err := pc.Import(nil); err != nil || !bytes.Equal(pc.export(), was) {
		t.Errorf("nothing changed it: %v", err)
	}
}

// What a player tells of while a sync runs isn't lost to it.
func TestImportWhilePlaying(t *testing.T) {
	d := newDevices(t)
	d.phone.play(ep(1), 24)
	d.phone.play(ep(2), 24)
	theirs := d.phone.export()

	it := ep(3)
	sh := d.pc.open(t, d.pc.clk, it.Origin, it.Path, it.Source, it.Size, 1440, true)
	sh.play(10 * 60)
	if err := New(d.pc.path, nil).Import(theirs); err != nil { // as the sync does: with a store of its own
		t.Fatal(err)
	}
	sh.play(2*60 + 5)
	sh.h.Close()
	d.pc.want("1 2", "Stopped at ep 3, at 12 of 24 min")
}

// Played on another device, an episode is gone on with from where this one
// has it.
func TestGoingOnFromAnotherDevice(t *testing.T) {
	disk := t.TempDir()
	dl := filepath.Join(disk, "Downloads")
	write := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write(filepath.Join(dl, "Akira", "Akira.mkv"))
	write(filepath.Join(dl, "Monster", "S1", "Monster - 01.mkv"))
	write(paths.LocalPath(dl, "Zero 2: The End/x.mkv"))
	mine := write(filepath.Join(disk, "Elsewhere", "Monster", "S2", "Monster - 02.mkv"))
	box := write(filepath.Join(disk, "Box.tar.enc"))

	clk := newClock()
	s := newStore(t, clk, "Animes/Letra M/Monster", "Animes/Letra A/Akira")
	s.downloads = func() string { return dl }
	const gone = "/home/other/Anime"
	for name, c := range map[string]struct {
		anime, rel, dir string // as it was played; dir + the file's name is the target
		want            string // the folder it goes on from; "" = none
	}{
		"on Anitsu":                {"Monster", "S1/Monster - 01.mkv", "Animes/Letra M/Monster/S1", "Animes/Letra M/Monster/S1"},
		"in the backup":            {"Monster", "S1/Monster - 01.mkv", "remote:g:Animes/Monster.tar.enc|Monster/S1", "remote:g:Animes/Monster.tar.enc|Monster/S1"},
		"in a remote folder":       {"Monster", "S1/Monster - 01.mkv", "g:Animes/Monster/S1", "g:Animes/Monster/S1"},
		"in a torrent":             {"Monster", "S1/Monster - 01.mkv", "nyaa:123|S1", "nyaa:123|S1"},
		"on this disk":             {"Monster", "S2/Monster - 02.mkv", filepath.Dir(mine), filepath.Dir(mine)},
		"in a container here":      {"Box", "ep1.mkv", "remote:" + box + "|Box", "remote:" + box + "|Box"},
		"downloaded here too":      {"Monster", "S1/Monster - 01.mkv", gone + "/Monster/S1", filepath.Join(dl, "Monster", "S1")},
		"downloaded, one folder":   {"Akira", "Akira.mkv", gone + "/Akira", filepath.Join(dl, "Akira")},
		"from Windows":             {"Akira", "Akira.mkv", `C:\Users\other\Akira`, filepath.Join(dl, "Akira")},
		"another name here":        {"Zero 2: The End", "x.mkv", gone + "/Zero 2", filepath.Dir(paths.LocalPath(dl, "Zero 2: The End/x.mkv"))},
		"another season":           {"Monster", "S2/Monster - 02.mkv", gone + "/Monster/S2", "Animes/Letra M/Monster/S2"},
		"in a container there":     {"Monster", "S3/Monster - 02.mkv", "remote:" + gone + "/Monster.tar.enc|Monster/S3", "Animes/Letra M/Monster/S3"},
		"written another way":      {"MONSTER!", "Monster - 02.mkv", gone + "/MONSTER!", "Animes/Letra M/Monster"},
		"nowhere":                  {"Mushishi", "S1/Mushishi - 02.mkv", gone + "/Mushishi/S1", ""},
		"a container, nowhere":     {"Mushishi", "S1/Mushishi - 02.mkv", "remote:" + gone + "/Mushishi.tar.enc|Mushishi/S1", ""},
		"a file on a remote's top": {"Mushishi", "Mushishi - 02.mkv", "g:", "g:"},
	} {
		t.Run(name, func(t *testing.T) {
			sep := "/"
			if strings.Contains(c.dir, `\`) {
				sep = `\`
			}
			e := Episode{Anime: c.anime, Rel: c.rel, Dir: c.dir, Target: c.dir + sep + filepath.Base(c.rel), At: clk.now()}
			got, found := s.here(e)
			if c.want == "" {
				if found || got != e {
					t.Errorf("found %v, goes on from %+v", found, got)
				}
				return
			}
			if !found || got.Dir != c.want {
				t.Errorf("found %v, goes on from %q, want %q", found, got.Dir, c.want)
			}
			if got.Dir != c.dir && got.Target != filepath.Join(c.want, filepath.Base(c.rel)) {
				t.Errorf("the file is %q", got.Target)
			}
			if got.Dir == c.dir && got != e {
				t.Errorf("changed to %+v", got)
			}
			if player.NeedsFor([]string{got.Dir}).Password != strings.HasPrefix(c.want, "remote:") {
				t.Errorf("%q isn't what it looks like", got.Dir)
			}
		})
	}

	// The list tells it, and what the file keeps stays as it was.
	s.Put(Episode{Anime: "Mushishi", Rel: "Mushishi - 02.mkv", Dir: gone + "/Mushishi", Target: gone + "/Mushishi/Mushishi - 02.mkv", At: clk.now()})
	s.Put(Episode{Anime: "Akira", Rel: "Akira.mkv", Dir: gone + "/Akira", Target: gone + "/Akira/Akira.mkv", At: clk.now().Add(-time.Hour)})
	c := s.Continuing()
	if len(c) != 2 || !c[0].Away || c[1].Away || c[1].Last.Dir != filepath.Join(dl, "Akira") {
		t.Errorf("continuing %+v", c)
	}
	if e := s.Episodes()[1]; e.Dir != gone+"/Akira" {
		t.Errorf("the store has %+v", e)
	}

	// A file that no folder is known of may well be there.
	e := Episode{Anime: "Mushishi", Rel: "Mushishi - 02.mkv", Target: "https://example.org/Mushishi - 02.mkv"}
	if got, found := s.here(e); !found || got != e {
		t.Errorf("found %v: %+v", found, got)
	}

	// Neither downloads nor a catalog with folders: it is where it was.
	s = newStore(t, clk, "Akira")
	e = Episode{Anime: "Akira", Rel: "Akira.mkv", Dir: gone + "/Akira"}
	if got, found := s.here(e); found || got != e {
		t.Errorf("found %v: %+v", found, got)
	}
	t.Chdir(dl) // where one is started from doesn't matter
	s.downloads = func() string { return "" }
	if got, found := s.here(e); found || got != e {
		t.Errorf("no downloads folder, and found %v: %+v", found, got)
	}
}
