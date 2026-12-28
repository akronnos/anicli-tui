package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/mux"
	"anicli-tui/internal/transfer"
)

// matchModel is on the matches of a folder of which two episodes match by their
// names, and four don't. It tells how often the sources were opened.
func matchModel(t *testing.T, w, h int) (m *Model, prepared *int) {
	t.Helper()
	videos, subs := muxFixture(t)
	copyTo := func(from, to string) {
		data, err := os.ReadFile(from)
		if err == nil {
			err = os.WriteFile(to, data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"04", "05"} {
		copyTo(filepath.Join(videos, "Frieren - 01.mkv"), filepath.Join(videos, "Frieren - "+n+".mkv"))
	}
	for _, n := range []string{"13", "14", "15"} { // counted from another season
		copyTo(filepath.Join(subs, "Frieren - 01.por.srt"), filepath.Join(subs, "Frieren - "+n+".por.srt"))
	}
	copyTo(filepath.Join(videos, "Frieren - 01.mkv"), filepath.Join(videos, "Frieren Mini.mkv"))
	copyTo(filepath.Join(subs, "Frieren - 01.por.srt"), filepath.Join(subs, "Recap.por.srt"))
	m = muxTestModel(t, w, h)
	prepared = new(int)
	m.muxPrepare = func(ctx context.Context, opts mux.Options) (*mux.Plan, error) {
		*prepared++
		return mux.Prepare(ctx, opts)
	}
	m.openMux(ModalNone, nil, false)
	m.addMuxSource(muxVideo, []string{"local:" + videos})
	m.addMuxSource(muxSubs, []string{"local:" + subs})
	checked(t, m, m.checkMux())
	return m, prepared
}

// rowsOf renders the rows of the matches: what goes with each, or what is left.
func rowsOf(m *Model) []string {
	var out []string
	for _, r := range m.mux.review.rows {
		s := filepath.Base(r.file)
		switch {
		case r.job == nil:
			s = "- " + s
		case len(r.from) > 1:
			s += " > " + strings.TrimPrefix(r.from[1], "subtitles: ")
		}
		if r.unread {
			s += " ?"
		}
		if r.off {
			s += " off"
		}
		out = append(out, s)
	}
	return out
}

func wantRows(t *testing.T, m *Model, want ...string) {
	t.Helper()
	if got := rowsOf(m); !slices.Equal(got[:min(len(got), len(want))], want) {
		t.Fatalf("rows\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestMuxMatchesByHand(t *testing.T) {
	m, prepared := matchModel(t, 42, 37)
	first, second := "Frieren - 01.mkv > Frieren - 01.por.srt", "Frieren - 02.mkv > Frieren - 02.por.srt"
	wantRows(t, m, first, second, "- Frieren - 03.mkv", "- Frieren - 04.mkv", "- Frieren - 05.mkv", "- Frieren Mini.mkv", "- Frieren - 13.por.srt")
	keys(m, " ") // the first episode stays out, whatever is matched next
	keys(m, "down", "down")
	wantOnScreen(t, m, "no subtitle for E03", "m matches it by hand", "↵ Merge · m Match")

	// The list begins with what is closest by its name.
	keys(m, "m")
	wantOnScreen(t, m, "Match E03 by hand", "E03 · Frieren - 03.mkv", "Which file goes with this episode?", "Subtitles ○ E01 · Frieren - 01.por.srt ○ E02 · Frieren - 02.por.srt goes with E02 now", "○ Recap.por.srt")
	keys(m, "down")
	wantOnScreen(t, m, "○ E13 · Frieren - 13.por.srt a: this one and 2 more like it", "a And 2 more")
	keys(m, "a")
	wantRows(t, m, first+" off", second, "Frieren - 03.mkv > Frieren - 13.por.srt ?", "Frieren - 04.mkv > Frieren - 14.por.srt ?", "Frieren - 05.mkv > Frieren - 15.por.srt ?", "- Frieren Mini.mkv", "- Recap.por.srt")

	// It goes on with the next one without a match.
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren Mini.mkv" || m.mux.match != nil {
		t.Fatalf("on %q", r.file)
	}
	wantOnScreen(t, m, "4 of 5 episodes", "? 3 matched by hand: Enter checks them", "? E03 · Frieren - 03.mkv", "↵ Check · m Match")
	keys(m, " ", "end", "enter") // Space opens it too
	wantRows(t, m, first+" off", second, "Frieren - 03.mkv > Frieren - 13.por.srt ?", "Frieren - 04.mkv > Frieren - 14.por.srt ?", "Frieren - 05.mkv > Frieren - 15.por.srt ?", "Frieren Mini.mkv > Recap.por.srt ?")
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren Mini.mkv" {
		t.Fatalf("on %q", r.file)
	}
	wantOnScreen(t, m, "matched by hand, still to be checked")

	// x takes it back.
	keys(m, "m", "x")
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren Mini.mkv" || r.job != nil {
		t.Fatalf("on %+v", r)
	}
	keys(m, "m", "end", "enter")

	// Enter checks them, only them, and stopping that keeps them.
	cmd := keys(m, "enter")
	if m.mux.phase != muxChecking || cmd == nil {
		t.Fatalf("phase %d", m.mux.phase)
	}
	keys(m, "x")
	checked(t, m, cmd)
	if m.mux.phase != muxReview || m.mux.review.unread() != 4 || m.mux.hold == nil {
		t.Fatalf("stopped: phase %d, %q", m.mux.phase, rowsOf(m))
	}
	cmd = keys(m, "enter")
	keys(m, "esc") // meanwhile, something else
	checked(t, m, cmd)
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "Merge checked (5 episodes)") {
		t.Fatalf("%q", m.statusMsg)
	}
	keys(m, "M")
	wantRows(t, m, first+" off", second, "Frieren - 03.mkv > Frieren - 13.por.srt", "Frieren - 04.mkv > Frieren - 14.por.srt", "Frieren - 05.mkv > Frieren - 15.por.srt", "Frieren Mini.mkv > Recap.por.srt")
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren - 03.mkv" || *prepared != 1 {
		t.Fatalf("on %q, opened %d times", r.file, *prepared)
	}
	wantOnScreen(t, m, "= video H.264 36p", "por SRT matched by hand", "↵ Merge")

	// The same sources again, from the start: the matches are remembered.
	keys(m, "esc", "esc")
	keys(m, "M")
	checked(t, m, m.checkMux())
	if *prepared != 2 {
		t.Fatalf("opened %d times", *prepared)
	}
	wantRows(t, m, first, second, "Frieren - 03.mkv > Frieren - 13.por.srt", "Frieren - 04.mkv > Frieren - 14.por.srt", "Frieren - 05.mkv > Frieren - 15.por.srt", "Frieren Mini.mkv > Recap.por.srt")

	dest := t.TempDir()
	keys(m, "esc")
	m.mux.in[mfDest].SetValue(dest)
	checked(t, m, m.checkMux())
	keys(m, "enter")
	if len(m.jobs) != 1 {
		t.Fatalf("not started: %q", m.statusMsg)
	}
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || snap.DoneFiles != 6 {
		t.Fatalf("job = %+v", snap)
	}
	if _, err := os.Stat(filepath.Join(dest, "Frieren", "Frieren Mini.mkv")); err != nil {
		t.Error(err)
	}
}

