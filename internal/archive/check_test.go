package archive_test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// What an inspector finds in a container that passes by.
func TestLookInto(t *testing.T) {
	made := filepath.Join(t.TempDir(), "x.tar.enc")
	writeContainer(t, made, "ep1.mkv", string(makePattern(700<<10, 1)), "Extras/", "", "Vazio.txt", "", "ep2.mkv", string(makePattern(300<<10, 2)))
	plain, err := os.ReadFile(made)
	if err != nil {
		t.Fatal(err)
	}
	writeContainer(t, made, "ep1.mkv", "um")
	const head = 512 // of the tar, for each file
	small, err := os.ReadFile(made)
	if err != nil {
		t.Fatal(err)
	}
	s := newPartsRemote(t, "")
	s.mustUpload(t, map[string]string{"ep1.mkv": string(makePattern(700<<10, 1)), "ep2.mkv": string(makePattern(300<<10, 2))}, archive.IfExistsAdd)
	indexed, err := os.ReadFile(filepath.Join(s.dir, "Show.tar.enc"))
	if err != nil {
		t.Fatal(err)
	}
	// encrypted has the start of what is in a container encrypted anew, so that
	// only what is in it tells that it was cut.
	encrypted := func(data []byte, keep int) []byte {
		t.Helper()
		dec, err := crypto.NewDecryptReader(bytes.NewReader(data), partsPass)
		if err != nil {
			t.Fatal(err)
		}
		var out, in bytes.Buffer
		if _, err := in.ReadFrom(dec); err != nil {
			t.Fatal(err)
		}
		if keep < 0 {
			keep += in.Len()
		}
		w, err := crypto.NewEncryptWriter(&out, partsPass)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(in.Bytes()[:keep]); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	flipped := func(at int) []byte {
		out := slices.Clone(plain)
		out[at] ^= 0xff
		return out
	}
	for name, c := range map[string]struct {
		data  []byte
		pass  string
		opens bool
		files int
		want  string
	}{
		"whole":                      {plain, partsPass, true, 3, ""},
		"whole, with an index":       {indexed, partsPass, true, 2, ""},
		"another password":           {plain, "outra", false, 0, ""},
		"another password, cut":      {plain[:len(plain)-8], "outra", false, 0, ""},
		"no password":                {plain, "", false, 0, ""},
		"something else":             {[]byte(strings.Repeat("nada disso", 1000)), partsPass, false, 0, "não é um contêiner, ou perdeu o começo"},
		"empty":                      {nil, partsPass, false, 0, "não é um contêiner, ou perdeu o começo"},
		"cut in a file":              {plain[:400<<10], partsPass, true, 0, "ep1.mkv está cortado, e falta o que vinha depois"},
		"cut in the second":          {plain[:900<<10], partsPass, true, 2, "ep2.mkv está cortado, e falta o que vinha depois"},
		"cut a little":               {plain[:len(plain)-16], partsPass, true, 3, "está cortado depois de ep2.mkv"},
		"cut in a block":             {plain[:len(plain)-5], partsPass, true, 3, "está cortado depois de ep2.mkv"},
		"a small one, cut":           {small[:len(small)-16], partsPass, true, 1, "está cortado depois de ep1.mkv"},
		"a small one, cut in a file": {small[:16+head+1], partsPass, true, 0, "ep1.mkv está cortado, e falta o que vinha depois"},
		"a small one, cut after it":  {small[:600], partsPass, true, 1, "está cortado depois de ep1.mkv"},
		"without its end":            {encrypted(plain, -1024), partsPass, true, 3, "está cortado depois de ep2.mkv"},
		"with half of its end":       {encrypted(plain, -512), partsPass, true, 3, "está cortado depois de ep2.mkv"},
		"cut between files":          {encrypted(plain, head+700<<10), partsPass, true, 1, "está cortado depois de ep1.mkv"},
		"the same, with an index":    {encrypted(indexed, -(1024 + 300<<10 + head)), partsPass, true, 1, "falta ep2.mkv"},
		"the header of another file": {flipped(16 + head + 700<<10 + 3), partsPass, true, 1, "está quebrado depois de ep1.mkv"},
		"nothing in it":              {encrypted(plain, 0), partsPass, false, 0, "está cortado no começo"},
	} {
		for _, n := range []int{1 << 20, 32 << 10, 4097} {
			got := archive.LookInto(c.pass, c.data, n)
			if got.Opens != c.opens || got.Files != c.files || got.Defect != c.want || got.MD5 != md5Of(c.data) {
				t.Errorf("%s, %d at a time: %+v", name, n, got)
			}
		}
	}
}

func md5Of(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func (s *secondTest) check(change func(*archive.CheckOptions), targets ...string) (transfer.Snapshot, error) {
	s.t.Helper()
	opts := archive.CheckOptions{
		DeleteOptions: archive.DeleteOptions{RcloneBin: s.opts.RcloneBin, RcloneFlags: s.opts.RcloneFlags},
		Password:      partsPass, Second: s.to, Tracker: transfer.NewTracker("", nil),
	}
	if change != nil {
		change(&opts)
	}
	err := archive.Check(s.t.Context(), targets, opts)
	return opts.Tracker.Snapshot(), err
}

// A check reads what wasn't checked since it changed, and says what is damaged,
// also later.
func TestCheck(t *testing.T) {
	s := newSecond(t, 2, false)
	s.upload(map[string]string{"ep1.mkv": episode(1)}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "dois"}, archive.IfExistsAdd)
	writeContainer(t, s.onDisk(1, otherRel), "ep1.mkv", episode(1), "ep2.mkv", "dois")
	s.put(0, ".anicli/anicli-sync.tar.enc", "x")
	s.put(0, "Letra S/nota.txt", "x")

	snap, err := s.check(nil, s.remotes[0], s.at(0, "Letra T"))
	size := s.sizeOf(0, showRel) + s.sizeOf(1, partRel) + s.sizeOf(1, otherRel)
	if err != nil || snap.Stage != transfer.StageDone || snap.Message != "3 arquivo(s) inteiro(s)" || snap.DoneFiles != 3 || snap.DoneBytes != size || snap.TotalBytes != size {
		t.Fatalf("%v, told %+v", err, snap)
	}
	if w := snap.Work; w.Checked.Bytes != size || w.Received.Bytes != 0 {
		t.Errorf("counted as %+v, not as %d bytes checked", w, size)
	}
	if snap, err := s.check(nil, s.remotes[0]); err != nil || snap.Message != "3 já conferido(s) antes" || snap.TotalBytes != 0 {
		t.Errorf("again: %v, told %+v", err, snap)
	}
	if snap, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.remotes[0]); err != nil || snap.Message != "3 arquivo(s) inteiro(s)" {
		t.Errorf("all again: %v, told %+v", err, snap)
	}

	cutShort(t, s.onDisk(1, otherRel))
	dated(t, s.onDisk(1, otherRel), 1)
	for range 2 { // what is damaged is read each time: it may have been the connection
		snap, err = s.check(nil, s.remotes[0])
		tr := s.trouble(err)
		if want := []string{"T.tar.enc (ep1.mkv está cortado, e falta o que vinha depois)"}; !slices.Equal(tr.Damaged, want) || tr.Did != "2 já conferido(s) antes" || snap.Stage != transfer.StageError || !strings.HasPrefix(err.Error(), "com defeito: T.tar.enc") {
			t.Errorf("%v, told %+v", err, snap)
		}
	}
	checked := archive.CheckedFiles()
	for _, e := range s.containers() {
		if c, ok := checked(e); !ok || (c.Defect != "") != (e.Name == "T.tar.enc") || time.Since(c.At) > time.Minute {
			t.Errorf("%s: %+v, %v", e.Name, c, ok)
		}
	}

	if snap, err := s.check(func(o *archive.CheckOptions) { o.Password = "outra" }, s.at(0, otherRel)); err != nil || snap.Message != "1 não abre(m) com esta senha" {
		t.Errorf("another password: %v, told %+v", err, snap)
	}
	if _, err := s.check(func(o *archive.CheckOptions) { o.Password = "" }, s.at(0, otherRel)); err == nil {
		t.Error("checked without a password")
	}
}

