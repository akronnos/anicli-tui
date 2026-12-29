package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
)

// keyBind describes one action reachable from the keyboard. The same table
// drives the context-aware footer, the help screen, the inspector "Actions"
// list and the command palette, so documentation can never drift from the
// handlers again.
type keyBind struct {
	key   string // dispatch key in tea.KeyMsg.String() form ("enter", " ", "ctrl+p", "d")
	disp  string // how the key is shown ("Enter", "Space", "Ctrl+P")
	short string // footer label (≤ 8 cells); empty = not shown in footer
	desc  string // full description (help, palette, inspector)
}

type keySection struct {
	title string
	binds []keyBind
}

func kb(key, disp, short, desc string) keyBind {
	return keyBind{key: key, disp: disp, short: short, desc: desc}
}

var tabNames = [tabCount]i18n.Text{"Browse", "Search", "Catalog", "MAL", "Lists##folder", "Remote", "Local", "Transfers", "Settings"}

// contextBinds returns the actions of the current tab, most important first.
func (m *Model) contextBinds() []keyBind {
	switch m.tab {
	case TabBrowser:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open the folder / mark the file")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark/unmark the item")),
			kb("d", "d", i18n.T("Download"), i18n.T("Download (cover/OST/FFmpeg)")),
			kb("s", "s", "Stream", i18n.T("Encrypted .tar.enc stream")),
			kb("P", "P", i18n.T("Watch"), i18n.T("Watch in the player (mpv/VLC/app) from the episode in focus on")),
			kb("b", "b", "", i18n.T("Mark the episode in focus, or those selected, as watched (again: unmark)")),
			kb("i", "i", "Info", i18n.T("Inspect the video (quality score)")),
			kb("backspace", "Bksp", i18n.T("Back"), i18n.T("Back to the folder above")),
			kb("f", "f", i18n.T("Filter"), i18n.T("Filter this folder")),
			kb("z", "z", i18n.T("Size"), i18n.T("Compute the total size")),
			kb("a", "a", "", i18n.T("Mark all in the folder")),
			kb("c", "c", "", i18n.T("Clear selection")),
			kb("v", "v", "", i18n.T("Get only the covers")),
			kb("w", "w", "", i18n.T("Save the marked ones as a list")),
			kb("o", "o", "", i18n.T("Show/go through the places of the marked ones")),
			kb("m", "m", "", i18n.T("Edit the MyAnimeList entry")),
			kb("r", "r", "", i18n.T("Load the folder again")),
		}
	case TabSearch:
		if m.searchSource == searchTosho {
			return []keyBind{
				kb("enter", "Enter", i18n.T("Files"), i18n.T("Look at the files of the release")),
				kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark/unmark the release")),
				kb("d", "d", i18n.T("Download"), i18n.T("Download the release (torrent)")),
				kb("s", "s", "Stream", i18n.T("Stream the release to .tar.enc")),
				kb("P", "P", i18n.T("Watch"), i18n.T("Watch the release in the player (downloads on demand)")),
				kb("i", "i", i18n.T("Video"), i18n.T("Inspect an episode (codec, tracks, score) without downloading")),
				kb("f", "f", i18n.T("Edit"), i18n.T("Edit the search (aid:<n> filters by AniDB anime)")),
				kb("t", "t", "Anitsu", i18n.T("Back to the Anitsu + Catalog search")),
				kb("K", "K", i18n.T("Order"), i18n.T("Change AnimeTosho's order")),
				kb("a", "a", "Anime", i18n.T("All the releases of this anime (AniDB)")),
				kb("ctrl+s", "Ctrl+S", "", i18n.T("Change the search source (Anitsu, Nyaa, AnimeTosho)")),
				kb("]", "]", "", i18n.T("Next page")),
				kb("[", "[", "", i18n.T("Previous page")),
				kb("z", "z", "", i18n.T("Compute the size")),
				kb("w", "w", "", i18n.T("Save the marked ones as a list")),
				kb("r", "r", "", i18n.T("Search again (without the cache)")),
			}
		}
		if m.searchSource == searchNyaa {
			return []keyBind{
				kb("enter", "Enter", i18n.T("Files"), i18n.T("Look at the files of the torrent")),
				kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark/unmark the torrent")),
				kb("d", "d", i18n.T("Download"), i18n.T("Download the torrent")),
				kb("s", "s", "Stream", i18n.T("Stream the torrent to .tar.enc")),
				kb("P", "P", i18n.T("Watch"), i18n.T("Watch the torrent in the player (downloads on demand)")),
				kb("i", "i", i18n.T("Video"), i18n.T("Inspect an episode (codec, tracks, score) without downloading")),
				kb("f", "f", i18n.T("Edit"), i18n.T("Edit the search")),
				kb("t", "t", "Anitsu", i18n.T("Back to the Anitsu + Catalog search")),
				kb("C", "C", i18n.T("Categ."), i18n.T("Change Nyaa's category")),
				kb("T", "T", i18n.T("Filter##noun"), i18n.T("Change Nyaa's filter (trusted…)")),
				kb("K", "K", i18n.T("Order"), i18n.T("Change Nyaa's order")),
				kb("ctrl+s", "Ctrl+S", "", i18n.T("Change the search source (Anitsu, Nyaa, AnimeTosho)")),
				kb("]", "]", "", i18n.T("Next page")),
				kb("[", "[", "", i18n.T("Previous page")),
				kb("z", "z", "", i18n.T("Compute the size")),
				kb("w", "w", "", i18n.T("Save the marked ones as a list")),
				kb("r", "r", "", i18n.T("Search again")),
			}
		}
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open the result in Browse")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark/unmark the result")),
			kb("d", "d", i18n.T("Download"), i18n.T("Download (cover/OST/FFmpeg)")),
			kb("s", "s", "Stream", i18n.T("Encrypted .tar.enc stream")),
			kb("P", "P", i18n.T("Watch"), i18n.T("Watch in the external player")),
			kb("b", "b", "", i18n.T("Mark the episode in focus, or those selected, as watched (again: unmark)")),
			kb("f", "f", i18n.T("Edit"), i18n.T("Edit the text of the search")),
			m.torrentSourceBind(),
			kb("i", "i", "Info", i18n.T("Inspect the video")),
			kb("ctrl+s", "Ctrl+S", "", i18n.T("Change the search source (Anitsu, Nyaa, AnimeTosho)")),
			kb("o", "o", "", i18n.T("Open its exact place in Browse")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("v", "v", "", i18n.T("Get only the covers")),
			kb("w", "w", "", i18n.T("Save the marked ones as a list")),
			kb("m", "m", "", i18n.T("Edit the MyAnimeList entry")),
			kb("r", "r", "", i18n.T("Search the cloud again")),
			kb("c", "c", "", i18n.T("Clear selection")),
		}
	case TabCatalog:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open the anime in Browse")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark/unmark the anime")),
			kb("d", "d", i18n.T("Download"), i18n.T("Download (cover/OST/FFmpeg)")),
			kb("s", "s", "Stream", i18n.T("Encrypted .tar.enc stream")),
			kb("P", "P", i18n.T("Watch"), i18n.T("Watch the anime in the external player")),
			kb("f", "f", i18n.T("Genre"), i18n.T("Filter by genre, studio, type, year and score, and change the order")),
			kb("/", "/", i18n.T("Filter"), i18n.T("Filter by name")),
			kb("]", "]", i18n.T("Letter+"), i18n.T("Next letter")),
			kb("[", "[", "", i18n.T("Previous letter")),
			kb("i", "i", "", i18n.T("Inspect the video")),
			kb("o", "o", "", i18n.T("Open its exact place in Browse")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("v", "v", "", i18n.T("Get only the covers")),
			kb("w", "w", "", i18n.T("Save the marked ones as a list")),
			kb("m", "m", "", i18n.T("Edit the MyAnimeList entry")),
			kb("r", "r", "", i18n.T("Fetch the catalog again")),
			kb("c", "c", "", i18n.T("Clear selection")),
		}
	case TabMAL:
		if !m.malConnected {
			return []keyBind{
				kb("enter", "Enter", i18n.T("Connect"), i18n.T("Connect a MyAnimeList account")),
			}
		}
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open its folder in Browse (or edit)")),
			kb("m", "m", i18n.T("Edit"), i18n.T("Edit status/score/episodes on MAL")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark an anime that Anitsu has (✓)")),
			kb("d", "d", i18n.T("Download"), i18n.T("Download the marked anime")),
			kb("s", "s", "Stream", i18n.T("Encrypted .tar.enc stream")),
			kb("o", "o", i18n.T("Only ✓"), i18n.T("Show only what Anitsu has")),
			kb("P", "P", "", i18n.T("Watch in the external player")),
			kb("S", "S", i18n.T("Order"), i18n.T("Change the order")),
			kb("a", "a", "", i18n.T("Filter: Watching")),
			kb("p", "p", "", i18n.T("Filter: Planned")),
			kb("C", "C", "", i18n.T("Filter: Completed")),
			kb("h", "h", "", i18n.T("Filter: On hold")),
			kb("x", "x", "", i18n.T("Filter: Dropped")),
			kb("t", "t", "", i18n.T("Filter: All")),
			kb("f", "f", "", i18n.T("Filter by text")),
			kb("O", "O", "", i18n.T("Open its place / search the title")),
			kb("E", "E", "", i18n.T("Export the MAL list")),
			kb("r", "r", "", i18n.T("Sync MAL and the indexes")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("i", "i", "", i18n.T("Inspect the video")),
			kb("c", "c", "", i18n.T("Clear selection")),
		}
	case TabLists:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Load"), i18n.T("Load the list into the selection")),
			kb("d", "d", i18n.T("Download"), i18n.T("Download the items of the list")),
			kb("s", "s", "Stream", i18n.T("Stream (1 container for all)")),
			kb("S", "S", i18n.T("Separ."), i18n.T("Stream (1 container per anime)")),
			kb("P", "P", "", i18n.T("Watch the items of the list in the player")),
			kb("n", "n", i18n.T("New##list"), i18n.T("New list from the selection")),
			kb("x", "x", i18n.T("Delete##list"), i18n.T("Delete the list")),
			kb("i", "i", "", i18n.T("Import a list (file/URL)")),
			kb("E", "E", "", i18n.T("Export the list")),
			kb("y", "y", "", i18n.T("Encrypted app sync")),
			kb("v", "v", "", i18n.T("Get only the covers")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("o", "o", "", i18n.T("Open its 1st item in Browse")),
			kb("r", "r", "", i18n.T("Load the lists again")),
		}
	case TabRemote:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open the folder / peek into the container")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark the .tar.enc container")),
			kb("r", "r", i18n.T("Restore"), i18n.T("Restore the container")),
			kb("P", "P", i18n.T("Watch"), i18n.T("Watch a video, folder or container in the player (decrypts on demand)")),
			kb("b", "b", "", i18n.T("Mark the video in focus as watched (again: unmark); those of a container, inside it")),
			kb("i", "i", "Info", i18n.T("Inspect a video inside the container")),
			kb("g", "g", i18n.T("Remote"), i18n.T("Change the rclone folder/remote")),
			kb("backspace", "Bksp", i18n.T("Up"), i18n.T("Go up one folder")),
			kb("o", "o", "", i18n.T("Remotes of the backup: see, add, pick the default, and the trash: restore or empty")),
			kb("p", "p", "", i18n.T("Peek into the container")),
			kb("d", "d", "", i18n.T("Download the container (decrypts it)")),
			kb("s", "s", "", i18n.T("Stream it again to another container")),
			kb("v", "v", "", i18n.T("Get cover")),
			kb("O", "O", "", i18n.T("Get cover + OST")),
			kb("n", "n", "", i18n.T("New remote folder")),
			kb("R", "R", "", i18n.T("Rename the file/folder")),
			kb("x", "x", i18n.T("Delete"), i18n.T("Delete the marked containers, or what is in focus (asks first)")),
			kb("m", "m", i18n.T("Move"), i18n.T("Move the marked containers, or what is in focus, to another remote of the backup")),
			kb("C", "C", i18n.T("2nd copy"), i18n.T("Copy to the second copy of the backup (a disk, or another service), or only check that it is whole: the marked ones, or what is in focus")),
			kb("J", "J", i18n.T("Join"), i18n.T("Join a container that is in parts into a single file: the marked ones, or what is in focus")),
			kb("f", "f", "", i18n.T("Filter")),
			kb("u", "u", "", i18n.T("List again")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("c", "c", "", i18n.T("Clear selection")),
		}
	case TabLocal:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Open"), i18n.T("Open the folder")),
			kb(" ", i18n.T("Space"), i18n.T("Mark"), i18n.T("Mark a local file/folder")),
			kb("s", "s", "Upload", i18n.T("Encrypted .tar.enc upload")),
			kb("P", "P", i18n.T("Watch"), i18n.T("Watch in the external player")),
			kb("b", "b", "", i18n.T("Mark the episode in focus, or those selected, as watched (again: unmark)")),
			kb("backspace", "Bksp", i18n.T("Up"), i18n.T("Go up one folder")),
			kb("n", "n", i18n.T("Folder"), i18n.T("New folder")),
			kb("R", "R", i18n.T("Rename"), i18n.T("Rename##long")),
			kb("x", "x", i18n.T("Delete"), i18n.T("Delete the marked ones, or what is in focus (asks first)")),
			kb("+", "+", "", i18n.T("Add a path by hand")),
			kb("~", "~", "", i18n.T("Go to the home folder")),
			kb("a", "a", "", i18n.T("Mark all")),
			kb("f", "f", "", i18n.T("Filter")),
			kb("i", "i", "", i18n.T("Inspect the video")),
			kb("z", "z", "", i18n.T("Compute the size")),
			kb("w", "w", "", i18n.T("Save the marked ones as a list")),
			kb("u", "u / r", "", i18n.T("List again")),
			kb("c", "c", "", i18n.T("Clear selection")),
		}
	case TabTransfers:
		if j := m.focusedJob(); j != nil && j.Kind == jobKindPlay && !j.Done {
			return []keyBind{
				kb("enter", "Enter", i18n.T("Open"), i18n.T("Open playback ▶ (episodes and URLs)")),
				kb("x", "x", i18n.T("Stop"), i18n.T("Stop playback (ends the server)")),
				kb("c", "c", i18n.T("Clear"), i18n.T("Clear the finished ones")),
			}
		}
		if spare, others := m.leftoversOf(m.focusedJob()); spare+others > 0 {
			open := kb("enter", "Enter", i18n.T("Delete the old version"), i18n.T("Delete the old version"))
			if spare == 0 {
				open = kb("enter", "Enter", i18n.T("Open the old version"), i18n.T("Open the old version"))
			}
			return []keyBind{open, kb("c", "c", i18n.T("Clear"), i18n.T("Clear the finished ones"))}
		}
		return []keyBind{
			kb("p", "p", i18n.T("Pause"), i18n.T("Pause/resume the transfer")),
			kb("r", "r", i18n.T("Again"), i18n.T("Try again what failed or was left from last time")),
			kb("x", "x", i18n.T("Cancel"), i18n.T("Cancel / take off the queue")),
			kb("u", "u", i18n.T("Prioritise"), i18n.T("Move up the queue")),
			kb("c", "c", i18n.T("Clear"), i18n.T("Clear the finished ones")),
			kb("enter", "Enter", "", i18n.T("Open playback ▶ (episodes and URLs)")),
		}
	case TabSettings:
		return []keyBind{
			kb("enter", "Enter", i18n.T("Edit"), i18n.T("Edit/switch the option")),
		}
	}
	return nil
}

