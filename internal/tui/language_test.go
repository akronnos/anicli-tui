package tui

import (
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// Another language is picked in the settings, and all that is on the screen is
// in it at once, what goes on included.
func TestLanguageIsPickedInTheSettings(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv(i18n.EnvVar, "")
	i18n.Use("")
	t.Cleanup(func() { i18n.Set(i18n.English) })
	m := muxTestModel(t, 42, 60)
	tr := transfer.NewTracker("", nil)
	tr.SetStage(transfer.StageStreaming, "")
	m.jobs = append(m.jobs, &TransferJob{ID: 1, Label: "↑ Show", Tracker: tr})
	m.tab = TabSettings
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "language" })
	tabs := func() (out string) {
		at := m.tab
		defer func() { m.tab = at }()
		for m.tab = TabBrowser; m.tab <= TabSettings; m.tab++ {
			out += screen(m)
		}
		return out
	}
	has := func(want ...string) {
		t.Helper()
		view := strings.Join(strings.Fields(tabs()), " ")
		for _, text := range want {
			if !strings.Contains(view, text) {
				t.Errorf("no %q in:\n%s", text, view)
			}
		}
	}
	saved := func(want string) {
		t.Helper()
		if s, err := config.Load(); err != nil || s.Language != want || m.settings.Language != want || i18n.Lang() != want {
			t.Errorf("saved %q, now %q, speaks %q, not %q (%v)", s.Language, m.settings.Language, i18n.Lang(), want, err)
		}
	}

	m.writeExamples() // the search tab begins with another one
	m.statusMsg = ""
	english := tabs()
	has("Language ▌ English", "The language of all that aniCLI shows")
	m.handleSettingsKey("enter")
	saved(i18n.Portuguese)
	has("Idioma: Português", "Idioma ▌ Português", "O idioma de tudo o que o aniCLI mostra")
	if got := m.gSearchInput.Placeholder; got != "Ex.: re:zero, 86, frieren..." {
		t.Errorf("the search field shows %q", got)
	}
	m.handleSettingsKey("enter")
	saved(i18n.English)
	has("Language: English")
	if m.statusMsg = ""; tabs() != english {
		now, was := strings.Split(tabs(), "\n"), strings.Split(english, "\n")
		for i := range min(len(now), len(was)) {
			if now[i] != was[i] && !strings.Contains(was[i], "Time ") { // the transfer goes on
				t.Errorf("line %d isn't as it was: %q, was %q", i, now[i], was[i])
			}
		}
	}

	// The variable wins.
	t.Setenv(i18n.EnvVar, "en")
	m.handleSettingsKey("enter")
	if i18n.Lang() != i18n.English || !strings.Contains(m.statusMsg, i18n.EnvVar) {
		t.Errorf("speaks %q and says %q", i18n.Lang(), m.statusMsg)
	}
}