// A check of everything lets others go first, and goes on later.
func TestCheckInBetween(t *testing.T) {
	s := newSecond(t, 1, false)
	for _, n := range []string{"A", "B", "C"} {
		writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
	}
	for i, want := range []string{"", "", "1 arquivo(s) inteiro(s); 2 já conferido(s) antes"} {
		snap, err := s.check(func(o *archive.CheckOptions) { o.Aside = func() bool { return true } }, s.remotes[0])
		if errors.Is(err, archive.ErrAside) != (want == "") || want != "" && (err != nil || snap.Message != want) || snap.Stage == transfer.StageError {
			t.Errorf("%d: %v, told %+v", i, err, snap)
		}
	}

	// Reading all again begins with what was read the longest ago.
	if _, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.at(0, "Letra A")); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if _, err := s.check(func(o *archive.CheckOptions) { o.Again, o.Aside = true, func() bool { return true } }, s.remotes[0]); !errors.Is(err, archive.ErrAside) {
		t.Fatal(err)
	}
	for _, e := range s.containers() {
		if was, _ := archive.CheckedFiles()(e); was.At.After(began) != (e.Name == "B.tar.enc") {
			t.Errorf("%s was read %s before", e.Name, began.Sub(was.At))
		}
	}

	s.opts.RcloneBin = fakeRclone(t, `case "$1" in serve|rcd) exit 1;; cat) echo "object not found" >&2; exit 4;; esac`) // that is given up on soonest
	for _, n := range []string{"D", "E"} {
		writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
	}
	_, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.remotes[0])
	if tr := s.trouble(err); len(tr.Failed) != 3 || tr.Did != "parou aí, com 2 por conferir" {
		t.Errorf("trouble: %+v", tr)
	}
}