// torrentSourceBind is the Anitsu search's 't' entry: it opens the torrent
// site used last.
func (m *Model) torrentSourceBind() keyBind {
	if m.torrentSourceForT() == searchTosho {
		return kb("t", "t", "Tosho", i18n.T("Search releases on AnimeTosho"))
	}
	return kb("t", "t", "Nyaa", i18n.T("Search torrents on Nyaa"))
}

// globalBinds are available on every tab (outside of text inputs/modals).
func globalBinds() []keyBind {
	return []keyBind{
		kb("ctrl+p", "Ctrl+P", "Cmds", i18n.T("Command palette")),
		kb("/", "/", i18n.T("Search"), i18n.T("Search everywhere (catalog + cloud)")),
		kb("e", "e", i18n.T("Selection"), i18n.T("Manage the selection (destinations, layout)")),
		kb("?", "?", i18n.T("Help"), i18n.T("All the help")),
		kb("M", "M", "", i18n.T("Join video, audio and subtitles of different sources (mux)")),
		kb("F", "F", "", i18n.T("Compare sources: video, audio, subtitles, size and score of the marked ones, or of the item in focus with what Nyaa/AnimeTosho has")),
		kb("D", "D", "", i18n.T("Backup: what it lacks of your MAL list, what is incomplete, what is repeated and what has no second copy")),
		kb("B", "B", "", i18n.T("Library: see the cloud and the backup on the phone/TV (SMB or WebDAV)")),
		kb("W", "W", "", i18n.T("Continue watching: the next episode of what you are watching, and MAL")),
		kb("L", "L", "", i18n.T("Releases: the BD of a season or film that you are waiting for; aniCLI looks for it, tells you when it is out and suggests what to wait for")),
		kb("H", "H", "", i18n.T("Statistics: your MAL list, your genres and studios, what you watched, the backup and the transfers")),
		kb("N", "N", "", i18n.T("Search torrents on Nyaa")),
		kb("A", "A", "", i18n.T("Search releases on AnimeTosho")),
		kb("I", "I", "", i18n.T("See all of the item in focus: its full name, and the synopsis, genres and studio of the anime")),
		kb("V", "V", "", i18n.T("See the cover of the anime or album in focus enlarged, inside a container too (↑↓ navigates)")),
		kb("Y", "Y", "", i18n.T("Encrypted app sync")),
		kb("U", "U", "", i18n.T("Open local files")),
		kb("tab", "Tab", "", i18n.T("Next tab")),
		kb("shift+tab", "Shift+Tab", "", i18n.T("Previous tab")),
		kb("q", "q", i18n.T("Quit"), i18n.T("Quit aniCLI")),
	}
}

