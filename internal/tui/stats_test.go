package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

// statsModel has a list, a backup that was read, and days of transfers and of
// episodes, on this device and another.
func statsModel(t *testing.T, w, h int) *Model {
	t.Helper()
	m := backupModel(t, w, h)
	kept := make(map[string]any)
	for _, c := range testBackup() {
		if c.Read {
			kept[c.Target] = map[string]any{"name": c.Name, "size": c.Size, "files": c.Files, "sign": fmt.Sprintf("%s|%d|%d|", c.Target, time.Now().AddDate(0, 0, -3).Unix(), c.Size)}
		}
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range m.malRaw {
		n := &m.malRaw[i]
		n.Node.EpisodeSeconds, n.Node.Mean = 1500, 8.2
		n.Node.Genres, n.Node.Studios = []mal.Tag{{Name: "Drama"}, {Name: "Suspense"}}, []mal.Tag{{Name: "White Fox"}}
		if n.ListStatus.Status == mal.StatusCompleted {
			n.ListStatus.NumEpisodesWatched = n.Node.NumEpisodes
		}
	}
	m.rematchMAL()
	days := make(map[string]any)
	for i := range 6 {
		days[time.Now().AddDate(0, 0, -i-1).Format(time.DateOnly)] = map[string]any{
			"pc": map[string]any{"in": map[string]any{"b": 3 << 30, "timed": 3 << 30, "ms": 200000, "top": 40 << 20}, "out": map[string]any{"b": 1 << 30}, "done": 2, "eps": 3, "seen": 4300000},
		}
	}
	m.tally = tally.Open()
	if raw, err = json.Marshal(map[string]any{"days": days}); err == nil {
		err = m.tally.Import(raw)
	}
	if err != nil {
		t.Fatal(err)
	}
	m.watch = watch.Open()
	m.watch.Put(watch.Episode{Anime: "Steins;Gate", Rel: "Steins;Gate - 01.mkv", Number: "1", Watched: true, WatchedAt: time.Now(), At: time.Now(), Seen: 1440, Duration: 1440})
	if err := m.watch.Flush(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStatsWindow(t *testing.T) {
	m := statsModel(t, 42, 37)
	cmd := keys(m, "H")
	wantOnScreen(t, m, "Statistics", "Counting…")
	follow(m, cmd)
	wantOnScreen(t, m, "› Summary · List · Tastes · Watched Backup · Transf.",
		"Your list on MyAnimeList 6 88 37 h anime episodes 1.5 days", "Mean score 8.8. Most watched: Drama and Suspense.",
		"Watched with aniCLI 1 7 h 34 min 7 days episode watching in a row",
		"Backup 3 37 80.0 GiB containers videos taken", "Of the 5 anime that you completed, 1 is whole in it.")
	for _, want := range [][]string{
		{"Summary · › List", "Status Completed ━", "Your scores 10 ━", "Left to watch"},
		{"List · › Tastes", "The genres you watch most Drama ━", "With at least 5 scores."},
		{"Tastes · › Watched", "Hours a day", "Up to: ░ 1 h ▒ 2 h ▓ 4 h █ more"},
		{"› Backup", "Of what you completed Whole in it ━"},
		{"Backup · › Transf.", "18.0 GiB 6.0 GiB 12 downloaded sent finished", "Downloaded, by day"},
		{"› Summary"}, // round it goes
	} {
		keys(m, "right")
		wantOnScreen(t, m, want...)
	}
	keys(m, "left", "left")
	wantOnScreen(t, m, "› Backup")

	// It scrolls, no further than there is.
	top := screen(m)
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m.View()
	if m.modalScroll != 1 {
		t.Errorf("the wheel scrolls to %d", m.modalScroll)
	}
	keys(m, "G")
	wantOnScreen(t, m, "› Backup", "Read on")
	end := m.modalScroll
	if keys(m, "pgdown", "down"); !strings.Contains(flat(m), "Read on") || m.modalScroll != end {
		t.Errorf("after the end, line %d and not %d", m.modalScroll, end)
	}
	keys(m, "pgup")
	if m.View(); m.modalScroll >= end-10 {
		t.Errorf("a page up goes from %d to %d", end, m.modalScroll)
	}
	if keys(m, "g", "up"); screen(m) != top {
		t.Errorf("back at the top:\n%s", screen(m))
	}
	keys(m, "G", "right")
	if m.modalScroll != 0 {
		t.Error("a page begins where the one before was")
	}

	if keys(m, "esc"); m.modal != ModalNone {
		t.Error("esc doesn't close it")
	}
	keys(m, "H")
	wantOnScreen(t, m, "› Summary", "88") // what was there, while it counts again
	keys(m, "H")
	if m.modal != ModalNone {
		t.Error("H doesn't close it")
	}
}

// What changes while the window is open shows, but not at every moment.
func TestStatsFollowWhatChanges(t *testing.T) {
	m := statsModel(t, 42, 37)
	tr := transfer.NewTracker("", nil)
	tr.CountAs(transfer.WayReceived)
	tr.AddBytes(2 << 30)
	job := &TransferJob{Label: "Download", Kind: "download", Tracker: tr, Running: true}
	m.jobs = append(m.jobs, job, &TransferJob{Kind: jobKindPlay, Tracker: tr, Running: true}, &TransferJob{Kind: "upload", Tracker: tr, Done: true})
	follow(m, keys(m, "H"))
	keys(m, "left")
	wantOnScreen(t, m, "› Transf.", "20.0 GiB 6.0 GiB 12 downloaded") // with what goes on, once
	counts := func(after time.Duration) bool {
		m.Update(msgTick{t: m.stats.at.Add(after), gen: m.tickGen})
		return m.stats.busy
	}
	if m.stats.stale = false; counts(30 * time.Second) {
		t.Error("counts again with nothing new")
	}
	tr.AddBytes(1 << 30)
	if !counts(61 * time.Second) {
		t.Error("doesn't follow the transfer")
	}
	m.stats.busy, job.Running = false, false
	if counts(10 * time.Minute) {
		t.Error("follows a transfer that ended")
	}
	m.malRaw = m.malRaw[:2]
	m.rematchMAL()
	if counts(time.Second) {
		t.Error("counts without rest")
	}
	if !counts(3 * time.Second) {
		t.Fatal("doesn't see that the list changed")
	}
	m.rematchMAL() // once more, while it counts
	if !m.stats.stale {
		t.Error("misses what changed while it counted")
	}
	if m.stats.stale = false; m.openStats() != nil || !m.stats.stale {
		t.Error("counts twice at the same time, or not again after that")
	}
	m.stats.busy = false
	follow(m, m.cmdStats())
	keys(m, "left")
	keys(m, "right")
	wantOnScreen(t, m, "› Summary", "2 41 17 h anime")
	keys(m, "esc")
	m.stats.stale = true
	if counts(time.Hour) {
		t.Error("counts with the window closed")
	}

	keys(m, "H")
	if follow(m, keys(m, "D")); m.modal != ModalBackup {
		t.Error("D doesn't open the backup")
	}
}

func TestStatsWithNothing(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_DATA_DIR"), "stats.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	follow(m, keys(m, "H"))
	wantOnScreen(t, m, "› Summary", glyphErr, "Your MyAnimeList list is missing")
	keys(m, "right", "right", "right")
	wantOnScreen(t, m, "› Watched", "Nothing was watched with aniCLI yet.")
	keys(m, "right")
	wantOnScreen(t, m, "The backup wasn't read yet.")
}

func TestStatsOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, dim := range [][2]int{{42, 60}, {36, 64}, {42, 37}, {42, 21}, {44, 24}, {100, 40}} {
			m := statsModel(t, dim[0], dim[1])
			follow(m, keys(m, "H"))
			for i, p := range m.stats.pages {
				at := fmt.Sprintf("%s at %dx%d", p.Name, dim[0], dim[1])
				if m.stats.cur != i {
					t.Fatalf("%s: page %d", at, m.stats.cur)
				}
				assertTaps(t, m, at)
				for range 40 {
					assertFits(t, m.View(), dim[0], dim[1], at)
					if cut := cutTexts(t, screen(m)); dim[0] < 50 && len(cut) > 0 { // wider, the page behind shows
						t.Errorf("%s is cut: %q\n%s", at, cut, screen(m))
					}
					if !strings.Contains(flat(m), p.Name) {
						t.Errorf("%s doesn't say so:\n%s", at, screen(m))
					}
					if one := strings.Contains(flat(m), "‹ "+p.Name+" ›"); one != (dim[1] < 30) { // short ones have no room for all the names
						t.Errorf("%s names the page alone: %v\n%s", at, one, screen(m))
					}
					was := m.modalScroll
					if keys(m, "pgdown"); m.View() != "" && m.modalScroll == was {
						break
					}
				}
				keys(m, "right")
			}
		}
	})
}
