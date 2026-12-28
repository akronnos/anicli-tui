package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/gdrive/gdrivetest"
)

const (
	googleID   = "123456-abcdefghij.apps.googleusercontent.com"
	googleFile = `{"installed":{"client_id":"` + googleID + `","client_secret":"GOCSPX-x","redirect_uris":["http://localhost"]}}`
)

// takes has m take the next message of that kind from r, and returns what m
// does then.
func takes[T tea.Msg](t *testing.T, m *Model, r *cmdRunner) *cmdRunner {
	t.Helper()
	msg, ok := next[T](r, 30*time.Second)
	if !ok {
		t.Fatalf("no %T came", msg)
	}
	_, cmd := m.Update(msg)
	return runCmd(cmd)
}

// Somebody signs in to a Google Drive from the window of the remotes, first on
// this device and then on another, and the backup is on both.
func TestSignInToANewGoogleDrive(t *testing.T) {
	google := gdrivetest.Serve(t, map[string]string{googleID: "GOCSPX-x"})
	drive, flags := drivetest.Serve(t)
	drive.Put("Animes/Letra S/Show.tar.enc", []byte("a file"), time.Now())
	m := muxTestModel(t, 42, 37)
	withRemotes(t, m, "gd:Animes")
	m.settings.RcloneFlags = flags
	var copied bytes.Buffer
	m.clipOut = &copied
	var opened []string
	m.browser = func(link string) error { opened = append(opened, link); return nil }

	// Without any, the window shows how to get one.
	m.settings.DefaultRemote = ""
	if m.openRemotes(); m.remotes.adding || !strings.Contains(flat(m), "› ＋ Add a remote ＋ Sign in to a Google Drive (n)") {
		t.Errorf("without a remote:\n%s", screen(m))
	}
	m.settings.DefaultRemote = "gd:Animes"
	m.openRemotes()
	begin := func(key ...string) *cmdRunner {
		t.Helper()
		return runCmd(keys(m, key...))
	}
	takes[msgNewRemoteKnown](t, m, begin("down", "down", "enter"))
	if v := flat(m); m.modal != ModalNewRemote || !strings.Contains(v, "Name in rclone: gdrive ") || !strings.Contains(v, "backup: Animes ") || !strings.Contains(v, "‹ rclone's own ›") {
		t.Fatalf("the window:\n%s", screen(m))
	}

	// What is wrong is told before anybody signs in.
	n := &m.newRemote
	n.in[nrName].SetValue("gd")
	if keys(m, "enter"); !strings.Contains(flat(m), "rclone already has a remote called gd") || n.login != nil {
		t.Errorf("took a name that is taken:\n%s", screen(m))
	}
	n.in[nrName].SetValue("second")
	keys(m, "down", "down", "left", "down") // to the file of the client
	if keys(m, "enter"); n.focus != nrFile || !strings.Contains(flat(m), "say where client_secret.json is") {
		t.Errorf("without a client, in row %d:\n%s", n.focus, screen(m))
	}
	n.in[nrFile].SetValue(googleFile)
	r := takes[msgNewRemoteLogin](t, m, begin("enter"))
	if v := flat(m); len(opened) != 1 || opened[0] != n.login.URL || !strings.Contains(v, "Waiting for the browser") || !strings.Contains(strings.ReplaceAll(v, " ", ""), opened[0][:60]) {
		t.Fatalf("opened %q:\n%s", opened, screen(m))
	}
	if keys(m, "c"); copied.Len() == 0 || n.in[nrPaste].Focused() {
		t.Error("c copied nothing")
	}
	google.Allow(opened[0], true)
	r = takes[msgNewRemoteToken](t, m, r)
	r = takes[msgNewRemoteMade](t, m, r)
	want := []string{"gd:Animes", "second:Animes"}
	s, err := config.Load()
	if err != nil || !slices.Equal(s.Remotes(), want) || s.GoogleClientID != googleID || s.GoogleClientSecret != "GOCSPX-x" {
		t.Fatalf("saved %q, client %s, %v", s.Remotes(), s.GoogleClientID, err)
	}
	if m.modal != ModalRemotes || m.remotes.cur != 1 || !slices.Equal(archive.BackupRemotes(), want) {
		t.Errorf("then row %d of modal %d, with %q in use", m.remotes.cur, m.modal, archive.BackupRemotes())
	}
	takes[msgNewRemoteDoubts](t, m, r)
	if !strings.Contains(flat(m), "second seems to be on the same account as gd:Animes") {
		t.Errorf("both are on one account:\n%s", screen(m))
	}

	// The next one has its client by itself. Its browser is on another device.
	takes[msgNewRemoteKnown](t, m, begin("n"))
	if v := flat(m); !strings.Contains(v, "‹ yours ›") || !strings.Contains(v, "123456-abcdefghij ") {
		t.Errorf("the client isn't there:\n%s", screen(m))
	}
	r = takes[msgNewRemoteLogin](t, m, begin("enter"))
	ended := google.Allow(n.login.URL, false)
	paste := func(text string) *cmdRunner {
		t.Helper()
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text), Paste: true})
		return begin("enter")
	}
	takes[msgNewRemotePasted](t, m, paste("https://accounts.google.com/"))
	if !strings.Contains(flat(m), "that isn't the address where the browser ended") || n.login == nil || n.in[nrPaste].Value() != "" {
		t.Errorf("another address:\n%s", screen(m))
	}
	takes[msgNewRemotePasted](t, m, paste(ended))
	r = takes[msgNewRemoteToken](t, m, r)
	takes[msgNewRemoteMade](t, m, r)
	if s, err = config.Load(); err != nil || !slices.Equal(s.Remotes(), append(want, "gdrive:Animes")) {
		t.Errorf("saved %q, %v", s.Remotes(), err)
	}

	// One that the backup is on already, by the settings of another device, gets
	// its access here.
	m.settings.ExtraRemotes = append(m.settings.ExtraRemotes, "far:Animes", "farther:Other/Animes")
	r = runCmd(m.openRemotes())
	takes[msgRemoteRoom](t, m, r)
	if v := flat(m); strings.Count(v, "rclone doesn't know it on this device") != 2 {
		t.Errorf("which are missing:\n%s", screen(m))
	}
	before := m.settings.Remotes()
	takes[msgNewRemoteKnown](t, m, begin("down", "down", "down", "down", "n"))
	if v := flat(m); !strings.Contains(v, "Name in rclone: farther ") || !strings.Contains(v, "backup: Other/Animes ") {
		t.Fatalf("not the one in focus:\n%s", screen(m))
	}
	r = takes[msgNewRemoteLogin](t, m, begin("enter"))
	google.Allow(n.login.URL, true)
	r = takes[msgNewRemoteToken](t, m, r)
	r = takes[msgNewRemoteMade](t, m, r)
	if !slices.Equal(m.settings.Remotes(), before) || m.remotes.cur != 4 || !strings.Contains(m.statusMsg, "farther:Other/Animes works on this device now") {
		t.Errorf("the backup is on %q, row %d, %q", m.settings.Remotes(), m.remotes.cur, m.statusMsg)
	}
	takes[msgNewRemoteDoubts](t, m, r)
	if len(m.remotes.doubts) != 1 || strings.Contains(m.remotes.doubts["farther:Other/Animes"], "as farther") {
		t.Errorf("doubts: %q", m.remotes.doubts)
	}
	takes[msgNewRemoteKnown](t, m, begin("up", "up", "n"))
	if v := flat(m); !strings.Contains(v, "Name in rclone: far ") {
		t.Errorf("the other that is missing isn't suggested:\n%s", screen(m))
	}
	keys(m, "esc")

	// One that is given up leaves nothing, and the next can begin.
	for range 2 {
		takes[msgNewRemoteKnown](t, m, begin("n"))
		r = takes[msgNewRemoteLogin](t, m, begin("enter"))
		login := n.login
		if keys(m, "esc"); m.modal != ModalRemotes || n.login != nil {
			t.Fatal("still there")
		}
		if _, err := login.Token(); err == nil {
			t.Error("it goes on")
		}
		takes[msgNewRemoteToken](t, m, r)
	}
	if remotes, err := (gdrive.Rclone{Flags: flags}).Remotes(t.Context()); err != nil || len(remotes) != 5 || n.err != "" {
		t.Errorf("rclone knows %+v, %v, %q", remotes, err, n.err)
	}
}

