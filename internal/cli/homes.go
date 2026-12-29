package cli

import (
	"context"
	"fmt"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// homes is how the commands that upload find the containers that have the anime
// already, under another name. It goes by what was read of the backup and of the
// catalog before, whatever its age.
func homes(ctx context.Context) archive.HomesOf {
	return backup.HomesAmong(backup.Known, func() []catalog.Entry { return knownAnime(ctx) })
}

func knownAnime(ctx context.Context) []catalog.Entry {
	cat, _ := catalog.LoadCache(0)
	cloud, _ := catalog.FetchCloudFolders(ctx, false, nil)
	return catalog.MergeEntries(cat, cloud)
}

// tellHomes is an OnNew that says which ones have the anime of what targets bring.
// alone tells that the command makes just one container, or else --container isn't
// for it.
func tellHomes(ctx context.Context, of archive.HomesOf, targets []string, alone bool, say func(string)) func(paths.Plan, transfer.StreamOptions) {
	return func(plan paths.Plan, opts transfer.StreamOptions) {
		for _, h := range archive.FindHomes(once.With(ctx, &once.Memory{}), plan, opts, of, nil, archive.ContainersIn(targets)) {
			say(i18n.F("Warning: %s", homeHint(h, alone)))
		}
	}
}

// homeHint says where an anime is, and how to send there.
func homeHint(h archive.Home, alone bool) string {
	how := fmt.Sprintf("--container %q", h.Container)
	if h.RemoteDir != "" {
		how += fmt.Sprintf(" --remote %q", h.RemoteDir)
	}
	if !alone {
		return i18n.F("%s, and this makes a new container. To send it there, send it by itself with %s", h.Tells(), how)
	}
	return i18n.F("%s, and this makes a new container. To send it there: %s", h.Tells(), how)
}
