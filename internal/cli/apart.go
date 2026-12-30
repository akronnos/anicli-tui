package cli

import (
	"context"
	"strconv"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
)

// apart sorts targets for an upload that makes a container for each anime.
func apart(ctx context.Context, targets []string, settings config.Settings) []backup.Batch {
	return backup.Apart(targets, func() []catalog.Entry { return knownAnime(ctx) }, func(t string) string {
		// Its upload asks for the same, and tells what goes wrong.
		meta, _ := nyaa.FetchTorrentMeta(ctx, paths.ParseTarget(t).NyaaSource, nyaa.MetaOptions{BaseURL: settings.NyaaBaseURL})
		return meta.Title
	})
}

// automatic is what a container for all of targets is to be called without a name of
// its own, if they are of one anime and don't say so themselves.
func automatic(ctx context.Context, targets []string, settings config.Settings) string {
	if len(targets) == 1 && paths.ParseTarget(targets[0]).Kind == paths.TargetNyaa { // a torrent does
		return ""
	}
	if b := apart(ctx, targets, settings); len(b) == 1 {
		return b[0].Container
	}
	return ""
}

// togetherAs is what the uploads of one run of a command have in common: see
// transfer.StreamOptions.Batch.
var togetherAs = strconv.FormatInt(time.Now().UnixNano(), 36)
