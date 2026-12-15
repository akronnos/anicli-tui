package anitsu

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/auth"
)

// Regression: when a session expires mid-transfer, every parallel worker gets
// a 401 at the same moment. Each used to refresh the session again, one round
// trip after another under the client lock (rotating the refresh token N
// times while every other request waited). Only the first should refresh; the
// rest must reuse the cookie it produced.
func TestConcurrentUnauthorizedRefreshesSessionOnce(t *testing.T) {
	const workers = 8
	expires := time.Now().Add(time.Hour).Unix()
	oldSess := auth.Session{"access_token": "old", "refresh_token": "r0", "expires_at": expires}
	newSess := auth.Session{"access_token": "new", "refresh_token": "r1", "expires_at": expires}
	oldCookie, err := auth.CookieFromSession(oldSess)
	if err != nil {
		t.Fatal(err)
	}
	newCookie, err := auth.CookieFromSession(newSess)
	if err != nil {
		t.Fatal(err)
	}

	// Hold every request carrying the expired cookie until all workers have
	// sent one, so each of them really receives a 401 for the old session.
	var (
		arrived    atomic.Int32
		allArrived = make(chan struct{})
		closeOnce  sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Cookie") {
		case newCookie:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		case oldCookie:
			if arrived.Add(1) == workers {
				closeOnce.Do(func() { close(allArrived) })
			}
			select {
			case <-allArrived:
			case <-time.After(5 * time.Second):
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	c, err := NewClientWithSession(srv.URL, oldSess, false)
	if err != nil {
		t.Fatal(err)
	}
	var refreshes atomic.Int32
	c.refresh = func(ctx context.Context, old auth.Session) (auth.Session, error) {
		refreshes.Add(1)
		time.Sleep(10 * time.Millisecond) // a real refresh is a network round trip
		return newSess, nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.doAPI(context.Background(), "/api/files", nil, true)
			if err != nil {
				errs <- err
				return
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("request after session refresh failed: %v", err)
	}
	if got := arrived.Load(); got != workers {
		t.Fatalf("expected all %d workers to hit the expired session, got %d", workers, got)
	}
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("session refreshed %d times for one expiry, want 1", got)
	}
}