func tabJumpBinds() []keyBind {
	out := make([]keyBind, 0, tabCount)
	for i := 0; i < tabCount; i++ {
		d := string(rune('1' + i))
		out = append(out, kb(d, d, "", i18n.F("Go to %s", i18n.T(tabNames[i]))))
	}
	return out
}

func navigationBinds() []keyBind {
	return []keyBind{
		kb("", "↑↓ / j k", "", i18n.T("Move the cursor")),
		kb("", "PgUp PgDn", "", i18n.T("Scroll a page")),
		kb("", "g / G", "", i18n.T("Start / end of the list")),
		kb("", "Enter / →", "", i18n.T("Open / confirm")),
		kb("", "Bksp / ←", "", i18n.T("Back (the cursor returns too)")),
		kb("", "Esc", "", i18n.T("Clear the filter / close the window")),
	}
}

func mouseBinds() []keyBind {
	return []keyBind{
		kb("", i18n.T("Tap a tab"), "", i18n.T("Change tab")),
		kb("", i18n.T("Tap a row"), "", i18n.T("Focus · a double tap opens")),
		kb("", i18n.T("In a window"), "", i18n.T("A double tap opens, or changes a field; one tap on a key or a button is enough")),
		kb("", i18n.T("Tap the footer"), "", i18n.T("Run the shortcut you tapped")),
		kb("", i18n.T("⇅ bar"), "", i18n.T("Open Transfers")),
		kb("", i18n.T("● sel badge"), "", i18n.T("Open the selection manager")),
		kb("", i18n.T("Wheel/swipe"), "", i18n.T("Scroll lists and windows")),
	}
}

