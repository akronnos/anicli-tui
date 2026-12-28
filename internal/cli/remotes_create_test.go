package cli

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive/gdrivetest"
)

// "remotes create" signs in to Google, and what the browser of another device
// ended at can be pasted.
func TestRemotesCreate(t *testing.T) {
	const id = "123456-abcdefghij.apps.googleusercontent.com"
	google := gdrivetest.Serve(t, map[string]string{id: "GOCSPX-x"})
	for _, v := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	file := filepath.Join(t.TempDir(), "client_secret_1.json")
	if err := os.WriteFile(file, []byte(`{"installed":{"client_id":"`+id+`","client_secret":"GOCSPX-x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// create runs it, and allows the access as somebody on another device
	// would, once there is a link.
	create := func(args ...string) (said string, err error) {
		t.Helper()
		in, typing := io.Pipe()
		read, out := io.Pipe()
		cmd := newRemotesCmd()
		cmd.SetArgs(append([]string{"create", "--no-browser"}, args...))
		cmd.SetIn(in)
		cmd.SetOut(out)
		cmd.SetErr(out)
		cmd.SilenceUsage = true
		go func() {
			err = cmd.ExecuteContext(t.Context())
			_ = out.Close()
			_ = in.Close()
		}()
		for lines := bufio.NewScanner(read); lines.Scan(); {
			said += lines.Text() + "\n"
			if link := strings.TrimSpace(lines.Text()); strings.HasPrefix(link, "http") {
				ended := google.Allow(link, false)
				go func() { _, _ = io.WriteString(typing, "something else\n\n"+ended+"\n") }()
			}
		}
		return said, err
	}
	remotes := func() []string {
		s, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		return s.Remotes()
	}

	said, err := create("--client-secret", file)
	if err != nil || !slices.Equal(remotes(), []string{"gdrive:Animes"}) {
		t.Fatalf("the backup is on %q, %v:\n%s", remotes(), err, said)
	}
	for _, want := range []string{"Google client: 123456-abcdef… (yours)\n", "Invalid input: that isn't the address where the browser ended", "gdrive was made, and gdrive:Animes is now part of the backup.\n", "Warning: gdrive was made, but doesn't answer: "} {
		if !strings.Contains(said, want) {
			t.Errorf("it doesn't say %q:\n%s", want, said)
		}
	}
	// The client is kept, and another folder can be told.
	if said, err = create("two:Backup/Animes/"); err != nil || !slices.Equal(remotes(), []string{"gdrive:Animes", "two:Backup/Animes"}) || !strings.Contains(said, "Google client: 123456-abcdef… (yours)\n") {
		t.Errorf("the backup is on %q, %v:\n%s", remotes(), err, said)
	}
	if said, err = create("three", "--shared-client"); err != nil || !strings.Contains(said, "Google client: rclone's own") || strings.Count(google.Kept(), "client_id = "+id) != 2 {
		t.Errorf("with rclone's own, %v:\n%s", err, said)
	}
	// Another device got the list of the remotes with the sync, and signs in to
	// those that its rclone doesn't know, with the same names and folders.
	s, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.ExtraRemotes = append(s.ExtraRemotes, "far:Other/Animes", "/mnt/d/Anime", "farther:Animes")
	if err := config.Save(s); err != nil {
		t.Fatal(err)
	}
	list := func() string {
		var out strings.Builder
		cmd := newRemotesCmd()
		cmd.SetArgs([]string{})
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if said := list(); strings.Count(said, "rclone doesn't know it") != 2 || !strings.Contains(said, "`anicli remotes create farther` signs in") {
		t.Errorf("the list:\n%s", said)
	}
	all := remotes()
	for _, args := range [][]string{{"farther"}, nil} {
		if said, err = create(args...); err != nil || !slices.Equal(remotes(), all) || !strings.Contains(said, "this device has access to far") || strings.Contains(said, "same account as far") || !strings.Contains(said, "123456-abcdef… (yours)") {
			t.Errorf("create %q: the backup is on %q, %v:\n%s", args, remotes(), err, said)
		}
	}
	if said := list(); strings.Contains(said, "rclone doesn't know it") {
		t.Errorf("the list:\n%s", said)
	}
	kept := google.Kept()
	for args, want := range map[string]string{
		"two":                         "already has a remote called two",
		"a/b":                         "the name may have letters",
		"four --client-secret /x/y/z": "/x/y/z: no such file",
	} {
		if said, err := create(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(said, "http") || google.Kept() != kept {
			t.Errorf("create %s: %v:\n%s", args, err, said)
		}
	}
}
