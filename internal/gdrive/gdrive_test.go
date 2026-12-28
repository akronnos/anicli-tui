package gdrive

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive/gdrivetest"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-gdrive-test-")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "rclone.conf"), nil, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir) // nothing is read of the user's folders
	os.Unsetenv("XDG_DOWNLOAD_DIR")
	os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf")) // never the user's remotes
	WindowsUsers = filepath.Join(dir, "Users")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const (
	id   = "123456-abcdefghij.apps.googleusercontent.com"
	file = `{"installed":{"client_id":"` + id + `","project_id":"p","auth_uri":"https://accounts.google.com/o/oauth2/auth","client_secret":"GOCSPX-x","redirect_uris":["http://localhost"]}}`
)

func save(t *testing.T, p, data string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClientsAsTheyAreGiven(t *testing.T) {
	mine := Client{id, "GOCSPX-x"}
	home, _ := os.UserHomeDir()
	dir := t.TempDir()
	at := save(t, filepath.Join(dir, "client_secret_"+id+".json"), file)
	save(t, filepath.Join(home, "x", "client_secret.json"), file)
	for typed, want := range map[string]string{
		file:                     "",
		"\n  " + file + "\n":     "",
		at:                       "",
		`"` + at + `" `:          "",
		dir:                      "",
		"~/x/client_secret.json": "",
		id + "  GOCSPX-x":        "",
		`{"client_id":"` + id + `","client_secret":"GOCSPX-x"}`:                                                                     "",
		`{"web":{"client_id":"` + id + `","client_secret":"GOCSPX-x","redirect_uris":["https://x.org","http://127.0.0.1:53682/"]}}`: "",
		`{"web":{"client_id":"` + id + `","client_secret":"GOCSPX-x","redirect_uris":["https://x.org"]}}`:                           "of the type Web",
		`{"type":"service_account","client_id":"123","private_key":"k"}`:                                                            "service account",
		`{"installed":{"client_id":"` + id + `"}}`:                                                                                  "has no secret",
		`{"other":1}`:      "isn't the client_secret.json",
		`{"installed":`:    "isn't the client_secret.json",
		id:                 "with a space between them",
		id + " a b":        "with a space between them",
		"":                 "say where client_secret.json is",
		t.TempDir():        "has no client_secret.json",
		dir + "/none.json": "none.json: no such file",
	} {
		got, err := ReadClient(typed)
		if want == "" && (err != nil || got != mine) || want != "" && (err == nil || !strings.Contains(err.Error(), want) || got != Client{}) {
			t.Errorf("%q: %+v, %v", typed, got, err)
		}
	}
	for id, want := range map[string]string{id: "123456-abcdef…", "123456-abc" + idEnd: "123456-abc", "other": "other"} {
		if got := (Client{ID: id}).Short(); got != want {
			t.Errorf("%s in short: %s", id, got)
		}
	}
}

// The files of a browser are found where it saves them, the newest first and
// each client once.
func TestDownloadedClients(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := WindowsUsers
	t.Cleanup(func() { WindowsUsers = old })
	WindowsUsers = t.TempDir()
	t.Setenv("WSL_DISTRO_NAME", "Arch")
	other := strings.ReplaceAll(file, "123456", "777")
	third := strings.ReplaceAll(file, "123456", "888")
	for p, data := range map[string]string{
		"Downloads/client_secret_1.json": file, "Downloads/client_secret_1 (1).json": file, "Downloads/client_secret_2.json": other,
		"Downloads/client_secret_3.json": "nothing of Google", "Downloads/other.json": third,
	} {
		save(t, filepath.Join(home, p), data)
	}
	was := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(home, "Downloads", "client_secret_2.json"), was, was); err != nil {
		t.Fatal(err)
	}
	save(t, filepath.Join(WindowsUsers, "me", "Downloads", "client_secret_9.json"), third)
	var got []string
	for _, k := range Downloaded("", t.TempDir()) {
		if k.File == "" || k.Remote != "" {
			t.Errorf("found %+v", k)
		}
		got = append(got, k.Short())
	}
	if want := []string{"123456-abcdef…", "777-abcdef…", "888-abcdef…"}; !slices.Equal(got, want) {
		t.Errorf("found %q", got)
	}
}