// What doesn't come as it is there isn't taken for damaged.
func TestCheckOfWhatComesOtherwise(t *testing.T) {
	s := newSecond(t, 1, false)
	a, b := "Letra A/A.tar.enc", "Letra B/B.tar.enc"
	for _, rel := range []string{a, b} {
		writeContainer(t, s.onDisk(0, rel), "ep1.mkv", episode(1))
	}
	s.mustCopy()
	_, err := s.check(func(o *archive.CheckOptions) {
		o.Again, o.Aside = true, func() bool { // between the two
			if err := os.Truncate(filepath.Join(s.dir, b), 1<<10); err != nil {
				t.Error(err)
			}
			return false
		}
	}, s.to)
	if tr := s.trouble(err); len(tr.Failed) != 1 || len(tr.Damaged) > 0 || !strings.Contains(err.Error(), "B.tar.enc: o arquivo agora só tem 1.0 KiB") {
		t.Errorf("one that got shorter: %v", err)
	}

	s.rename("", "soma3")
	s.opts.RcloneBin = tellsOtherSums(t)
	dated(t, s.onDisk(0, a), 2)
	_, err = s.check(nil, s.at(0, a))
	if tr := s.trouble(err); len(tr.Failed) != 1 || len(tr.Damaged) > 0 || !strings.Contains(err.Error(), "não é o que o serviço diz ter (MD5): confira de novo") {
		t.Errorf("another MD5: %v", err)
	}
	for _, e := range s.containers() {
		if was, ok := archive.CheckedFiles()(e); e.Name == "A.tar.enc" && ok {
			t.Errorf("noted %+v", was)
		}
	}
}

