package tally

import "sync"

// Meter has the log follow something that goes on for long, such as a
// transfer: each note adds what was done since the one before, so that little
// is missing if aniCLI is killed, and each day gets its own.
type Meter struct {
	mu    sync.Mutex
	noted Day
}

// Note adds to s what of done, which is all so far, it doesn't have yet.
// ended says that no more is to come for now: only then a speed counts among
// the greatest.
func (m *Meter) Note(s *Store, done Day, ended bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	add := done.Minus(m.noted)
	if !ended {
		add.with(Day{}, func(*int64, int64) {}, func(n *int64, _ int64) { *n = 0 })
	}
	err := s.Add(add)
	if err == nil {
		m.noted.with(done, greatest, greatest) // done may have waited here while a later one was noted
	}
	return err
}
