package cli

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/config"
)

// A log gets what changes, not every number of it.
func TestStatusLineInALog(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := newStatusLine(w)
	for _, msg := range []string{"Looking", "Looking", "Wait: 56 s…", "Wait: 55 s…", "Found 3", "Wait: 54 s…"} {
		s.Set(msg)
	}
	s.at = s.at.Add(-logEvery - time.Second)
	s.Set("Wait: 44 s…")
	s.Set("Wait: 43 s…")
	s.Clear()
	s.Set("Wait: 42 s…")
	w.Close()
	got, _ := io.ReadAll(r)
	if want := "Looking\nWait: 56 s…\nFound 3\nWait: 54 s…\nWait: 44 s…\nWait: 42 s…\n"; string(got) != want {
		t.Errorf("got %q", got)
	}
}

// Whoever lists folders of the cloud says when it has to wait.
func TestCommandsTellThatTheyWait(t *testing.T) {
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	cloud := anitsutest.Serve(t, map[string][]byte{"Animes/Letra S/Show/01.mkv": make([]byte, 10)})
	if err := config.Save(config.Settings{BaseURL: cloud.URL}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "x", "expires_at": int64(4102444800)}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ls", "Animes/Letra S/Show"}, {"size", "Animes/Letra S/Show"}, {"download", "--no-ost", "--no-covers", "-o", t.TempDir(), "Animes/Letra S/Show"}} {
		t.Run(args[0], func(t *testing.T) {
			left := 1
			cloud.Refuse(func(string) (string, bool) { left--; return "2", left >= 0 })
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = w
			printed(t, func() {
				root := NewRootCmd(nil)
				root.SetArgs(args)
				err = root.ExecuteContext(t.Context())
			})
			os.Stderr = old
			w.Close()
			said, _ := io.ReadAll(r)
			if err != nil || strings.Count(string(said), "The cloud asks to wait: ") != 1 {
				t.Errorf("%v, said %q", err, said)
			}
		})
	}
}
