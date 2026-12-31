package backup

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/mux"
)

func replacedBy(old, now File) mux.Replaced {
	return mux.Replaced{Old: crypto.TarEntryMeta{Path: old.Path, Size: old.Size}, New: crypto.TarEntryMeta{Path: now.Path, Size: now.Size}}
}

// upgraded is the user's case: a season with a "10.5" was merged into a container
// where that one is "S00E01", and the old files are in others too.
func upgraded() (cs []Container, rs []mux.Replaced) {
	const show = "Elfen Lied/"
	old := append(episodes(show+"Elfen Lied + OVA [Old] [BD 1080p]/Elfen Lied - %02d [Old].mkv", 1, 13), File{Path: show + "Elfen Lied + OVA [Old] [BD 1080p]/Elfen Lied - 10.5 [Old].mkv", Size: 777})
	now := append(episodes(show+"Elfen.Lied.S01.1080p.BluRay.x265-Me/Elfen.Lied.S01E%02d.1080p.BluRay.x265-Me.mkv", 1, 13), File{Path: show + "Elfen.Lied.S00E01.1080p.BluRay.x265-Me.mkv", Size: 888})
	for i := range now {
		now[i].Size += 5000
		rs = append(rs, replacedBy(old[i], now[i]))
	}
	return []Container{
		box("Letra E/Elfen_Lied.tar.enc", now),
		box("Elfen_Lied.tar.enc", old),
		box("Both.tar.enc", old[:2], episodes("Death Note/Death Note - %02d.mkv", 1, 3)),
		box("Letra D/Death_Note.tar.enc", episodes("Death Note/[A] Death Note - %02d.mkv", 1, 2)),
	}, rs
}

func TestLeftovers(t *testing.T) {
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	cs, rs := upgraded()
	const now, old, both = "gdrive:Animes/Letra E/Elfen_Lied.tar.enc", "gdrive:Animes/Elfen_Lied.tar.enc", "gdrive:Animes/Both.tar.enc"
	left := func(cs []Container, rs []mux.Replaced) string {
		var out []string
		for _, l := range inventory(t, cs).Leftovers(rs) {
			out = append(out, fmt.Sprint(ShortTarget(l.Target), " ", l.Old, " ", l.Only))
		}
		return strings.Join(out, ", ")
	}

	// Names alone don't tell that the 10.5 is the OVA.
	before := inventory(t, cs)
	if f := before.After([]string{old}, nil)[0]; !f.Loses() {
		t.Fatalf("the case is no case: %s", fates([]Fate{f}))
	}
	NoteReplaced(rs)
	if f := before.After([]string{old}, nil)[0]; f.Loses() {
		t.Errorf("what was sorted out before the merge ended doesn't know of it: %s", fates([]Fate{f}))
	}
	const want = "gdrive:Animes/Both 2 false, gdrive:Animes/Elfen_Lied 14 true"
	if got := left(cs, rs); got != want {
		t.Errorf("left in %s", got)
	}
	f := inventory(t, cs).After([]string{old}, nil)[0]
	if f.Loses() || f.Extras != 0 || !strings.Contains(fates([]Fate{f}), "another version stays in "+ShortTarget(now)+": ") {
		t.Errorf("without the old one: %s", fates([]Fate{f}))
	}
	// It counts only as long as the new ones are there.
	if f := inventory(t, cs).After([]string{old, now}, nil)[0]; !f.Loses() {
		t.Errorf("without both: %s", fates([]Fate{f}))
	}
	if f := inventory(t, cs).After([]string{old}, []string{now})[0]; !f.Loses() {
		t.Errorf("when it isn't sure that the new one is there: %s", fates([]Fate{f}))
	}

	if got := left(cs[1:], rs); got != "" {
		t.Errorf("before the new ones are seen, left in %s", got)
	}
	if got := left(cs, nil); got != "" {
		t.Errorf("of no merge, left in %s", got)
	}
	away := slices.Clone(cs)
	away[1].Away = true
	if got := left(away, rs); got != "gdrive:Animes/Both 2 false" {
		t.Errorf("with a remote that doesn't answer, left in %s", got)
	}
	inside := slices.Clone(cs)
	inside[0].Files = slices.Concat(cs[0].Files, cs[1].Files)
	if got := left(inside, rs); got != want {
		t.Errorf("with both in the container of the merge, left in %s", got)
	}

	// Those that were merged, or the old ones, may have got other names since.
	better := func(p string) string { return strings.Replace(p, "Elfen.Lied.S", "[Me] Elfen Lied - S", 1) }
	for _, i := range []int{0, 1} {
		since := slices.Clone(cs)
		since[i] = renamed(cs[i], func(p string) string { return strings.ReplaceAll(better(p), " [Old]", "") })
		if got := left(since, rs); got != want {
			t.Errorf("with the files of %s renamed, left in %s", since[i].Name, got)
		}
		if f := inventory(t, since).After([]string{old}, nil)[0]; f.Loses() {
			t.Errorf("with the files of %s renamed: %s", since[i].Name, fates([]Fate{f}))
		}
	}

	// One that also has something else that is nowhere else can't just go.
	for what, f := range map[string]File{
		"an opening": {Path: "Elfen Lied/Extras/Elfen Lied - NCOP [Old].mkv", Size: 90 << 20},
		"an episode": {Path: "Elfen Lied/Elfen Lied + OVA [Old] [BD 1080p]/Elfen Lied - 14 [Old].mkv", Size: 1 << 20},
	} {
		more := slices.Clone(cs)
		more[1] = box("Elfen_Lied.tar.enc", cs[1].Files, []File{f})
		if got := left(more, rs); got != "gdrive:Animes/Both 2 false, gdrive:Animes/Elfen_Lied 14 false" {
			t.Errorf("with %s too, left in %s", what, got)
		}
	}

	music := slices.Clone(cs)
	music[1].Size += 400 << 20 // only videos are listed by name
	if got := left(music, rs); got != "gdrive:Animes/Both 2 false, gdrive:Animes/Elfen_Lied 14 false" {
		t.Errorf("with music too, left in %s", got)
	}

	// A file of the same name with another size is another file.
	other := slices.Clone(cs)
	other[1].Files = slices.Clone(cs[1].Files)
	for i := range other[1].Files {
		other[1].Files[i].Size++
	}
	if got := left(other, rs); got != "gdrive:Animes/Both 2 false" {
		t.Errorf("with other files, left in %s", got)
	}
}

