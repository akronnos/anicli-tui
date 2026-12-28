// Package gdrivetest answers like the sign-in of Google in tests, to the real
// rclone.
package gdrivetest

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Google is a running stand-in.
type Google struct {
	t      testing.TB
	Config string // the file that rclone keeps the remotes of the test in

	mu     sync.Mutex
	asked  []url.Values
	secret map[string]string
}

// Serve has the rclones that the test starts sign in to a stand-in, and keep
// their remotes for the test alone. secrets has those of the clients that it
// knows, by ID; rclone's own is always known.
//
// rclone waits for the browser at one port, always the same: tests that sign
// in take turns, also those of other packages.
func Serve(t testing.TB, secrets map[string]string) *Google {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	turn(t)
	g := &Google{t: t, secret: secrets, Config: filepath.Join(t.TempDir(), "rclone.conf")}
	if err := os.WriteFile(g.Config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	t.Setenv("RCLONE_CONFIG", g.Config)
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1") // the remotes have nowhere to go; drivetest changes that
	t.Setenv("RCLONE_LOW_LEVEL_RETRIES", "1")     // which takes no 12 s to find out
	t.Setenv("RCLONE_DRIVE_AUTH_URL", srv.URL+"/auth")
	t.Setenv("RCLONE_DRIVE_TOKEN_URL", srv.URL+"/token")
	return g
}

func turn(t testing.TB) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		mine, err := net.Listen("tcp", "127.0.0.1:53681")
		if err == nil {
			t.Cleanup(func() { _ = mine.Close() })
			port, err := net.Listen("tcp", "127.0.0.1:53682")
			if err != nil {
				t.Skip("rclone is signing in on this device:", err)
			}
			_ = port.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("other tests don't end their sign-ins:", err)
		}
	}
}

func (g *Google) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	g.mu.Lock()
	defer g.mu.Unlock()
	switch r.URL.Path {
	case "/auth":
		q := r.URL.Query()
		g.asked = append(g.asked, q)
		http.Redirect(w, r, q.Get("redirect_uri")+"?state="+url.QueryEscape(q.Get("state"))+"&code=4%2Fcode&scope=drive", http.StatusFound)
	case "/token":
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
		w.Header().Set("Content-Type", "application/json")
		if want, known := g.secret[id]; id != "" && !strings.HasPrefix(id, "202264815644") && (!known || want != secret) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client", "error_description": "The OAuth client was not found."})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access of " + r.Form.Get("code"), "refresh_token": "again", "token_type": "Bearer", "expires_in": 3600})
	default:
		http.NotFound(w, r)
	}
}

// Asked are the questions that browsers brought so far.
func (g *Google) Asked() []url.Values {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

// Allow opens a sign-in in a browser where somebody allows it, and returns the
// address where that ends. It only opens it when it is on this device.
func (g *Google) Allow(signIn string, here bool) (ended string) {
	g.t.Helper()
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	open := func(address string) *http.Response {
		resp, err := client.Get(address)
		if err != nil {
			g.t.Error(err)
			return &http.Response{}
		}
		_ = resp.Body.Close()
		return resp
	}
	ended = open(signIn).Header.Get("Location")
	if here && ended != "" {
		open(ended)
	}
	return ended
}

// Kept is what rclone keeps of the remotes.
func (g *Google) Kept() string {
	data, err := os.ReadFile(g.Config)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(data)
}