// A file that was left out is given its video, and one that was matched another
// file.
func TestMuxMatchesAFileByHand(t *testing.T) {
	m, _ := matchModel(t, 42, 21)
	at := func(name string) {
		t.Helper()
		m.mux.cur = slices.IndexFunc(m.mux.review.rows, func(r muxRow) bool { return r.file == name })
		if m.mux.cur < 0 {
			t.Fatalf("no %q in %q", name, rowsOf(m))
		}
	}
	at("Frieren Mini.mkv") // the last video: what is left is only files
	keys(m, "m", "end", "enter")
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren Mini.mkv" || r.job == nil {
		t.Fatalf("on %q", r.file)
	}
	keys(m, "m", "x")
	at("Recap.por.srt")
	keys(m, "m")
	wantOnScreen(t, m, "Match by hand", "Recap.por.srt", "Which episode is this file of?")
	keys(m, "g", "down", "down", "enter")
	if r := m.mux.review.rows[m.mux.cur]; r.file != "Frieren - 03.mkv" || !r.unread || rowsOf(m)[2] != "Frieren - 03.mkv > Recap.por.srt ?" {
		t.Fatalf("on %q, %q", r.file, rowsOf(m))
	}
	at("Frieren - 01.mkv")
	keys(m, "m")
	wantOnScreen(t, m, "● E01 · Frieren - 01.por.srt they go together now")
	keys(m, "down", "down", "enter")
	wantRows(t, m, "Frieren - 01.mkv > Frieren - 13.por.srt ?", "Frieren - 02.mkv > Frieren - 02.por.srt", "Frieren - 03.mkv > Recap.por.srt ?", "- Frieren - 04.mkv")
	if m.mux.cur != 0 {
		t.Errorf("on row %d", m.mux.cur)
	}

	// By touch: the first tap goes to a row, the second one opens it or matches.
	at("Frieren - 05.mkv")
	y := rowOf(t, m, "Frieren - 04.mkv")
	tap(m, 10, y)
	if m.mux.match != nil || m.mux.cur != 3 {
		t.Fatalf("the first tap: on %d", m.mux.cur)
	}
	tap(m, 10, y)
	if m.mux.match == nil {
		t.Fatalf("the second tap doesn't open the list:\n%s", screen(m))
	}
	m.lastTap, m.lastClickRow = lastTap{}, -1 // some time later
	y = rowOf(t, m, "Frieren - 15.por.srt")
	tap(m, 10, y)
	if l := m.mux.match; l == nil || !strings.HasSuffix(l.list[l.cur].Name, "15.por.srt") || len(l.alike) != 0 {
		t.Fatalf("the first tap: %+v", l)
	}
	keys(m, "up")
	if l := m.mux.match; len(l.alike) != 1 { // 05 with 15; 03 with 13 is so by now
		t.Fatalf("%d like it", len(l.alike))
	}
	keys(m, "down")
	screen(m)
	tap(m, 10, y)
	tap(m, 10, y)
	if m.mux.match != nil || rowsOf(m)[3] != "Frieren - 04.mkv > Frieren - 15.por.srt ?" {
		t.Fatalf("the second tap: %q", rowsOf(m))
	}

	// Nothing that can be merged: Enter opens the list instead.
	keys(m, "a")
	at("Frieren - 05.mkv")
	if keys(m, "enter"); m.mux.match == nil {
		t.Fatal("Enter does nothing")
	}
	keys(m, "esc")
	if m.mux.match != nil || m.mux.phase != muxReview {
		t.Fatal("Esc leaves more than the list")
	}
	for _, size := range [][2]int{{36, 14}, {42, 21}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for i := range m.mux.review.rows {
			m.mux.cur = i
			assertFits(t, m.View(), size[0], size[1], "matches")
			keys(m, "m")
			for range m.mux.match.list {
				assertFits(t, m.View(), size[0], size[1], "match by hand")
				if !strings.Contains(screen(m), "┃ ") {
					t.Fatalf("out of view at %v:\n%s", size, screen(m))
				}
				keys(m, "down")
			}
			keys(m, "esc")
		}
	}
}
