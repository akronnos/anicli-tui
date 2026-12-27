package tally

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "d", "stats.json"))
	s.now = func() time.Time { return time.Date(2026, 12, 24, 20, 0, 0, 0, time.Local) }
	s.host = func() (string, error) { return "pc", nil }
	return s
}

func add(t *testing.T, s *Store, d Day) {
	t.Helper()
	if err := s.Add(d); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, s *Store) Log {
	t.Helper()
	l, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// fill gives a Day whose numbers are all n, but for the greatest ones.
func fill(n, top int64) Day {
	var d Day
	d.with(Day{}, func(p *int64, _ int64) { *p = n }, func(p *int64, _ int64) { *p = top })
	return d
}

func TestDayHasNoNumberThatIsForgotten(t *testing.T) {
	d := fill(7, 9)
	v := reflect.ValueOf(d)
	var walk func(v reflect.Value, name string)
	walk = func(v reflect.Value, name string) {
		for i := range v.NumField() {
			f, n := v.Field(i), name+v.Type().Field(i).Name
			if f.Kind() == reflect.Struct {
				walk(f, n+".")
				continue
			}
			want := int64(7)
			if strings.HasSuffix(n, "Top") {
				want = 9
			}
			if f.Int() != want {
				t.Errorf("%s = %d: with doesn't reach it", n, f.Int())
			}
		}
	}
	walk(v, "")
	raw, _ := json.Marshal(d)
	var back Day
	if json.Unmarshal(raw, &back) != nil || back != d {
		t.Errorf("kept as %s, read as %+v", raw, back)
	}
}

func TestPlusAndMinus(t *testing.T) {
	if got := fill(5, 30).Plus(fill(2, 20)); got != fill(7, 30) {
		t.Errorf("Plus: %+v", got)
	}
	if got := fill(5, 30).Minus(fill(2, 40)); got != fill(3, 30) {
		t.Errorf("Minus: %+v", got)
	}
	if got := fill(1, 0).Minus(fill(2, 0)); !got.IsZero() {
		t.Errorf("less than before gives %+v", got)
	}
	f := Flow{Bytes: 5000, Timed: 3000, Ms: 1500}
	if f.Speed() != 2000 || (Flow{Bytes: 5}).Speed() != 0 {
		t.Error("the speed goes by what is timed")
	}
}

func TestStoreCountsByDay(t *testing.T) {
	s := testStore(t)
	add(t, s, Day{})
	if _, err := os.Stat(s.path); err == nil {
		t.Fatal("nothing was done, and it wrote a file")
	}
	add(t, s, Day{Done: 1, Received: Flow{Bytes: 100}})
	add(t, s, Day{Done: 2, Episodes: 1})
	now := s.now()
	s.now = func() time.Time { return now.Add(5 * time.Hour) }
	add(t, s, Day{Failed: 1})
	l := read(t, s)
	if got := l.Dates(); !reflect.DeepEqual(got, []string{"2026-12-24", "2026-12-25"}) {
		t.Fatalf("dates %v", got)
	}
	if got := l.On("2026-12-24"); got != (Day{Done: 3, Episodes: 1, Received: Flow{Bytes: 100}}) {
		t.Errorf("the first day: %+v", got)
	}
	if got := l.Total(nil); got.Done != 3 || got.Failed != 1 {
		t.Errorf("total: %+v", got)
	}
	if fi, err := os.Stat(s.path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", fi, err)
	}
}

func TestCopiedFolderIsAnotherDevice(t *testing.T) {
	s := testStore(t)
	add(t, s, Day{Done: 5})
	first := read(t, s).Device
	add(t, s, Day{Done: 1})
	if read(t, s).Device != first || len(first) != 8 {
		t.Fatalf("the device's number changed from %q", first)
	}
	s.host = func() (string, error) { return "phone", nil }
	add(t, s, Day{Done: 2})
	l := read(t, s)
	if l.Device == first {
		t.Fatal("the copy goes on with the other's numbers")
	}
	if l.Days["2026-12-24"][first].Done != 6 || l.Days["2026-12-24"][l.Device].Done != 2 {
		t.Errorf("%+v", l.Days)
	}
	if l.Total(func(dev string) bool { return dev == l.Device }).Done != 2 {
		t.Error("Total doesn't pick a device")
	}
}

func TestSyncAddsUpDevices(t *testing.T) {
	pc, phone := testStore(t), testStore(t)
	add(t, pc, Day{Done: 5, Received: Flow{Bytes: 10, Top: 3}})
	add(t, phone, Day{Done: 2, Received: Flow{Bytes: 7, Top: 8}})
	a, err := pc.Export()
	if err != nil {
		t.Fatal(err)
	}
	for _, not := range []string{"device", "host", "pc"} {
		if strings.Contains(string(a), `"`+not+`"`) {
			t.Errorf("what goes to the others has %q: %s", not, a)
		}
	}
	b, _ := phone.Export()
	both, err := Merge(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if other, _ := Merge(b, a); string(other) != string(both) {
		t.Errorf("the order matters:\n%s\n%s", both, other)
	}
	if again, _ := Merge(both, a); string(again) != string(both) {
		t.Errorf("what is known already changes it:\n%s\n%s", both, again)
	}
	if n := Learned(a, both); n != 1 {
		t.Errorf("Learned = %d", n)
	}
	if n := Learned(both, both); n != 0 {
		t.Errorf("nothing is new, Learned = %d", n)
	}
	for range 2 { // a second time changes nothing
		if err := pc.Import(both); err != nil {
			t.Fatal(err)
		}
	}
	l := read(t, pc)
	if got := l.On("2026-12-24"); got.Done != 7 || got.Received.Bytes != 17 || got.Received.Top != 8 {
		t.Errorf("together: %+v", got)
	}
	if exported, _ := pc.Export(); string(exported) != string(both) {
		t.Errorf("after the sync a device exports something else, so it would never end:\n%s\n%s", exported, both)
	}
	// It counts on, and an old copy takes nothing back.
	add(t, pc, Day{Done: 1})
	if err := pc.Import(a); err != nil {
		t.Fatal(err)
	}
	if got := read(t, pc).On("2026-12-24").Done; got != 8 {
		t.Errorf("after an old copy: %d", got)
	}
}

func TestStrangeDaysDontKeepSyncsGoing(t *testing.T) {
	s := testStore(t)
	_ = os.MkdirAll(filepath.Dir(s.path), 0o700)
	raw := `{"device":"aa","host":"pc","days":{"soon":{"aa":{"done":1}},"2026-12-23":{},"2026-12-22":{"aa":{}},"2026-12-21":{"aa":{"done":1}}}}`
	if err := os.WriteFile(s.path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	ours, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	both, err := Merge(ours, nil)
	if err != nil || string(both) != string(ours) {
		t.Errorf("Export gives %s, Merge %s (%v)", ours, both, err)
	}
	if got := read(t, s).Dates(); !reflect.DeepEqual(got, []string{"2026-12-21"}) {
		t.Errorf("dates %v", got)
	}
}

func TestIllegibleFileIsLeftAlone(t *testing.T) {
	s := testStore(t)
	_ = os.MkdirAll(filepath.Dir(s.path), 0o700)
	_ = os.WriteFile(s.path, []byte("{half"), 0o600)
	if err := s.Add(Day{Done: 1}); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Errorf("err = %v", err)
	}
	if raw, _ := os.ReadFile(s.path); string(raw) != "{half" {
		t.Errorf("it wrote %q", raw)
	}
	if _, err := Merge([]byte("{half"), nil); err == nil {
		t.Error("Merge took it")
	}
	none := testStore(t)
	if err := none.Import([]byte(`{"days":{}}`)); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(none.path); err == nil {
		t.Error("it made a file of nothing")
	}
	if data, err := none.Export(); data != nil || err != nil {
		t.Errorf("without a file: %q, %v", data, err)
	}
}

func TestStoreTakesSeveralAtOnce(t *testing.T) {
	s := testStore(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			other := New(s.path) // as another process
			other.now, other.host = s.now, s.host
			for range 5 {
				if err := other.Add(Day{Done: 1}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if got := read(t, s).Total(nil).Done; got != 40 {
		t.Errorf("%d of 40", got)
	}
}

func TestMeterNotesWhatIsNew(t *testing.T) {
	s := testStore(t)
	var m Meter
	at := func(n, top int64) Day { return Day{Received: Flow{Bytes: n, Top: top}} }
	if err := m.Note(s, at(10, 99), false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, s).Total(nil); got != at(10, 0) {
		t.Errorf("while it goes on: %+v", got)
	}
	path := s.path
	s.path = filepath.Join(path, "not", "there")
	if err := m.Note(s, at(25, 50), false); err == nil {
		t.Fatal("it wrote into a file as if it were a folder")
	}
	s.path = path
	done := at(30, 50)
	done.Done = 1
	if err := errors.Join(m.Note(s, done, true), m.Note(s, at(25, 50), false), m.Note(s, done, true)); err != nil {
		t.Fatal(err)
	}
	want := at(30, 50)
	want.Done = 1
	if got := read(t, s).Total(nil); got != want {
		t.Errorf("in the end %+v, want %+v", got, want)
	}
}
