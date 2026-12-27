package queue

import (
	"context"
	"sync"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// Preview is what uploads would do.
type Preview struct {
	Uploads []*archive.UploadPreview
	// Failed is why it can't be told of the others, which would fail as well.
	Failed []error
	// NoRoom tells for each answer to what to do with containers that are there
	// why what is sent doesn't fit, if so.
	NoRoom map[archive.IfExists]string
}

// previewsAtOnce is how many uploads are looked at together. Each one lists a
// folder of the remotes and reads the index of a container.
const previewsAtOnce = 3

// PreviewUploads tells what Run would do with jobs, which are uploads with the
// same settings, whatever their IfExists is. See archive.PreviewUpload.
func PreviewUploads(ctx context.Context, jobs []Job, env Env) (*Preview, error) {
	var (
		wg     sync.WaitGroup
		slots  = make(chan struct{}, previewsAtOnce)
		seen   = make([]*archive.UploadPreview, len(jobs))
		errs   = make([]error, len(jobs))
		client = env.Client
		quiet  = transfer.NewTracker("", nil)
	)
	if len(jobs) > 0 && jobs[0].OST {
		client = OSTClient(ctx, client, env.Settings.BaseURL)
	}
	if len(jobs) > 0 {
		env.Catalog = jobs[0].catalog(ctx, env, quiet)
	}
	for i, j := range jobs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			seen[i], errs[i] = archive.PreviewUpload(ctx, client, j.Targets, j.upload(ctx, env, quiet))
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	p := &Preview{NoRoom: make(map[archive.IfExists]string)}
	for i := range jobs {
		if errs[i] != nil {
			p.Failed = append(p.Failed, errs[i])
		} else {
			p.Uploads = append(p.Uploads, seen[i])
		}
	}
	if len(p.Uploads) > 0 {
		opts := jobs[0].upload(ctx, env, quiet).StreamOptions
		for _, answer := range []archive.IfExists{archive.IfExistsAdd, archive.IfExistsReplace, archive.IfExistsSkip} {
			p.NoRoom[answer] = archive.NoRoomFor(ctx, p.Uploads, answer, opts)
		}
	}
	return p, ctx.Err()
}