// An OVA by itself has no episodes to count.
func TestAnExtraByItself(t *testing.T) {
	one := []File{{Path: "X/ova.mkv", Size: 1 << 20}}
	if s := (&Share{extras: one, Size: 1 << 20}).describe(); s != "1 extra · 1.0 MiB" {
		t.Error(s)
	}
	if s := (&Share{Episodes: []string{"1"}, extras: one, Size: 1 << 20}).describe(); s != "1 ep + 1 extra · 1.0 MiB" {
		t.Error(s)
	}
}

func TestSaysWhatIsLeftBehind(t *testing.T) {
	at := func(target string, only bool) Leftover {
		return Leftover{Container{Target: target, Size: 1 << 30}, 3, only}
	}
	for _, tc := range []struct {
		in            []Leftover
		spare, others string
	}{
		{},
		{[]Leftover{at("a:X.tar.enc", true)}, "The old version is still in a:X (1.0 GiB).", ""},
		{[]Leftover{at("a:X.tar.enc", true), at("b:Y.tar.enc", true)}, "The old version is still in a:X and b:Y (2.0 GiB in all).", ""},
		{[]Leftover{at("a:X.tar.enc", false), at("b:Y.tar.enc", true)}, "The old version is still in b:Y (1.0 GiB).", "The old version is still in a:X, which has other things too."},
		{[]Leftover{at("a:X.tar.enc", false), at("b:Y.tar.enc", false)}, "", "The old version is still in a:X and b:Y, which have other things too."},
	} {
		if spare, others := LeftBehind(tc.in); spare != tc.spare || others != tc.others {
			t.Errorf("%d: %q, %q", len(tc.in), spare, others)
		}
	}
}

// What was merged again since still counts, and the notes of several aniCLIs add up.
func TestReplacedAgain(t *testing.T) {
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	a, b, c := File{Path: "X/a - 10.5.mkv", Size: 1}, File{Path: "X/b - S00E01.mkv", Size: 2}, File{Path: "X/c - Special.mkv", Size: 3}
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() { NoteReplaced([]mux.Replaced{replacedBy(File{Path: fmt.Sprint(i), Size: 1}, c)}) })
	}
	all.Go(func() { NoteReplaced([]mux.Replaced{replacedBy(a, b)}) })
	all.Wait()
	NoteReplaced([]mux.Replaced{replacedBy(b, c)})
	NoteReplaced([]mux.Replaced{replacedBy(c, b)}) // round and round
	NoteReplaced([]mux.Replaced{replacedBy(b, c)}) // once more
	NoteReplaced(nil)
	if n := len(loadReplaced()); n != 23 {
		t.Errorf("it knows of %d", n)
	}
	inv := &Inventory{Containers: []Container{box("New.tar.enc", []File{c})}}
	anywhere := func(string) bool { return true }
	if now, in := inv.replacements(anywhere)(File{Path: "elsewhere/A - 10.5.mkv", Size: 1}); now != c.video() || len(in) != 1 {
		t.Errorf("in place of the first: %v in %q", now, in)
	}
	if _, in := (&Inventory{}).replacements(anywhere)(a); in != nil {
		t.Errorf("found in %q what is nowhere", in)
	}
	if err := os.WriteFile(replacedFile(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if NoteReplaced([]mux.Replaced{replacedBy(a, b)}); len(loadReplaced()) != 1 {
		t.Error("a broken file stops it")
	}
}
