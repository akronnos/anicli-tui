package tui

import (
	"os"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/gdrive"
)

// someRemotes is what rclone knows, unless it fails.
func someRemotes(m *Model, err string) {
	m.rcloneHas = rcloneRemotes{looked: true, err: err, known: []gdrive.Remote{
		{Name: "gdrive", Type: "drive"}, {Name: "second account", Type: "drive"}, {Name: "box", Type: "crypt"},
	}}
}

// Wherever a remote is typed, those that rclone knows can be chosen.
func TestRemotesAreChosenFromAList(t *testing.T) {
	conf := "[gdrive]\ntype = drive\n[second account]\ntype = drive\n[box]\ntype = crypt\n"
	file := t.TempDir() + "/rclone.conf"
	if err := os.WriteFile(file, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG", file)
	m := muxTestModel(t, 42, 44)
	withRemotes(t, m, "gdrive:Animes")
	// open does what brings a field into focus, and has rclone tell what it has.
	open := func(key ...string) {
		t.Helper()
		takes[msgRcloneRemotes](t, m, runCmd(keys(m, key...)))
	}
	list := func(want ...string) {
		t.Helper()
		if got := m.targets(m.remoteField()); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", m.remoteField(), got, want)
		}
	}

	// To add one: it is written in the field, where it can be changed.
	m.openRemotes()
	open("a")
	list("second account:Animes", "box:Animes")
	if v := flat(m); !strings.Contains(v, "second account:Animes") || !strings.Contains(v, "box:Animes · crypt") {
		t.Errorf("the list:\n%s", screen(m))
	}
	in := &m.remotes.in
	steps := func(key, want string, cur int) {
		t.Helper()
		if keys(m, key); in.Value() != want || m.pick.cur != cur {
			t.Errorf("%s: %q, row %d, want %q, %d", key, in.Value(), m.pick.cur, want, cur)
		}
	}
	steps("z", "z", 0)
	steps("up", "z", 0)
	steps("down", "second account:Animes", 1)
	steps("down", "box:Animes", 2)
	steps("down", "box:Animes", 2)
	steps("2", "box:Animes2", 0)
	steps("down", "second account:Animes", 1)
	steps("up", "box:Animes2", 0)
	steps("down", "second account:Animes", 1)
	keys(m, "enter")
	if !slices.Equal(m.settings.Remotes(), []string{"gdrive:Animes", "second account:Animes"}) {
		t.Fatalf("the backup is on %q", m.settings.Remotes())
	}
	// Its name alone is enough.
	open("a")
	list("box:Animes")
	in.SetValue("box")
	keys(m, "enter")
	if r := m.settings.Remotes(); len(r) != 3 || r[2] != "box:Animes" {
		t.Errorf("the backup is on %q", r)
	}
	open("a")
	list()
	if !strings.Contains(flat(m), "rclone has no other remote") {
		t.Errorf("nothing is left:\n%s", screen(m))
	}
	keys(m, "esc", "esc")

	// Among the settings, each with the folder that it usually has.
	m.settings.ExtraRemotes = []string{"second account:Other/Animes"}
	m.tab = TabSettings
	for key, want := range map[string][]string{
		"default_remote": {"gdrive:Animes", "second account:Other/Animes", "box:Animes"},
		"second_copy":    {"box:Animes"},
		"temp_remote":    {"gdrive:.anicli-tmp", "second account:.anicli-tmp", "box:.anicli-tmp"},
		"sync_remote":    {"second account:Other/Animes/.anicli", "box:Animes/.anicli"},
	} {
		m.modal = ModalNone
		m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == key })
		open("enter")
		list(want...)
		m.editSettingIn.SetValue("")
		keys(m, "down", "down", "down")
		if got := m.editSettingIn.Value(); got != want[len(want)-1] || !strings.Contains(screen(m), "› "+got) {
			t.Errorf("%s: %q:\n%s", key, got, screen(m))
		}
	}
	m.modal = ModalNone
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "default_remote" })
	open("enter")
	if strings.Contains(flat(m), "takes the place") {
		t.Errorf("nothing is replaced yet:\n%s", screen(m))
	}
	if keys(m, "down", "down", "down"); !strings.Contains(flat(m), "It takes the place of gdrive:Animes, which is then no longer") {
		t.Errorf("one that isn't in the backup:\n%s", screen(m))
	}
	if keys(m, "up"); strings.Contains(flat(m), "takes the place") {
		t.Errorf("one of the backup changes places:\n%s", screen(m))
	}
	keys(m, "enter")
	if got := m.settings.Remotes(); !slices.Equal(got, []string{"second account:Other/Animes", "gdrive:Animes"}) {
		t.Errorf("the backup is on %q", got)
	}

	// Where a sync begins, on a device that has nothing yet.
	m.settings.DefaultRemote, m.settings.ExtraRemotes, m.settings.SyncRemote = "", nil, ""
	open("Y")
	if v := flat(m); !strings.Contains(v, "←→ chooses among rclone's remotes") {
		t.Errorf("the sync:\n%s", screen(m))
	}
	for _, want := range []string{"gdrive:Animes/.anicli", "second account:Animes/.anicli", "box:Animes/.anicli", ""} {
		if keys(m, "right"); m.syncRemoteIn.Value() != want {
			t.Errorf("the sync goes to %q, want %q", m.syncRemoteIn.Value(), want)
		}
	}
	keys(m, "left")
	if m.syncRemoteIn.Value() != "box:Animes/.anicli" {
		t.Errorf("back to %q", m.syncRemoteIn.Value())
	}
}