// client_secret.json can be given beforehand too, among the settings.
func TestGoogleClientAmongTheSettings(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	file := filepath.Join(t.TempDir(), "client_secret_1.json")
	if err := os.WriteFile(file, []byte(googleFile), 0o600); err != nil {
		t.Fatal(err)
	}
	value := func() string {
		rows := m.configRows()
		return rows[slices.IndexFunc(rows, func(r cfgRow) bool { return r.key == "google_client" })].value
	}
	for _, step := range []struct{ typed, id, shown string }{
		{"/nowhere", "", "(none)"}, {file, googleID, "123456-abcdef…"}, {"/nowhere", googleID, "123456-abcdef…"}, {"", "", "(none)"},
	} {
		m.editSetting("google_client")
		if m.modal != ModalEditSetting || m.editSettingIn.Value() != "" {
			t.Fatal("it isn't asked for")
		}
		m.editSettingIn.SetValue(step.typed)
		keys(m, "enter")
		m.modal = ModalNone
		s, err := config.Load()
		if err != nil || s.GoogleClientID != step.id || (s.GoogleClientSecret == "") != (step.id == "") || value() != step.shown {
			t.Errorf("%q: saved %q, shown %q, %v", step.typed, s.GoogleClientID, value(), err)
		}
	}
}

// newDriveScreen has the window as it is once it looked.
func newDriveScreen(m *Model) {
	m.openNewRemote("")
	m.Update(msgNewRemoteKnown{seq: m.newRemote.seq, known: []gdrive.Remote{{Name: "gdrive", Type: "drive"}}, clients: []gdrive.Known{
		{Client: gdrive.Client{ID: "123456789012-abcdefghijklmnop.apps.googleusercontent.com", Secret: "x"}, Remote: "gdrive-second-account"},
		{Client: gdrive.Client{ID: googleID, Secret: "x"}, File: "/x/client_secret.json"},
	}})
}

func signInScreen(m *Model) {
	newDriveScreen(m)
	m.newRemote.login = &gdrive.Login{URL: "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=123456789012-abcdefghijklmnop.apps.googleusercontent.com&prompt=select_account+consent&redirect_uri=http%3A%2F%2F127.0.0.1%3A53682%2F&response_type=code&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fdrive&state=vs3CY56nfYyg3mMGqGY11w"}
}
