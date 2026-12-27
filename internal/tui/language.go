package tui

import (
	"os"

	"github.com/charmbracelet/bubbles/textinput"

	"anicli-tui/internal/i18n"
)

// examples are what the text fields that are there from the beginning show
// while they are empty. Windows with fields of their own, or that say something
// else in these, write that as they open.
func (m *Model) examples() map[*textinput.Model]i18n.Text {
	mux := m.mux.in
	return map[*textinput.Model]i18n.Text{
		&m.loginInput:        "Paste the URL (localhost:3000/auth/callback?code=...) or code",
		&m.filterInput:       "Filter...",
		&m.gSearchInput:      m.searchExample(),
		&m.streamContainerIn: "automatic (name_of_the_anime)",
		&m.streamPassIn:      "(empty = env/default)",
		&m.saveListIn:        "name-of-the-list",
		&m.skipAddIn:         "E.g. av1, av2, h266, prores",
		&m.paletteIn:         "Type a command (e.g. download, nyaa, sync)",
		&m.localAddIn:        "E.g. ~/Videos/Re-Zero or /path/ep.mkv",
		&m.compare.in:        "name of the anime",

		&m.selAddIn:    "E.g. Animes/..., local:~/... or magnet:?",
		&m.selDestIn:   "E.g. Anime/[Release]/Extras (empty = default)",
		&m.selLayoutIn: "E.g. Season 1 or Anime/Extras",

		&m.malClientIDIn: "Paste the MAL Client ID",
		&m.malSecretIn:   "(optional — leave it empty for App Type 'other')",
		&m.malCodeIn:     "Return URL (http://localhost:3001/mal/callback?code=...) or code",

		&m.peekPassIn:    "Password of the .tar.enc",
		&m.peekFilterIn:  "Filter files (e.g. Season 2, ep01, .srt)...",
		&m.restoreDestIn: "Destination directory",
		&m.restorePassIn: "(empty = the password in use/default)",

		&m.dlDestIn:     "Local destination directory",
		&m.dlPassIn:     "(empty = session/env/default)",
		&m.importSrcIn:  "~/Downloads/list.txt",
		&m.importNameIn: "(empty = the file's name)",
		&m.exportDestIn: "~/Downloads/list.txt",
		&m.syncRemoteIn: "gdrive:AnitsuSync (empty = Remote/.anicli)",
		&m.syncPassIn:   "(empty = ENV/default)",

		&m.mux.typeIn:        "nyaa:123, tosho:456, ~/folder…",
		&m.mux.nameIn:        "name",
		mux[mfAudioLang]:     "all (por,jpn)",
		mux[mfAudioKeepLang]: "all (jpn)",
		mux[mfAudioDefault]:  "automatic (jpn)",
		mux[mfSubsKeepLang]:  "all (por)",
		mux[mfSubsDefault]:   "automatic (por)",
		mux[mfSubsLang]:      "all (por,eng)",
		mux[mfDest]:          "Destination folder",
		mux[mfTag]:           "(no tag)",
		mux[mfContainer]:     "(automatic: the anime's name)",
	}
}

// searchExample is what the field of the Search tab shows, by where it searches.
func (m *Model) searchExample() i18n.Text {
	switch m.searchSource {
	case searchNyaa:
		return "Search Nyaa or paste a magnet:/URL..."
	case searchTosho:
		return "Search AnimeTosho (aid:<n>) or paste a link..."
	}
	return "E.g. re:zero, 86, frieren..."
}

func (m *Model) writeExamples() {
	for in, text := range m.examples() {
		in.Placeholder = i18n.T(text)
	}
}

// languageLabel is the language in use, for the settings.
func languageLabel() string {
	if name := i18n.Name(i18n.Lang()); os.Getenv(i18n.EnvVar) == "" {
		return name
	} else {
		return name + " (" + i18n.EnvVar + ")"
	}
}

// nextLanguage has aniCLI speak the next language from now on.
func (m *Model) nextLanguage() {
	was := i18n.Lang()
	m.settings.Language = i18n.Portuguese
	if was == i18n.Portuguese {
		m.settings.Language = i18n.English
	}
	m.saveSettings("")
	if m.statusIsErr {
		return
	}
	if i18n.Lang() == was {
		m.setToast(i18n.F("Saved, but %s says which language to use", i18n.EnvVar), true)
		return
	}
	m.setToast(i18n.F("Language: %s", languageLabel()), false)
}
