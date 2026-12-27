package watch

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// What was watched, on several devices: the app sync carries the store's
// file from one to the other, and each adds what the others know to its own.
// Nothing is overwritten: of each episode, what was learned last counts.

// Export gives what this device knows, nil when there is nothing.
func (s *Store) Export() ([]byte, error) {
	s.reload()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.eps) == 0 {
		return nil, nil
	}
	return s.encode()
}

// Import adds what another device knows, as its Export gave it.
func (s *Store) Import(data []byte) error {
	in, err := decode(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.takeIn(in)
	s.dirty = true
	s.mu.Unlock()
	return s.Flush() // with what the file has by now
}

func decode(data []byte) (in stored, err error) {
	if len(data) > 0 {
		if err = json.Unmarshal(data, &in); err != nil {
			err = i18n.Errorf("what was watched on another device can't be read: %w", err)
		}
	}
	return in, err
}

// Merge gives what two devices know together, whichever comes first.
func Merge(a, b []byte) ([]byte, error) {
	both := New("", nil)
	for _, data := range [][]byte{a, b} {
		in, err := decode(data)
		if err != nil {
			return nil, err
		}
		both.takeIn(in)
	}
	return both.encode()
}

// News counts the episodes that after tells something of that before didn't.
func News(before, after []byte) int {
	in, _ := decode(before)
	known := make(map[string]Episode, len(in.Episodes))
	for _, e := range in.Episodes {
		known[e.key()] = e
	}
	in, _ = decode(after)
	n := 0
	for _, e := range in.Episodes {
		if was := known[e.key()]; !e.stamp().Equal(was.stamp()) || e.MAL != was.MAL {
			n++
		}
	}
	return n
}

// here is e where this device can go on with it. When it was played from the
// disk of another device, or its folder is gone, it is looked for in the
// downloads of this one, and then on Anitsu, where they come from: the
// folders inside an anime's are the same everywhere. found is false when it
// is in none of them, as far as can be told without asking the network.
func (s *Store) here(e Episode) (_ Episode, found bool) {
	p := onDisk(e.Dir)
	if p == "" {
		return e, true
	}
	if _, err := os.Stat(p); err == nil {
		return e, true
	}
	dir, name := path.Split(e.Rel)
	if s.downloads != nil {
		if base := s.downloads(); base != "" {
			d := paths.LocalPath(base, e.Anime+"/"+dir)
			if _, err := os.Stat(d); err == nil {
				e.Dir, e.Target = d, filepath.Join(d, name)
				return e, true
			}
		}
	}
	s.mu.Lock()
	folder := s.catalogIndex()[fold(e.Anime)]
	s.mu.Unlock()
	if !strings.Contains(folder, "/") {
		return e, false
	}
	e.Dir, e.Target = path.Join(folder, dir), path.Join(folder, e.Rel)
	return e, true
}

var reDrive = regexp.MustCompile(`^[A-Za-z]:\\`)

// onDisk is the path on a device's disk of the folder or container that
// target is, or is in; "" when it is elsewhere.
func onDisk(target string) string {
	if pt := paths.ParseTarget(target); pt.Kind == paths.TargetRemotePartial {
		target = pt.RemoteArchive
	}
	if strings.HasPrefix(target, "/") || reDrive.MatchString(target) {
		return target
	}
	return ""
}
