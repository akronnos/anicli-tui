package tui

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
)

// A merge that would make a new container is told in which the anime is, and c has
// it take the place of the old episodes there, with nothing made up.
func TestMuxReviewOffersWhereTheAnimeIs(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	videos, subs := muxFixture(t)
	inEveryLanguage(t, func(t *testing.T) {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		seasonstest.Serve(t, &seasons.APIURL)
		m := muxTestModel(t, 42, 37)
		m.settings.DefaultRemote, m.settings.DefaultPassword = t.TempDir(), "pw"
		archive.SetBackupRemotes(m.settings.Remotes())
		t.Cleanup(func() { archive.SetBackupRemotes(nil) })
		m.mux.stream = true
		id, eps := int64(52991), int64(28)
		m.catAll = []catalog.Entry{{ID: 1, MALID: id, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren", Episodes: &eps}}

		old := filepath.Join(t.TempDir(), "Frieren", "[Old] Frieren (BD 720p)")
		if err := errors.Join(os.MkdirAll(old, 0o755), os.WriteFile(filepath.Join(old, "[Old] Frieren - 01 (BD 720p).mkv"), make([]byte, 3<<10), 0o600)); err != nil {
			t.Fatal(err)
		}
		plan, err := transfer.BuildLocalPlan([]string{filepath.Dir(old)})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(m.settings.DefaultRemote, "Letra F")
		made, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: dir, ContainerName: "SnF[720p]", Password: "pw"}, archive.IfExistsAdd)
		if err != nil {
			t.Fatal(err)
		}
		m.backup.inv = &backup.Inventory{Containers: []backup.Container{{Target: made.RemoteTarget, Name: "SnF[720p].tar.enc", Read: true,
			Files: []backup.File{{Path: "Frieren/[Old] Frieren (BD 720p)/[Old] Frieren - 01 (BD 720p).mkv", Size: 3 << 10}}}}}

		m.openMux(ModalNone, nil, false)
		m.addMuxSource(muxVideo, []string{"local:" + videos})
		m.addMuxSource(muxSubs, []string{"local:" + subs})
		checked(t, m, m.checkMux())
		if m.mux.phase != muxReview {
			t.Fatalf("no pairs to review: %s", m.mux.err)
		}
		rows := len(m.mux.review.rows)
		says := func(what string, there bool, english, portuguese string) {
			t.Helper()
			want := english
			if !inEnglish() {
				want = portuguese
			}
			if v := flat(m); strings.Contains(v, want) != there {
				t.Errorf("%s: %q is there or not as it shouldn't:\n%s", what, want, screen(m))
			}
		}
		offer := func(there bool, what string) {
			t.Helper()
			says(what, there, "SnF[720p].tar.enc. There the new episodes take the place of the old ones", "SnF[720p].tar.enc. Lá os episódios novos tomam o lugar dos antigos")
			says(what, there, "c Send there", "c Enviar para lá")
			says(what, !there, "c Back to a new container", "c Voltar a um contêiner novo")
			says(what, !there, "↻ In place of 1 older version (3.0 KiB)", "↻ No lugar de 1 versão antiga (3.0 KiB)")
		}
		keys(m, "down", " ", "g", "end")
		offer(true, "a new one")
		for _, size := range [][2]int{{42, 37}, {42, 21}, {36, 14}, {120, 35}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			for i := range m.mux.review.rows {
				m.mux.cur = i
				assertFits(t, m.View(), size[0], size[1], "review with an offer")
				if cut := cutTexts(t, screen(m)); size[0] < 50 && len(cut) > 0 {
					t.Errorf("at %v it cuts %q", size, cut)
				}
			}
		}
		m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
		m.mux.cur = 1

		// Stopped, it stays as it was.
		cmd := keys(m, homeLetter)
		if m.mux.phase != muxChecking || cmd == nil {
			t.Fatalf("it doesn't look there:\n%s", screen(m))
		}
		keys(m, "x")
		checked(t, m, cmd)
		if m.mux.phase != muxReview || m.mux.in[mfContainer].Value() != "" || m.mux.req.upload.ContainerName != "" || !m.mux.review.rows[1].off {
			t.Errorf("stopped, it goes to %q, %+v", m.mux.in[mfContainer].Value(), m.mux.review.rows[1])
		}
		offer(true, "stopped")

		checked(t, m, keys(m, homeLetter))
		if r := m.mux.review.rows; len(r) != rows || r[0].off || !r[1].off || m.mux.cur != 1 {
			t.Errorf("the marks changed: %+v, at %d", r, m.mux.cur)
		}
		offer(false, "sent there")
		checked(t, m, keys(m, homeLetter))
		offer(true, "back")
		checked(t, m, keys(m, homeLetter))

		m.mux.put = "Typed" // as if → had put it into the box before
		keys(m, "enter")
		if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || len(snap.Warnings) > 0 {
			t.Fatalf("job = %+v", snap)
		}
		idx, err := archive.Peek(t.Context(), made.RemoteTarget, archive.PeekOptions{Password: "pw"})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range idx.Entries {
			if strings.Contains(e.Path, "[Old]") && !e.IsDir {
				t.Errorf("%s is still there", e.Path)
			}
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 3 { // it, what was sent, and what was taken out
			t.Errorf("the remote has %q", files)
		}

		// The next merge starts without it.
		m.openMux(ModalNone, nil, false)
		if v := m.mux.in[mfContainer].Value(); v != "" || m.mux.put != "" {
			t.Errorf("the next one goes to %q, and %q counts as automatic", v, m.mux.put)
		}
	})
}