func TestNamesOfRemotes(t *testing.T) {
	known := []Remote{{"gdrive", "drive"}, {"gdrive2", "drive"}, {"box", "dropbox"}}
	if got := FreeName(known); got != "gdrive3" {
		t.Errorf("suggests %q", got)
	}
	if got := FreeName(nil); got != "gdrive" {
		t.Errorf("suggests %q", got)
	}
	for name, want := range map[string]string{
		"new": "", "my drive": "", "conta-é_1": "", "a": "",
		"box": "already has a remote called box", "": "letters", "a:b": "letters", "a/b": "letters", "-a": "letters", " a": "letters", "a ": "letters",
	} {
		if err := CheckName(name, known); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// Somebody signs in, in the browser of this device or of another, and rclone
// has a remote that it knows how to use.
func TestSigningInMakesARemote(t *testing.T) {
	g := gdrivetest.Serve(t, map[string]string{id: "GOCSPX-x"})
	ctx, r := t.Context(), Rclone{}
	make := func(name string, c Client, here bool) {
		t.Helper()
		l, err := r.SignIn(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		if strings.HasPrefix(l.URL, returnTo) || !strings.Contains(l.URL, "prompt=select_account+consent") {
			t.Errorf("to open: %s", l.URL)
		}
		if g.Kept() != "" && !strings.Contains(g.Kept(), "[gdrive]") {
			t.Error("the sign-in changed the remotes")
		}
		ended := g.Allow(l.URL, here)
		if !here {
			for _, wrong := range []string{"", "http://127.0.0.1:53682/", "https://accounts.google.com/signin", strings.Replace(ended, "state=", "state=x", 1)} {
				if err := l.Paste(ctx, wrong); err == nil {
					t.Errorf("took %q", wrong)
				}
			}
			if err := l.Paste(ctx, " "+ended[:40]+"\n"+ended[40:]+" "); err != nil {
				t.Fatal(err)
			}
		}
		token, err := l.Token()
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Create(ctx, name, c, token); err != nil {
			t.Fatal(err)
		}
	}
	make("gdrive", Client{id, "GOCSPX-x"}, true)
	make("my drive", Client{}, false)
	for i, want := range []string{id, ""} {
		if q := g.Asked()[i]; q.Get("client_id") != want && want != "" || q.Get("client_id") == "" || q.Get("scope") != "https://www.googleapis.com/auth/drive" || q.Get("access_type") != "offline" {
			t.Errorf("Google was asked %v", q)
		}
	}
	remotes, err := r.Remotes(ctx)
	if want := []Remote{{"gdrive", "drive"}, {"my drive", "drive"}}; err != nil || !slices.Equal(remotes, want) {
		t.Errorf("rclone knows %+v, %v", remotes, err)
	}
	if got, want := r.Clients(ctx), []Known{{Client: Client{id, "GOCSPX-x"}, Remote: "gdrive"}}; !slices.Equal(got, want) {
		t.Errorf("their clients are %+v", got)
	}
	kept := g.Kept()
	if strings.Count(kept, `"refresh_token":"again"`) != 2 || strings.Count(kept, "scope = drive\n") != 2 || strings.Count(kept, "client_id") != 1 {
		t.Errorf("rclone keeps:\n%s", kept)
	}

	// One that is there stays as it is.
	if err := r.Create(ctx, "gdrive", Client{}, "{}"); err == nil || g.Kept() != kept {
		t.Errorf("replaced one: %v", err)
	}
}

func TestSignInsThatDoNotWork(t *testing.T) {
	g := gdrivetest.Serve(t, map[string]string{id: "GOCSPX-x"})
	ctx, r := t.Context(), Rclone{}
	begin := func(ctx context.Context, c Client) *Login {
		t.Helper()
		l, err := r.SignIn(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	ends := func(l *Login, want string) {
		t.Helper()
		if token, err := l.Token(); token != "" || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ended with %q, %v, not %q", token, err, want)
		}
	}

	l := begin(ctx, Client{id, "another"})
	if _, err := r.SignIn(ctx, Client{}); err == nil || !strings.Contains(err.Error(), "another sign-in of rclone is open") {
		t.Errorf("two at once: %v", err)
	}
	g.Allow(l.URL, true)
	ends(l, "doesn't know that client ID")

	l = begin(ctx, Client{})
	refused := returnTo + "?error=access_denied&state=" + l.state
	if err := l.Paste(ctx, refused); err != nil {
		t.Fatal(err)
	}
	ends(l, "the access was refused")

	l = begin(ctx, Client{})
	l.Close()
	ends(l, "canceled")
	short, cancel := context.WithCancel(ctx)
	l = begin(short, Client{}) // the port is free again
	cancel()
	ends(l, "canceled")

	if g.Kept() != "" {
		t.Errorf("rclone keeps:\n%s", g.Kept())
	}
	if _, err := (Rclone{Bin: "no-such-rclone"}).SignIn(ctx, Client{}); err == nil || !strings.Contains(err.Error(), "install rclone") {
		t.Errorf("without rclone: %v", err)
	}
	if _, err := (Rclone{Flags: []string{"--no-such-flag"}}).SignIn(ctx, Client{}); err == nil || !strings.Contains(err.Error(), "no-such-flag") {
		t.Errorf("a flag that rclone doesn't know: %v", err)
	}
}

func TestWhetherANewRemoteAnswers(t *testing.T) {
	if _, err := (Rclone{}).Remotes(t.Context()); err != nil {
		t.Skip(err)
	}
	drive, flags := drivetest.Serve(t)
	drive.Put("Animes/x", []byte("x"), time.Now())
	r := Rclone{Flags: flags}
	if err := r.Answers(t.Context(), "gd"); err != nil {
		t.Error(err)
	}
	if err := r.Answers(t.Context(), "none"); err == nil || !strings.Contains(err.Error(), "didn't find section") {
		t.Errorf("one that isn't there: %v", err)
	}
	const off = `2026/12/27 20:00:00 CRITICAL: Failed to lsf with 2 errors: last error was: error in ListJSON: googleapi: Error 403: Google Drive API has not been used in project 123 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/drive.googleapis.com/overview?project=123 then retry.`
	bin := save(t, filepath.Join(t.TempDir(), "rclone"), "#!/bin/sh\necho '"+off+"' >&2\nexit 1\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (Rclone{Bin: bin}).Answers(t.Context(), "gd"); err == nil || !strings.HasSuffix(err.Error(), "turn it on at https://console.developers.google.com/apis/api/drive.googleapis.com/overview?project=123 and wait some minutes") {
		t.Errorf("without the API: %v", err)
	}
}

// What is suggested for a new remote, and what is refused beforehand.
func TestWhatIsSuggested(t *testing.T) {
	s := config.Settings{DefaultRemote: "gdrive:Backup/Animes", ExtraRemotes: []string{"/mnt/d/Anime", ":local:/x", "far:Other", "farther:Animes"}}
	known := []Remote{{Name: "gdrive", Type: "drive"}, {Name: "gdrive2", Type: "drive"}}
	for _, c := range []struct {
		wanted []string
		want   string
	}{
		{nil, "gdrive3:Backup/Animes"},
		{s.Remotes(), "far:Other"},
		{[]string{"farther:Animes", "far:Other"}, "farther:Animes"},
		{[]string{"", "gdrive:Backup/Animes", "/mnt/d/Anime", ":local:/x"}, "gdrive3:Backup/Animes"},
	} {
		if n := Suggest(s, known, c.wanted...); n.Target() != c.want || n.Check(s, known) != nil {
			t.Errorf("for %q: %s, %v, want %s", c.wanted, n.Target(), n.Check(s, known), c.want)
		}
	}
	for _, n := range []New{{Name: "gdrive2", Folder: "x"}, {Name: "far", Folder: "Other/inside"}, {Name: "a/b"}} {
		if n.Check(s, known) == nil {
			t.Errorf("%s could be made", n.Target())
		}
	}
}

func TestTheNameIsEnough(t *testing.T) {
	known := []Remote{{Name: "gdrive2", Type: "drive"}, {Name: "my box", Type: "crypt"}}
	for typed, want := range map[string]string{" gdrive2 ": "gdrive2:Animes", "my box": "my box:Animes", "gdrive2:": "gdrive2:", "gdrive2:x": "gdrive2:x", "gdrive3": "gdrive3", "/mnt/d": "/mnt/d", "": ""} {
		if got := Whole(typed, "Animes", known); got != want {
			t.Errorf("%q: %q, want %q", typed, got, want)
		}
	}
	if known[0].Kind() != "Google Drive" || known[1].Kind() != "crypt" {
		t.Error("what they are called")
	}
}
