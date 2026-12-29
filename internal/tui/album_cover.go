package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// ---------------------------------------------------------------------------
// The picture that an album of songs came with takes the place of its anime's.
// Whether there is one is told only by looking into its folder: until then,
// and if there is none, the anime's is shown.
// ---------------------------------------------------------------------------

const (
	albumDebounce = 300 * time.Millisecond // the cloud refuses those who ask too much
	albumTime     = 40 * time.Second
	albumBareFor  = 30 * time.Minute // until an album without a picture is looked into again
	coverPeekMinH = 30               // terminal rows that fit a cover over the list of a container
)

// albumCover is how to get the picture of an album.
type albumCover struct {
	find  func(context.Context) ([]byte, error) // nil if it has none
	wait  time.Duration
	there bool // it surely has one
}

// albumCoverRef is the artwork of an album, and up that of its anime.
func (m *Model) albumCoverRef(key, title string, up coverRef, a albumCover) coverRef {
	key = "album:" + key
	if time.Now().Before(m.cover.bare[key]) {
		return up
	}
	return coverRef{key: key, title: title, album: &a, up: &up, likely: a.there || up.likely}
}

// fetchAlbumCover gets the picture of an album, which is kept: it is read from
// far, and may be a large scan.
func fetchAlbumCover(ctx context.Context, ref coverRef) ([]byte, error) {
	if pic := albums.Kept(ref.key); pic != nil {
		return pic, nil
	}
	ctx, cancel := context.WithTimeout(ctx, albumTime)
	defer cancel()
	pic, err := ref.album.find(ctx)
	if err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	if pic = albums.Fit(pic); pic == nil {
		return nil, errNoCover
	}
	albums.Keep(ref.key, pic)
	return pic, nil
}

// onAlbumBare notes that an album has no picture, or that it couldn't be read,
// which is tried again sooner.
func (m *Model) onAlbumBare(key string, err error) {
	if !errors.Is(err, context.Canceled) {
		wait := coverRetryAfter
		if errors.Is(err, errNoCover) {
			wait = albumBareFor
		}
		if m.cover.bare == nil {
			m.cover.bare = make(map[string]time.Time)
		}
		m.cover.bare[key] = time.Now().Add(wait)
	}
	if m.cover.want.key == key { // for that of its anime, or to begin again
		m.cover.want = coverRef{}
	}
}

// shownCoverRef is the artwork to draw for the item in focus: that of its anime
// while that of its album is looked for.
func (m *Model) shownCoverRef() coverRef {
	ref := m.focusedCoverRef()
	if ref.album != nil && !ref.album.there && m.cover.items[ref.key] == nil {
		if it := m.cover.items[ref.up.key]; it != nil && it.img != nil {
			return *ref.up
		}
	}
	return ref
}

func (m *Model) coverSource() player.ResolveOptions {
	return player.ResolveOptions{Password: m.effectiveRemotePassword(""), RcloneBin: m.settings.RcloneBin, RcloneFlags: m.settings.RcloneFlags}
}

// browserCoverRef is the artwork of what is in focus in the clouds.
func (m *Model) browserCoverRef(f anitsu.FileInfo) (coverRef, bool) {
	dir := m.curPath
	if f.IsDirectory {
		dir = paths.JoinRemote(m.curPath, f.Name)
	}
	ref, ok := m.pathCoverRef(paths.JoinRemote(m.curPath, f.Name))
	if client := m.client; client != nil && m.isCloudAlbum(dir, f.IsDirectory) {
		return m.albumCoverRef("cloud:"+dir, path.Base(dir), ref, albumCover{wait: albumDebounce, find: func(ctx context.Context) ([]byte, error) {
			return player.CloudCover(ctx, client, dir)
		}}), true
	}
	return ref, ok
}

// isCloudAlbum tells if a folder of the clouds may be an album: the one that is
// open, if it has songs, or another that is where an anime's songs are. The
// folders of the anime are never looked into.
func (m *Model) isCloudAlbum(dir string, closed bool) bool {
	if !closed {
		for _, f := range m.allFiles {
			if !f.IsDirectory && fileIcon(f.Name, false) == glyphAudio {
				return true
			}
		}
		return false
	}
	if transfer.IsOST(dir) {
		return len(transfer.OSTFolders(dir)) > 1
	}
	_, over, ok := m.coverEntryOver(dir)
	if !ok {
		return false
	}
	return transfer.OverOST(inwards(strings.Join(paths.SplitRemote(dir)[over:], "/")), m.isAnimeName) > 0
}

// inwards are the folders of a path, from the innermost on.
func inwards(dir string) []string {
	names := strings.Split(dir, "/")
	slices.Reverse(names)
	return names
}

// inPeek tells if the item in focus is the one of the window with the contents
// of a container.
func (m *Model) inPeek() bool {
	return !m.cover.backdrop && m.peekIndex != nil && m.peekOf == peekContainer && !m.peekLoading && !m.peekNeedPass &&
		(m.modal == ModalRemotePeek || m.modal == ModalCover && m.cover.back == ModalRemotePeek)
}

func (m *Model) focusedPeekRow() (row peekRow, ok bool) {
	if m.peekCur < 0 || m.peekCur >= len(m.peekRows) {
		return row, false
	}
	return m.peekRows[m.peekCur], true
}

// peekAlbum is a folder of a container with an album, or a part of one.
type peekAlbum struct {
	songs    int
	pictures bool
}

