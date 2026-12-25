package releases

import "time"

// SetNow has a list believe that it is what now says.
func (s *Store) SetNow(now func() time.Time) { s.now = now }
