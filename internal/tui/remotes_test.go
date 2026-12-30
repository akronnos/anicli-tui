package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

// withRemotes has the backup of m on these remotes.
func withRemotes(t *testing.T, m *Model, remotes ...string) {
	t.Helper()
	m.settings.DefaultRemote, m.settings.ExtraRemotes = remotes[0], remotes[1:]
	archive.SetBackupRemotes(remotes)
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	m.remoteSpaceFn = func(_ context.Context, r string) (archive.Space, error) {
		switch r {
		case "gdrive:Animes":
			return archive.Space{Free: 1 << 30, Total: 15 << 30}, nil
		case "g2:Animes":
			return archive.Space{Free: 9 << 30, Total: -1}, nil
		}
		return archive.Space{Free: -1, Total: -1}, errors.New("has no about")
	}
}

func TestRemotesWindow(t *testing.T) {
	m := muxTestModel(t, 42, 40)
	withRemotes(t, m, "gdrive:Animes")
	m.tab = TabRemote
	m.remoteListFn = func(context.Context, string, bool) ([]archive.RemoteEntry, error) { return nil, nil }
	saved := func() []string {
		t.Helper()
		s, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		return s.Remotes()
	}
	_, cmd := m.Update(keyMsgFromString("o"))
	deliver(t, m, cmd)
	if view := screen(m); m.modal != ModalRemotes || !strings.Contains(view, "★ gdrive:Animes") || !strings.Contains(view, "1.0 GiB free of 15.0 GiB") {
		t.Fatalf("o:\n%s", view)
	}

	keys(m, "a")
	m.remotes.in.SetValue("gdrive:Animes/Letra A")
	keys(m, "enter")
	if !m.statusIsErr || !m.remotes.adding || len(m.settings.ExtraRemotes) != 0 {
		t.Errorf("a folder inside another was added: %q", m.statusMsg)
	}
	m.remotes.in.SetValue("g2:Animes")
	_, cmd = m.Update(keyMsgFromString("enter"))
	deliver(t, m, cmd)
	if got := saved(); !slices.Equal(got, []string{"gdrive:Animes", "g2:Animes"}) || !strings.Contains(screen(m), "9.0 GiB free") {
		t.Fatalf("saved %q\n%s", got, screen(m))
	}
	if !slices.Equal(archive.BackupRemotes(), saved()) {
		t.Errorf("in use: %q", archive.BackupRemotes())
	}

	keys(m, "enter") // the new one, focused, becomes the default
	if got := saved(); got[0] != "g2:Animes" || m.remoteDir != "g2:Animes" || m.remoteLoaded {
		t.Errorf("default: %q, browser in %s", got, m.remoteDir)
	}
	keys(m, "down", "x")
	if m.modal != ModalConfirm {
		t.Fatal("removed without asking")
	}
	keys(m, "y")
	if got := saved(); !slices.Equal(got, []string{"g2:Animes"}) || m.modal != ModalRemotes {
		t.Errorf("after removing: %q, modal %v", got, m.modal)
	}
	keys(m, "esc")
	if m.modal != ModalNone {
		t.Error("still open")
	}
}

func TestUploadDestination(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	withRemotes(t, m, "gdrive:Animes")
	m.openStreamModal([]string{"Animes/X"}, false)
	if dir, chosen := m.destination(m.streamRemoteIn); dir != "gdrive:Animes" || chosen {
		t.Errorf("one remote: %q, %v", dir, chosen)
	}

	withRemotes(t, m, "gdrive:Animes", "g2:Animes")
	m.openStreamModal([]string{"Animes/X"}, false)
	keys(m, "down")
	want := func(dir string, chosen bool, text string) {
		t.Helper()
		if d, c := m.destination(m.streamRemoteIn); d != dir || c != chosen {
			t.Errorf("destination %q, %v, want %q, %v", d, c, dir, chosen)
		}
		if view := flat(m); !strings.Contains(view, text) {
			t.Errorf("no %q in\n%s", text, view)
		}
	}
	want("gdrive:Animes", false, "automatic: gdrive:Animes")
	keys(m, "right")
	want("gdrive:Animes", true, "even if the anime")
	keys(m, "right")
	want("g2:Animes", true, "g2:Animes")
	keys(m, "right")
	want("gdrive:Animes", false, "automatic")
	keys(m, "left")
	want("g2:Animes", true, "g2:Animes")
	m.streamRemoteIn.SetValue("other:place") // typed: ←→ move the cursor
	keys(m, "left")
	want("other:place", true, "other:place")
}

