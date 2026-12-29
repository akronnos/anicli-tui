package archive

import (
	"context"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// HomesOf tells which containers of the backup have the anime of files, the
// paths in an upload that goes to a new one called name, the likeliest first.
// backup.HomesAmong makes one.
type HomesOf func(name string, files []string) []string

// Home is a container that an upload could go to instead of to a new one: it has
// the same anime, under another name.
type Home struct {
	RemoteEntry
	Container string // the name to send it under
	RemoteDir string // and where to; "" when that is where it goes to already
}

// Send makes opts go to h.
func (h Home) Send(opts *transfer.StreamOptions) {
	opts.ContainerName = h.Container
	if h.RemoteDir != "" {
		opts.RemoteDir = h.RemoteDir
	}
}

// Tells says where the anime of an upload to a new container is already.
func (h Home) Tells() string {
	return i18n.F("The backup has this anime already, in %s", h.RemotePath)
}

// ContainersIn are the containers on remotes that rawTargets take files from.
func ContainersIn(rawTargets []string) (out []string) {
	for _, t := range paths.PartitionAllTargets(rawTargets).Remotes {
		if !slices.Contains(out, t.RemoteArchive) {
			out = append(out, t.RemoteArchive)
		}
	}
	return out
}

// mostHomes is how many containers are looked for.
const mostHomes = 4

// FindHomes finds the containers that have the anime of plan, which has none by
// its name yet. They are those of sure and then those that of tells, which may be
// nil, as far as they are still there and an upload with opts can be sent to them.
// except are left out: what comes from a container isn't sent to it.
func FindHomes(ctx context.Context, plan paths.Plan, opts transfer.StreamOptions, of HomesOf, sure, except []string) []Home {
	if opts.Target != "" {
		return nil
	}
	targets := slices.Clone(sure)
	if of != nil {
		name, _ := transfer.ResolveRemoteTarget(opts, plan)
		var files []string
		for _, it := range plan.Items {
			if !it.IsDir && !it.IsCover {
				files = append(files, it.RelPath)
			}
		}
		more, _ := once.Do(ctx, "homes "+name+"\n"+strings.Join(files, "\n"), nil, func() ([]string, error) { return of(name, files), nil })
		targets = append(targets, more...)
	}
	var out []Home
	for _, t := range targets {
		if len(out) == mostHomes || ctx.Err() != nil {
			break
		}
		if slices.ContainsFunc(out, func(h Home) bool { return h.has(t) }) {
			continue
		}
		if h, ok := homeAt(ctx, plan, opts, t); ok && !slices.ContainsFunc(except, h.has) {
			out = append(out, h)
		}
	}
	return out
}

func (h Home) has(target string) bool {
	return h.RemotePath == target || slices.ContainsFunc(h.Parts, func(p RemoteEntry) bool { return p.RemotePath == target })
}

// homeAt is how to send plan to the container target, if it is there.
func homeAt(ctx context.Context, plan paths.Plan, opts transfer.StreamOptions, target string) (Home, bool) {
	dir, name := SplitRemoteParent(target)
	whole, _ := paths.SplitContainerPart(name)
	h := Home{Container: strings.TrimSuffix(whole, ".tar.enc")}
	for _, h.RemoteDir = range []string{"", dir} { // the remote that was chosen stays, if it can
		to := opts
		h.Send(&to)
		if !slices.ContainsFunc(transfer.ContainerCandidates(to, plan), func(c string) bool {
			return slices.Contains(onEachRemote(c), transfer.JoinRclonePath(dir, whole))
		}) {
			continue
		}
		there, err := FindExisting(ctx, plan, to)
		if err == nil && there != nil {
			if h.RemoteEntry = *there; h.has(target) {
				return h, true
			}
		}
	}
	return Home{}, false
}