// An upload can go to any of rclone's remotes, and what goes to one that isn't
// part of the backup is told.
func TestUploadToAnyRemote(t *testing.T) {
	var m *Model
	for name, in := range map[string]func() string{
		"the upload": func() string {
			m.openStreamModal([]string{"Animes/X"}, false)
			keys(m, "down")
			return m.streamRemoteIn.Value()
		},
		"the merge": func() string {
			m.openMux(ModalNone, nil, false)
			m.mux.stream = true
			m.mux.setFocus(mfRemote)
			return m.mux.in[mfRemote].Value()
		},
	} {
		m = muxTestModel(t, 42, 44)
		withRemotes(t, m, "gdrive:Animes")
		value := func() string {
			if m.modal == ModalMux {
				return m.mux.in[mfRemote].Value()
			}
			return m.streamRemoteIn.Value()
		}
		if got := in(); got != "gdrive:Animes" || m.remoteField() != fieldDestination {
			t.Fatalf("%s goes to %q, in %q", name, got, m.remoteField())
		}
		m.rcloneHas = rcloneRemotes{}
		if keys(m, "right"); value() != "gdrive:Animes" || strings.Contains(flat(m), "(←→ chooses)") {
			t.Errorf("%s, with nothing to choose: %q", name, value())
		}
		someRemotes(m, "")
		if v := flat(m); !strings.Contains(v, "Destination (←→ chooses):") || strings.Contains(v, "Isn't part of the backup") {
			t.Errorf("%s:\n%s", name, screen(m))
		}
		keys(m, "right")
		if value() != "second account:Animes" || !strings.Contains(flat(m), "Isn't part of the backup") {
			t.Errorf("%s goes to %q:\n%s", name, value(), screen(m))
		}
		keys(m, "right", "right")
		if value() != "gdrive:Animes" {
			t.Errorf("%s goes to %q", name, value())
		}
		keys(m, "backspace") // typed: ←→ move the cursor
		if keys(m, "left"); value() != "gdrive:Anime" {
			t.Errorf("%s goes to %q", name, value())
		}
	}
	if m.streamRemoteIn.SetValue("gdrive:Animes/Letra A"); m.destinationHint(m.streamRemoteIn) != "" {
		t.Error("a folder of the backup isn't part of it")
	}
}

// A late answer doesn't replace a newer one.
func TestLateAnswerOfRclone(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	m.cmdRcloneRemotes()
	late := m.rcloneHas.seq
	m.cmdRcloneRemotes()
	m.Update(msgRcloneRemotes{seq: late, known: []gdrive.Remote{{Name: "old"}}})
	if m.rcloneHas.looked {
		t.Error("took the late answer")
	}
}