func TestRemoteTabWithSeveralRemotes(t *testing.T) {
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{}}
	m := newRemoteBrowserModel(t, f)
	m.loggedIn = true
	withRemotes(t, m, "gdrive:Animes", "g2:Animes")
	both := remoteArchEntry("gdrive:Animes", "Both.tar.enc")
	both.Parts = []archive.RemoteEntry{remoteArchEntry("g2:Animes", "Both.part2.tar.enc")}
	f.set("gdrive:Animes", remoteArchEntry("gdrive:Animes", "One.tar.enc"), remoteArchEntry("g2:Animes", "Two.tar.enc"), both)
	deliver(t, m, m.ensureRemoteLoaded())

	rows := map[string]string{}
	for line := range strings.Lines(screen(m)) {
		for _, name := range []string{"One.tar.enc", "Two.tar.enc", "Both.tar.enc"} {
			if strings.Contains(line, name) && rows[name] == "" {
				rows[name] = line
			}
		}
	}
	if strings.Contains(rows["One.tar.enc"], "gdrive") || !strings.Contains(rows["Two.tar.enc"], "g2") || !strings.Contains(rows["Both.tar.enc"], "gdrive+g2") {
		t.Errorf("rows %q", rows)
	}
	if !strings.Contains(screen(m), "Backup on 2 remotes") {
		t.Errorf("title:\n%s", screen(m))
	}

	// A remote that doesn't answer: the rest shows, and is asked for again.
	m.remoteListFn = func(ctx context.Context, dir string, forget bool) ([]archive.RemoteEntry, error) {
		entries, err := f.list(ctx, dir, forget)
		return entries, errors.Join(err, &archive.PartialError{Remotes: []string{"g2:Animes"}, Err: errors.New("token expired")})
	}
	deliver(t, m, m.openRemoteDir("gdrive:Animes", "", true))
	if view := screen(m); !strings.Contains(view, "token expired") || !strings.Contains(view, "One.tar.enc") || m.remoteErr != "" {
		t.Errorf("with a remote missing (%s):\n%s", m.remoteErr, view)
	}
	m.remoteListFn = f.list
	deliver(t, m, m.openRemoteDir("gdrive:Animes", "", true))
	if strings.Contains(screen(m), "token expired") {
		t.Error("the warning stays")
	}
}

// What is renamed in the view of every remote stays on its own.
func TestRenameKeepsTheRemote(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{}}
	m := newRemoteBrowserModel(t, f)
	one, two := t.TempDir(), t.TempDir()
	withRemotes(t, m, ":local:"+one, ":local:"+two)
	if err := os.WriteFile(filepath.Join(two, "Old.tar.enc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := m.cmdRenameRemote(":local:"+one, ":local:"+two+"/Old.tar.enc", "New.tar.enc")().(msgRemoteFsOpDone)
	if msg.err != nil || msg.dir != ":local:"+one {
		t.Fatalf("rename: %+v", msg)
	}
	if _, err := os.Stat(filepath.Join(two, "New.tar.enc")); err != nil {
		t.Error(err)
	}
}

// A name that is taken is refused, and the message says so on a phone too.
func TestRenameToWhatIsThere(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	inEveryLanguage(t, func(t *testing.T) {
		m := newRemoteBrowserModel(t, &fakeRemote{dirs: map[string][]archive.RemoteEntry{}})
		m.loggedIn = true
		dir := t.TempDir()
		withRemotes(t, m, ":local:"+dir)
		show, special := filepath.Join(dir, "Dr.Stone.tar.enc"), filepath.Join(dir, "Special.tar.enc")
		loose := filepath.Join(dir, "loose.txt")
		for _, p := range []string{show, special, loose} {
			if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		check := func(where, starts string) {
			t.Helper()
			for _, h := range []int{37, 21} {
				if got := strings.Join(strings.Fields(strings.Join(m.toastLines(42, h), " ")), " "); !strings.HasPrefix(got, starts) || !m.statusIsErr {
					t.Errorf("%s, 42x%d: %q, want %q first", where, h, got, starts)
				}
			}
			for _, p := range []string{show, special, loose} {
				if got, _ := os.ReadFile(p); string(got) != filepath.Base(p) {
					t.Errorf("%s: %s has %q", where, p, got)
				}
			}
		}

		msg := m.cmdRenameRemote(":local:"+dir, ":local:"+special, "Dr.Stone.tar.enc")().(msgRemoteFsOpDone)
		m.handleRemoteFsOpMsg(msg)
		whole := i18n.F("Remote: %s", i18n.Errorf("%s exists already: choose another name, or %s to add this one to it", "Dr.Stone.tar.enc", "Dr.Stone.part2.tar.enc"))
		if m.statusMsg != whole {
			t.Errorf("says %q, want %q", m.statusMsg, whole)
		}
		if got := strings.Join(m.toastLines(42, 37), " "); strings.Contains(got, "…") {
			t.Errorf("cut on a phone: %q", got)
		}
		check("remote", i18n.F("Remote: %s", i18n.Errorf("%s exists already: choose another name", "Dr.Stone.tar.enc")))

		m.tab = TabLocal
		m.loadLocalDir(dir, "loose.txt")
		rename := func(to string) {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
			if m.localActionMode != "rename" {
				t.Fatalf("no box to rename in: %q", m.localActionMode)
			}
			m.localAddIn.SetValue(to)
			m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		}
		rename("Special.tar.enc")
		check("local", i18n.F("Couldn't rename: %s", i18n.Errorf("%s exists already: choose another name", "Special.tar.enc")))

		// Where capitals don't count, as on a phone, the new name is there already:
		// it is the same file, as this one is.
		if err := os.Link(loose, filepath.Join(dir, "LOOSE.txt")); err != nil {
			t.Skip(err)
		}
		m.loadLocalDir(dir, "loose.txt")
		if rename("LOOSE.txt"); m.statusIsErr {
			t.Errorf("the capitals of a name can't be changed: %s", m.statusMsg)
		}
	})
}
