package once

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoAsksOnce(t *testing.T) {
	ctx := With(context.Background(), &Memory{})
	var asked atomic.Int32
	ask := func() (int, error) {
		time.Sleep(20 * time.Millisecond)
		return int(asked.Add(1)), nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if v, err := Do(ctx, "a", nil, ask); v != 1 || err != nil {
				t.Errorf("= %d, %v", v, err)
			}
		})
	}
	wg.Wait()
	if v, _ := Do(ctx, "b", nil, ask); v != 2 {
		t.Errorf("something else = %d", v)
	}
	if v, _ := Do(With(context.Background(), &Memory{}), "a", nil, ask); v != 3 {
		t.Errorf("with another memory = %d", v)
	}
	for want := 4; want < 6; want++ {
		if v, _ := Do(context.Background(), "a", nil, ask); v != want {
			t.Errorf("without a memory = %d, want %d", v, want)
		}
	}
}

func TestDoAsksAgainAfterAnError(t *testing.T) {
	ctx := With(context.Background(), &Memory{})
	gone, busy := errors.New("not there"), errors.New("busy")
	final := func(err error) bool { return err == gone }
	n := 0
	say := func(err error) error {
		_, got := Do(ctx, "a", final, func() (string, error) { n++; return "", err })
		return got
	}
	if err := say(busy); err != busy || n != 1 {
		t.Fatalf("%v after %d", err, n)
	}
	if err := say(gone); err != gone || n != 2 {
		t.Fatalf("it wasn't asked again: %v after %d", err, n)
	}
	if err := say(nil); err != gone || n != 2 {
		t.Fatalf("a final answer was asked again: %v after %d", err, n)
	}
}

// One that gives up leaves the question to those that wait for it, and one
// that waits can give up by itself.
func TestDoWhenSomeoneGivesUp(t *testing.T) {
	m := &Memory{}
	asking, giveUp := context.WithCancel(With(context.Background(), m))
	began := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := Do(asking, "a", nil, func() (int, error) {
			close(began)
			<-asking.Done()
			return 0, asking.Err()
		})
		first <- err
	}()
	<-began

	tired, cancel := context.WithTimeout(With(context.Background(), m), 20*time.Millisecond)
	defer cancel()
	if _, err := Do(tired, "a", nil, func() (int, error) { t.Error("asked twice at once"); return 0, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one that gave up waiting got %v", err)
	}

	second := make(chan int, 1)
	go func() {
		v, _ := Do(With(context.Background(), m), "a", nil, func() (int, error) { return 7, nil })
		second <- v
	}()
	time.Sleep(20 * time.Millisecond)
	giveUp()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("the first got %v", err)
	}
	select {
	case v := <-second:
		if v != 7 {
			t.Errorf("the second got %d", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second waits forever")
	}
}
