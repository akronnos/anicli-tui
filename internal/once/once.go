// Package once keeps what others answered, for who asks the same again with
// the same context. A window that tells how large something is, and then what an
// upload of it would do, asks for the same folders twice, and once more with
// every setting that is changed: the cloud refuses who asks too much.
package once

import (
	"context"
	"sync"
)

// Memory is what was answered so far.
type Memory struct {
	mu   sync.Mutex
	said map[string]*answer
}

type answer struct {
	come chan struct{} // closed once it is there
	kept bool
	v    any
	err  error
}

type inContext struct{}

// With has Do keep in m what is asked with the context it returns.
func With(ctx context.Context, m *Memory) context.Context {
	return context.WithValue(ctx, inContext{}, m)
}

// Do asks, unless that was answered before, or is being asked by another right
// now. Without a Memory in ctx it always asks. final tells which errors are
// answers like any other; others are asked again. What it returns is shared:
// nobody may change it.
func Do[T any](ctx context.Context, key string, final func(error) bool, ask func() (T, error)) (T, error) {
	m, _ := ctx.Value(inContext{}).(*Memory)
	if m == nil {
		return ask()
	}
	for {
		m.mu.Lock()
		a := m.said[key]
		if a == nil {
			a = &answer{come: make(chan struct{})}
			if m.said == nil {
				m.said = make(map[string]*answer)
			}
			m.said[key] = a
			m.mu.Unlock()
			return first(m, a, key, final, ask)
		}
		m.mu.Unlock()
		select {
		case <-a.come:
		case <-ctx.Done():
			var none T
			return none, ctx.Err()
		}
		if a.kept {
			v, _ := a.v.(T)
			return v, a.err
		}
		// It went wrong for the one that asked, or that one gave up.
	}
}

func first[T any](m *Memory, a *answer, key string, final func(error) bool, ask func() (T, error)) (T, error) {
	defer func() { // also if ask panics, or the others would wait forever
		if !a.kept {
			m.mu.Lock()
			delete(m.said, key)
			m.mu.Unlock()
		}
		close(a.come)
	}()
	v, err := ask()
	if err == nil || final != nil && final(err) {
		a.v, a.err, a.kept = v, err, true
	}
	return v, err
}