// helpSections orders the help screen: current tab first, then globals.
func (m *Model) helpSections() []keySection {
	return []keySection{
		{title: i18n.F("This tab — %s", i18n.T(tabNames[m.tab])), binds: m.contextBinds()},
		{title: i18n.T("Global"), binds: globalBinds()},
		{title: i18n.T("Tabs"), binds: tabJumpBinds()},
		{title: i18n.T("Navigation"), binds: navigationBinds()},
		{title: i18n.T("Mouse / Touch"), binds: mouseBinds()},
		{title: i18n.T("Marks"), binds: []keyBind{
			kb("", glyphChecked, "", i18n.T("Marked, to act on several at once")),
			kb("", backup.Whole.String(), "", i18n.T("In the backup (D)")),
			kb("", backup.Part.String(), "", i18n.T("In the backup in part: it lacks an episode, or a season that you have watched")),
			kb("", glyphOK, "", i18n.T("Watched episode (b marks and unmarks)")),
		}},
	}
}

// keyMsgFromString converts a keyBind.key back into a KeyMsg so the palette,
// footer taps and inspector can reuse the exact same handlers as the keyboard.
func keyMsgFromString(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "pgup":
		return tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "ctrl+f":
		return tea.KeyMsg{Type: tea.KeyCtrlF}
	case "ctrl+p":
		return tea.KeyMsg{Type: tea.KeyCtrlP}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case "ctrl+l":
		return tea.KeyMsg{Type: tea.KeyCtrlL}
	case "ctrl+d":
		return tea.KeyMsg{Type: tea.KeyCtrlD}
	case homeKey:
		return tea.KeyMsg{Type: tea.KeyCtrlT}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}