// albumDir is the folder that a row is, or that it is in.
func (r peekRow) albumDir() string {
	if r.IsDir {
		return r.Path
	}
	return path.Dir(r.Path)
}

// findPeekAlbums tells which folders of the container are albums, and if any of
// them is on the list. Those with videos are of the anime.
func (m *Model) findPeekAlbums() {
	m.peekHasAlbums = false
	if m.peekAlbumsOf != m.peekIndex {
		m.closePeekBox()
	}
	if m.peekIndex == nil {
		m.peekAlbums, m.peekAlbumsOf = nil, nil
		return
	}
	if m.peekAlbumsOf != m.peekIndex {
		found := make(map[string]peekAlbum)
		videos := make(map[string]bool)
		for _, e := range m.peekIndex.Entries {
			if e.IsDir {
				continue
			}
			dir := path.Dir(strings.Trim(e.Path, "/"))
			a := found[dir]
			switch fileIcon(e.Path, false) {
			case glyphAudio:
				a.songs++
			case glyphImage:
				a.pictures = true
			case glyphVideo:
				for d := dir; !videos[d]; d = path.Dir(d) {
					videos[d] = true
				}
				continue
			default:
				continue
			}
			found[dir] = a
		}
		m.peekAlbums = make(map[string]peekAlbum)
		over := make(map[string]bool) // what an album may be a part of
		for dir, a := range found {
			if a.songs > 0 && dir != "." && (!videos[dir] || transfer.OverOST(inwards(dir), m.isAnimeName) > 0) {
				m.peekAlbums[dir], over[path.Dir(dir)] = a, true
			}
		}
		for dir := range m.peekAlbums {
			if in := path.Dir(dir); in != "." && transfer.IsAlbumPart(path.Base(dir)) && !videos[in] && found[in].songs == 0 {
				m.peekAlbums[in] = found[in]
			}
		}
		for dir, a := range found {
			if a.songs == 0 && !videos[dir] && (over[dir] || m.peekAlbums[path.Dir(dir)].songs > 0) {
				m.peekAlbums[dir] = a // "Album/cover.jpg" of "Album/CD 1", or "Album/Scans"
			}
		}
		m.peekAlbumsOf = m.peekIndex
	}
	for _, r := range m.peekRows {
		if _, ok := m.peekAlbums[r.albumDir()]; ok {
			m.peekHasAlbums = true
			break
		}
	}
	if m.peekHasAlbums && m.peekBox == nil && m.peekOf == peekContainer {
		m.peekBox = player.NewContainer(m.ctx, m.peekIndex, m.coverSource())
	}
}

// closePeekBox ends the reading of covers from the container that was looked
// into.
func (m *Model) closePeekBox() {
	if m.peekBox != nil {
		go m.peekBox.Close()
		m.peekBox = nil
	}
}

// peekCoverRef is the artwork of what is in focus in a container: its album's,
// or the anime's.
func (m *Model) peekCoverRef() coverRef {
	up := m.remoteCoverRef(archive.RemoteEntry{Name: m.peekName, RemotePath: m.peekTarget, IsArchive: true})
	row, ok := m.focusedPeekRow()
	if !ok {
		return up
	}
	dir := row.albumDir()
	a, ok := m.peekAlbums[dir]
	if !ok {
		return up
	}
	idx, box := m.peekIndex, m.peekBox
	if box == nil {
		return up
	}
	key := fmt.Sprintf("inside:%s|%d|%d|%s", m.peekTarget, idx.TotalFiles, idx.TotalBytes, dir) // another once something was added
	return m.albumCoverRef(key, path.Base(dir), up, albumCover{wait: coverDebounce, there: a.pictures, find: func(ctx context.Context) ([]byte, error) {
		return box.Cover(ctx, dir)
	}})
}

// peekCard is the cover of the album in focus, over the list. It is as high
// for each, and there for a folder that has none, so that the list stays put.
func (m *Model) peekCard(h, innerW int) []string {
	if !m.coversEnabled() || !m.inPeek() || !m.peekHasAlbums || m.height < coverPeekMinH || innerW < 30 {
		return nil
	}
	row, ok := m.focusedPeekRow()
	if !ok {
		return nil
	}
	rows := min(coverCardMaxRows, max(coverCardMinRows, (h-2-modalPadV(h)*2)*3/10))
	cover, cols, _, _ := m.coverBlock(m.shownCoverRef(), innerW*9/20, rows)
	textW := innerW
	if len(cover) > 0 {
		textW -= cols + 2
	}
	name, about := strings.Trim(row.Label, "/"), ""
	if a, ok := m.peekAlbums[row.albumDir()]; ok {
		name = path.Base(row.albumDir())
		if a.songs > 0 {
			about = i18n.F("%d songs", a.songs)
			if a.songs == 1 {
				about = i18n.T("1 song")
			}
		}
	}
	var text []string
	bold := lipgloss.NewStyle().Bold(true).Foreground(colorText)
	for _, l := range capLines(strings.Split(wrapWords(name, textW), "\n"), rows-1, textW) {
		text = append(text, bold.Render(l))
	}
	if about != "" {
		text = append(text, styleCyan.Render(about))
	}
	out := make([]string, rows+1) // and a line between it and the list
	for i := range rows {
		if i < len(cover) {
			out[i] = cover[i] + "  "
		} else if len(cover) > 0 {
			out[i] = strings.Repeat(" ", cols+2)
		}
		if i < len(text) {
			out[i] += text[i]
		}
	}
	return out
}
