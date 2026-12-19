package anitsu

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// OpenDownloadFrom returns the bytes from the offset asked for, or fails.
func TestOpenDownloadFromChecksRangedReplies(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	var mode atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "honours range":
			var start int
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start:])
		case "ignores range":
			_, _ = w.Write(payload)
		case "wrong offset":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()
	c, err := NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		mode    string
		off     int64
		want    string
		wantErr bool
	}{
		{mode: "honours range", off: 10, want: string(payload[10:])},
		{mode: "ignores range", off: 0, want: string(payload)},
		{mode: "ignores range", off: 10, want: string(payload[10:])},
		{mode: "ignores range", off: 9 << 20, wantErr: true}, // too far to skip
		{mode: "wrong offset", off: 10, wantErr: true},
	}
	for _, tc := range cases {
		mode.Store(tc.mode)
		rc, err := c.OpenDownloadFrom(context.Background(), "Animes/Letra S/Show/ep01.mkv", tc.off)
		if tc.wantErr {
			if err == nil {
				_ = rc.Close()
				t.Errorf("%s, offset %d: want an error, got a stream", tc.mode, tc.off)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s, offset %d: %v", tc.mode, tc.off, err)
			continue
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || string(got) != tc.want {
			t.Errorf("%s, offset %d: got %q (err %v), want %q", tc.mode, tc.off, got, err, tc.want)
		}
	}
}
