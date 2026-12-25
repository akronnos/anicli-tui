package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The Local tab shows what is there now, and the cursor stays on what it is on,
// at the same height of the screen.
func TestLocalTabIsReadAgain(t *testing.T) {
	m := muxTestModel(t, 42, 21)
	dir := m.settings.DownloadDir
	put := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(name string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	there := func(name string) bool {
		return slices.ContainsFunc(m.localVis, func(e localDirEntry) bool { return e.Name == name })
	}
	row := func(name string) int { // where it is on the screen
		return slices.IndexFunc(strings.Split(screen(m), "\n"), func(ln string) bool { return strings.Contains(ln, name) })
	}
	tick := func() { m.Update(msgTick{t: time.Now(), gen: m.tickGen}) }

	for i := range 20 {
		put(fmt.Sprintf("m%02d.mkv", i))
	}
	keys(m, "7")
	for m.localVis[m.localCur].Name != "m12.mkv" {
		keys(m, "down")
	}
	screen(m)
	keys(m, "up", "up")
	const on = "m10.mkv"
	at := row(on)
	check := func(what, name string) {
		t.Helper()
		if !there(name) {
			t.Errorf("%s: %s isn't shown", what, name)
		}
		if got := m.localVis[m.localCur].Name; got != on {
			t.Errorf("%s: the cursor went to %s", what, got)
		}
		if got := row(on); got != at || at < 0 {
			t.Errorf("%s: it moved from row %d to %d", what, at, got)
		}
	}

	put("a1.mkv")
	keys(m, "u")
	check("u", "a1.mkv")
	put("a2.mkv")
	keys(m, "r")
	check("r", "a2.mkv")

	put("a3.mkv")
	keys(m, "8", "7")
	check("back in the tab", "a3.mkv")

	// Not all the time, but once a transfer ended.
	put("a4.mkv")
	if tick(); there("a4.mkv") {
		t.Error("the folder is read at every tick")
	}
	m.jobsFinished.Add(1)
	keys(m, "8")
	if tick(); there("a4.mkv") {
		t.Error("read while another tab is open")
	}
	keys(m, "7")
	put("a5.mkv")
	m.jobsFinished.Add(1)
	tick()
	check("a transfer ended", "a5.mkv")
	put("a6.mkv")
	if tick(); there("a6.mkv") {
		t.Error("read once more for the same transfer")
	}
	remove("a1.mkv")
	keys(m, "u")
	check("another one is gone", "a6.mkv")

	// What the filter leaves out stays out.
	keys(m, "f", "m", "1", "enter", "up")
	before := m.localVis[m.localCur].Name
	put("m1x.mkv", "a7.mkv")
	keys(m, "u")
	if now := m.localVis[m.localCur].Name; !there("m1x.mkv") || there("a7.mkv") || now != before {
		t.Errorf("filtered, it shows %v, and the cursor went from %s to %s", m.localVis, before, now)
	}
	keys(m, "esc", "g")

	// The cursor goes to what took the place of what is gone, or to the last.
	for m.localVis[m.localCur].Name != on {
		keys(m, "down")
	}
	remove(on)
	if keys(m, "u"); m.localVis[m.localCur].Name != "m11.mkv" {
		t.Errorf("instead of what is gone, the cursor is on %s", m.localVis[m.localCur].Name)
	}
	keys(m, "G")
	remove("m19.mkv")
	remove("m18.mkv")
	if keys(m, "u"); m.localVis[m.localCur].Name != "m17.mkv" || row("m17.mkv") < 0 {
		t.Errorf("at the end, the cursor is on %s:\n%s", m.localVis[m.localCur].Name, screen(m))
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	keys(m, "u")
	wantOnScreen(t, m, "no such file or directory", "u atualizar")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keys(m, "u")
	wantOnScreen(t, m, "Diretório vazio.")
	put("novo.mkv")
	keys(m, "u")
	wantOnScreen(t, m, "novo.mkv")
}