// If nobody tells the MD5 of the original, or it is gone, a copy still has to be
// what it was.
func TestCheckRemembersTheMD5(t *testing.T) {
	s := newSecond(t, 1, false)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", episode(1), "ep2.mkv", "dois")
	s.mustCopy()
	there := filepath.Join(s.dir, showRel)
	st, err := os.Stat(there)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(there)
	put := func(data []byte) {
		t.Helper()
		if err := errors.Join(os.WriteFile(there, data, 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
			t.Fatal(err)
		}
	}
	bad := slices.Clone(raw)
	bad[500<<10] ^= 1
	again := func(o *archive.CheckOptions) { o.Again = true }
	put(bad)
	for range 2 { // it isn't forgotten because it was read once more
		_, err := s.check(again, s.to)
		if tr := s.trouble(err); !slices.Equal(tr.Damaged, []string{"Show.tar.enc (o conteúdo mudou desde a última vez, e a data não (MD5))"}) {
			t.Errorf("ended with %v", err)
		}
	}
	if snap := s.mustCopy(); !strings.HasPrefix(snap.Message, "1 contêiner(es) copiado(s)") {
		t.Errorf("told %+v", snap)
	}
	s.has("1:" + showRel)
	if snap, err := s.check(again, s.to); err != nil || snap.Message != "1 arquivo(s) inteiro(s)" {
		t.Errorf("%v, told %+v", err, snap)
	}

	// Of one that was broken when it was read, that says nothing.
	breakEntry(t, there, "ep2.mkv")
	_, err = s.check(again, s.to)
	if tr := s.trouble(err); !slices.Equal(tr.Damaged, []string{"Show.tar.enc (está quebrado depois de ep1.mkv)"}) {
		t.Errorf("ended with %v", err)
	}
	put(raw)
	if snap, err := s.check(again, s.to); err != nil || snap.Message != "1 arquivo(s) inteiro(s)" {
		t.Errorf("put right by hand: %v, told %+v", err, snap)
	}
}

// What a disk changes over the years only the MD5 of the original tells. The
// next copy then brings it again.
func TestCheckOfTheSecondCopy(t *testing.T) {
	d, flags := drivetest.Serve(t)
	s := newSecond(t, 1, false)
	s.remotes[0], s.opts.RcloneFlags = drivetest.Remote+"Anime", flags
	archive.SetBackupRemotes(s.remotes)
	made := filepath.Join(t.TempDir(), "x.tar.enc")
	writeContainer(t, made, "ep1.mkv", episode(1))
	raw, _ := os.ReadFile(made)
	d.Put("Anime/"+showRel, raw, time.Now().AddDate(0, 0, -3))
	writeContainer(t, made, "ep1.mkv", episode(2))
	other, _ := os.ReadFile(made)
	d.Put("Anime/"+otherRel, other, time.Now().AddDate(0, 0, -3))
	s.mustCopy()

	there := filepath.Join(s.dir, showRel)
	st, err := os.Stat(there)
	if err != nil {
		t.Fatal(err)
	}
	bad := slices.Clone(raw)
	bad[500<<10] ^= 1
	if err := errors.Join(os.WriteFile(there, bad, 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
		t.Fatal(err)
	}
	if snap := s.mustCopy(); snap.Message != "2 já estava(m) lá" {
		t.Errorf("told %+v", snap)
	}
	if snap, err := s.check(nil, s.to); err != nil || snap.Message != "2 já conferido(s) antes" { // on the way there
		t.Errorf("%v, told %+v", err, snap)
	}
	_, err = s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to)
	if tr := s.trouble(err); !slices.Equal(tr.Damaged, []string{"Show.tar.enc (não é mais igual ao do backup (MD5): copie de novo)"}) || tr.Did != "1 arquivo(s) inteiro(s)" {
		t.Errorf("ended with %v", err)
	}
	for _, e := range s.containers() {
		if lacks := archive.KnownSecond(s.to).Lacks(e); (len(lacks) > 0) != (e.Name == "Show.tar.enc") {
			t.Errorf("%s lacks %+v", e.Name, lacks)
		}
	}
	if snap := s.mustCopy(); !strings.HasPrefix(snap.Message, "1 contêiner(es) copiado(s)") {
		t.Errorf("told %+v", snap)
	}
	if got, _ := os.ReadFile(there); !bytes.Equal(got, raw) {
		t.Error("it still isn't the same")
	}
	if snap, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); err != nil || snap.Message != "2 arquivo(s) inteiro(s)" {
		t.Errorf("%v, told %+v", err, snap)
	}

	// Cut, and nobody looked at the place since: the check does.
	if err := errors.Join(os.WriteFile(there, raw[:600<<10], 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
		t.Fatal(err)
	}
	_, err = s.check(nil, there)
	if tr := s.trouble(err); len(tr.Damaged) != 1 {
		t.Errorf("ended with %v", err)
	}
	for _, e := range s.containers() {
		place := archive.KnownSecond(s.to)
		if n, _ := place.Files(); n != 2 || (len(place.Lacks(e)) > 0) != (e.Name == "Show.tar.enc") {
			t.Errorf("%d there, %s lacks %+v", n, e.Name, place.Lacks(e))
		}
		if e.Name == "Show.tar.enc" {
			if was, _ := archive.CheckedFiles()(place.Of(e)[0]); was.Defect == "" {
				t.Error("it isn't known what is wrong with it")
			}
		}
	}

	// The same in the backup, which Google itself would know of, is told apart.
	if snap, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.remotes[0]); err != nil || snap.Message != "2 arquivo(s) inteiro(s)" {
		t.Errorf("the backup: %v, told %+v", err, snap)
	}
}
