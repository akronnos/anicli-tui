package archive

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// UploadRoom is how much room the remotes of an upload have: the one that it
// goes to, and temp_remote, where what is made for it first waits until all of
// it is ready.
type UploadRoom struct {
	dest, temp string // temp is "" without a temp_remote
	spaces     map[string]Space
	others     func() map[string]Space // of the backup, asked when first needed
	replaces   int64                   // what goes away on dest once the upload is there
}

// AskUploadRoom asks the remotes of an upload to target, as ask does. replaces
// is as UploadTarget returns it. Remotes that don't tell are trusted.
func AskUploadRoom(ctx context.Context, target string, replaces int64, tempRemote string, ask func(ctx context.Context, remote string) (Space, error)) *UploadRoom {
	askAll := func(remotes []string) map[string]Space {
		ctx, cancel := context.WithTimeout(ctx, spaceWait)
		defer cancel()
		var (
			mu     sync.Mutex
			wg     sync.WaitGroup
			spaces = make(map[string]Space)
		)
		for _, r := range slices.Compact(remotes) {
			wg.Go(func() {
				if s, err := ask(ctx, r); err == nil && s.Free >= 0 {
					mu.Lock()
					spaces[r] = s
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		return spaces
	}
	dir, _ := SplitRemoteParent(target)
	r := &UploadRoom{dest: askable(dir), replaces: replaces}
	remotes := []string{r.dest}
	if strings.TrimSpace(tempRemote) != "" {
		r.temp = askable(tempRemote)
		remotes = append(remotes, r.temp)
	}
	r.spaces = askAll(remotes)
	r.others = sync.OnceValue(func() map[string]Space {
		if _, _, ok := BackupRemoteOf(target); !ok {
			return nil
		}
		return askAll(slices.DeleteFunc(slices.Clone(BackupRemotes()), func(o string) bool { return o == r.dest }))
	})
	return r
}

// askable is what to ask for the room that p has.
func askable(p string) string {
	if r, _, ok := BackupRemoteOf(p); ok {
		return r
	}
	spec, dir, ok := splitRcloneRemoteSpec(p)
	if ok && spec != ":local:" {
		return spec
	}
	for up := filepath.Dir(dir); up != dir; up = filepath.Dir(dir) { // of this device, a folder that is there
		if _, err := os.Stat(dir); err == nil {
			break
		}
		dir = up
	}
	return spec + dir
}

// AskOthers has the backup's other remotes asked too, so that Short, which
// names those with room, never waits for them.
func (r *UploadRoom) AskOthers() { r.others() }

// Free is what the remote that the upload goes to has free: -1 if it doesn't
// tell.
func (r *UploadRoom) Free() (remote string, free int64) {
	if s, ok := r.spaces[r.dest]; ok {
		return shown(r.dest), s.Free
	}
	return shown(r.dest), -1
}

// sameRoom reports whether two remotes that said x and y are on one account,
// or on one disk.
func sameRoom(a string, x Space, b string, y Space) bool {
	return x.Total == y.Total && (account(a) == account(b) || x.Free == y.Free && x.Used == y.Used && x.Used > 0)
}

// Short tells why l doesn't fit, to go after "não cabe", or "" if it does.
// l.Staged is what was on temp_remote when it was asked.
func (r *UploadRoom) Short(l transfer.Load) string {
	send := max(1, l.Made+l.AsIs-r.replaces) // one that is full takes nothing at all
	need, wait := send, l.Made-l.Staged
	dest, ok := r.spaces[r.dest]
	temp, tok := r.spaces[r.temp]
	if ok && tok && sameRoom(r.dest, dest, r.temp, temp) {
		need, wait = need+wait, 0
	}
	if ok && dest.Free < need {
		return fmt.Sprintf("em %s: %s; %s", shown(r.dest), whyShort(dest, l, need > send), r.hint(dest, send, need))
	}
	if tok && temp.Free < wait {
		why := fmt.Sprintf("faltam cerca de %s e há %s livres", transfer.FormatBytes(wait), transfer.FormatBytes(temp.Free))
		if temp.Over() {
			why = overLimit(temp)
		}
		return fmt.Sprintf("em %s, o temp_remote: %s", shown(r.temp), why)
	}
	return ""
}

// shown is how remote is called in a sentence.
func shown(remote string) string { return strings.TrimSuffix(remote, ":") }

func overLimit(s Space) string {
	return fmt.Sprintf("ele está acima do limite (%s em uso de %s) e não aceita envios", transfer.FormatBytes(s.Used), transfer.FormatBytes(s.Total))
}

func whyShort(s Space, l transfer.Load, twice bool) string {
	size, much := transfer.FormatBytes(l.Made+l.AsIs), "tem"
	switch {
	case s.Over():
		return overLimit(s)
	case s.Free == 0:
		return "não há espaço livre"
	case l.More:
		much = "tem pelo menos"
	case l.Made > 0:
		much = "fica com cerca de"
	}
	if twice {
		size += ", e passa antes pelo temp_remote, na mesma conta,"
	}
	return fmt.Sprintf("o envio %s %s e há %s livres", much, size, transfer.FormatBytes(s.Free))
}

// hint tells what would be enough for send bytes that don't fit in s, where
// they take need.
func (r *UploadRoom) hint(s Space, send, need int64) string {
	var out []string
	left := s.Free
	if s.Over() {
		left = s.Total - s.Used
	}
	if s.Trashed > 0 && left != 0 && left+s.Trashed >= need { // one that is full may lack more than it says
		out = append(out, "esvaziar a lixeira dele ("+transfer.FormatBytes(s.Trashed)+") basta")
	}
	if need > send && s.Free >= send {
		out = append(out, "um temp_remote em outra conta basta")
	}
	var others []string
	spaces := r.others()
	for _, o := range slices.Sorted(maps.Keys(spaces)) {
		if x := spaces[o]; x.Free >= send && !sameRoom(o, x, r.dest, s) {
			others = append(others, fmt.Sprintf("%s (%s livres)", o, transfer.FormatBytes(x.Free)))
		}
	}
	switch {
	case len(others) > 0:
		out = append(out, "escolha outro remoto para este envio: "+strings.Join(others, ", "))
	case len(out) == 0 && spaces != nil && len(BackupRemotes()) > 1:
		out = append(out, "nenhum dos outros remotos tem espaço")
	case len(out) == 0:
		out = append(out, "abra espaço nele ou envie para outro remoto")
	}
	return strings.Join(out, ", ou ")
}

// roomLasts is how long the answers of the remotes are good for: an upload may
// have hours of work to do before it sends anything, and they fill meanwhile.
var roomLasts = 10 * time.Minute

// FitsRemotes returns what tells why an upload to target doesn't fit on the
// remotes, as transfer.Batch asks. replaces is as UploadTarget returns it.
func FitsRemotes(ctx context.Context, target string, replaces int64, tempRemote string, opts transfer.StreamOptions) func(transfer.Load) string {
	ask := func() *UploadRoom {
		return AskUploadRoom(ctx, target, replaces, tempRemote, func(ctx context.Context, remote string) (Space, error) {
			return once.Do(ctx, "space "+remote, nil, func() (Space, error) {
				return RemoteSpace(ctx, remote, opts.RcloneBin, opts.RcloneFlags)
			})
		})
	}
	room, at, staged := ask(), time.Now(), int64(0)
	return func(l transfer.Load) string {
		if time.Since(at) > roomLasts {
			room, at, staged = ask(), time.Now(), l.Staged
		}
		l.Staged = staged
		return room.Short(l)
	}
}

// UploadTarget is where an upload of plan goes, when container is what is
// there of it, or nil, and how large what it replaces in that place is.
func UploadTarget(plan paths.Plan, container *RemoteEntry, ifExists IfExists, opts transfer.StreamOptions) (target string, replaces int64) {
	switch {
	case container == nil:
		_, target = transfer.ResolveRemoteTarget(opts, plan)
	case ifExists != IfExistsReplace:
		target = transfer.JoinRclonePath(additionDir(*container, opts), paths.ContainerPartName(container.Name, container.nextPart()))
	default:
		if target = moveToChosen(container.RemotePath, opts); target == container.RemotePath {
			replaces = container.Size
		}
	}
	return target, replaces
}
