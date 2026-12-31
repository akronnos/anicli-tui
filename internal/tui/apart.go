package tui

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

// What the upload window sends may be of several anime. Each then goes to a
// container of its own, with all that was chosen of it, or everything goes to one:
// that is a choice of the window, and a name typed for the container is one too.

// sortStream finds out which anime the upload window is about.
func (m *Model) sortStream() {
	m.streamAuto = ""
	m.streamBatches = backup.Apart(m.streamTargets, m.backupEntries(), m.releaseTitle)
}

// releaseTitle is what the torrent of a target is called, or "".
func (m *Model) releaseTitle(target string) string {
	title, _, _ := strings.Cut(m.nyaaTitleCache[target], " › ") // "release › file"
	return title
}

// apartMemo is what was sorted last for a window that is drawn again and again.
type apartMemo struct {
	key     string
	batches []backup.Batch
}

// oneContainer is what all of targets go to, when that is a single one and is known.
func (m *Model) oneContainer(targets []string) backup.Batch {
	if len(targets) == 0 {
		return backup.Batch{}
	}
	key := fmt.Sprint(len(m.catAll), len(m.wsAll), len(m.cloudFolders))
	for _, t := range targets {
		key += "\n" + t + "\t" + m.releaseTitle(t)
	}
	if m.apartMemo.key != key {
		m.apartMemo = apartMemo{key, backup.Apart(targets, m.backupEntries(), m.releaseTitle)}
	}
	if len(m.apartMemo.batches) != 1 {
		return backup.Batch{}
	}
	return m.apartMemo.batches[0]
}

// autoContainer is the name that the only container of the upload window gets by
// itself, or "" while it isn't known. What was looked up knows best.
func (m *Model) autoContainer() string {
	if m.severalUploads() || len(m.streamBatches) == 0 {
		return ""
	}
	name := m.streamAuto
	if name == "" && !m.severalAnime() {
		name = m.streamBatches[0].Name
	}
	return name
}

// seeAuto keeps the name that was looked up, while the next look goes on.
func (m *Model) seeAuto(seen *queue.Preview) {
	if len(seen.Uploads) == 1 && len(seen.Failed) == 0 && !m.severalUploads() && strings.TrimSpace(m.streamContainerIn.Value()) == "" {
		m.streamAuto = containerNamed(seen.Uploads[0].Name)
	}
}

// containerNamed is how the name of a container is typed.
func containerNamed(file string) string { return strings.TrimSuffix(lastSeg(file), ".tar.enc") }

// severalAnime reports whether there is a choice.
func (m *Model) severalAnime() bool { return len(m.streamBatches) > 1 }

// severalUploads reports whether the upload window makes a container for each anime.
func (m *Model) severalUploads() bool {
	return m.streamApart && m.severalAnime() && strings.TrimSpace(m.streamContainerIn.Value()) == ""
}

// toggleApart changes the choice. A name is only for one container.
func (m *Model) toggleApart() {
	if m.streamApart = !m.severalUploads(); m.streamApart {
		m.streamContainerIn.SetValue("")
	}
}

func (m *Model) apartRow() string {
	if m.severalUploads() {
		return i18n.F("[✓] One container per anime (%d)", len(m.streamBatches))
	}
	return i18n.T("[ ] All in one (1 .tar.enc)")
}

func (m *Model) containerLabel() string {
	if m.severalUploads() {
		return i18n.T("Container (empty: 1 per anime):")
	}
	return containerLabel(m.streamContainerIn, m.autoContainer())
}

// containerLabel is over the field of a container that is called auto by itself, or
// "" if nobody knows yet.
func containerLabel(in textinput.Model, auto string) string {
	if canEditAuto(in, auto) {
		return i18n.T("Container (automatic):")
	}
	return i18n.T("Container (optional):")
}

// editKey puts the name that a container gets by itself into its field, to change a
// part of it.
const editKey = "right"

func canEditAuto(in textinput.Model, auto string) bool { return auto != "" && in.Value() == "" }

// editAuto notes in put what it puts there.
func editAuto(in *textinput.Model, auto string, put *string) bool {
	if !canEditAuto(*in, auto) {
		return false
	}
	in.SetValue(auto)
	in.CursorEnd()
	*put = auto
	return true
}

// typedName is the name for the container that was typed, or "". What editKey put
// there and nobody changed is still the automatic one: the container may be on the
// remote under an earlier name, which only that one finds.
func typedName(in textinput.Model, put string) string {
	if name := strings.TrimSpace(in.Value()); name != put {
		return name
	}
	return ""
}

// editHint tells of editKey next to label, which is over the field in focus, if there
// is room for it.
func editHint(in textinput.Model, auto, label string, w int) string {
	hint := " " + i18n.T("→ edits it")
	if !canEditAuto(in, auto) || ansi.StringWidth("› "+label+hint) > w {
		return ""
	}
	return tapKey(editKey, styleDim.Render(hint))
}

// containerView is that field, in lines. While it is empty, it shows all of auto.
func containerView(in textinput.Model, auto string) []string {
	if !canEditAuto(in, auto) {
		return []string{inputView(in)}
	}
	names := wrapName(auto, in.Width-2) // as inputView has them
	in.Placeholder = names[0]
	lines := []string{inputView(in)}
	for _, l := range names[1:] {
		lines = append(lines, strings.Repeat(" ", ansi.StringWidth(in.Prompt))+in.PlaceholderStyle.Render(l))
	}
	return lines
}

// streamInto is what goes to each container that the upload window makes.
func (m *Model) streamInto() []backup.Batch {
	if m.severalUploads() || len(m.streamBatches) == 1 {
		return m.streamBatches
	}
	return []backup.Batch{{Targets: m.streamTargets}}
}

// newBatch is a name for the uploads that are started now: see queue.Job.Batch.
func newBatch() string {
	var id [6]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// joinBatches puts together what turned out to go to one container, as two torrents
// may when nobody knows yet what they are called. The next look is at that.
func (m *Model) joinBatches(seen *queue.Preview) {
	if !m.severalUploads() || m.preview.toEach { // then an anime may go to one of several
		return
	}
	at := make(map[string]int)
	for _, u := range seen.Uploads {
		i := slices.IndexFunc(m.streamBatches, func(b backup.Batch) bool { return slices.Equal(b.Targets, u.Of) })
		if i < 0 {
			return // they were sorted again since
		}
		first, there := at[u.Place]
		if !there {
			at[u.Place] = i
			continue
		}
		if slices.ContainsFunc(append(slices.Clone(u.Of), m.streamBatches[first].Targets...), func(t string) bool { return paths.ParseTarget(t).Kind == paths.TargetLocal }) {
			continue // together they would be called after the folder that they share
		}
		to := &m.streamBatches[first]
		to.Targets = append(slices.Clone(to.Targets), u.Of...)
		if to.Container == "" { // they may be in folders of their own
			to.Container = containerNamed(u.Name)
		}
		m.streamBatches[i].Targets = nil
		m.preview.atOnce = true
	}
	_, row, _, _ := m.streamExtraFocusIndices()
	m.streamBatches = slices.DeleteFunc(m.streamBatches, func(b backup.Batch) bool { return len(b.Targets) == 0 })
	if !m.severalAnime() && m.streamFocus >= row { // the row of the choice is gone
		m.streamFocus--
	}
}
