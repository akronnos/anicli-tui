package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The refresh_token works once: whoever asked and gives up meanwhile still gets
// what came instead of it.
func TestRefreshFinishesOnceItAsked(t *testing.T) {
	ctx, giveUp := context.WithCancel(context.Background())
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		giveUp()
		_, _ = io.WriteString(w, `{"access_token":"novo","refresh_token":"b","expires_in":3600}`)
	}))
	defer srv.Close()
	old := Session{"access_token": "velho", "refresh_token": "a"}
	got, err := RefreshWithBase(ctx, srv.URL, old)
	if err != nil || strField(got, "refresh_token") != "b" {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := RefreshWithBase(ctx, srv.URL, old); !errors.Is(err, context.Canceled) || asked.Load() != 1 {
		t.Errorf("asked %d times, the last by one that had given up: %v", asked.Load(), err)
	}
}
