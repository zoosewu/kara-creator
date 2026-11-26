package app

import (
	"context"

	"github.com/zoosewu/kara-creator/nas/internal/download"
	"github.com/zoosewu/kara-creator/nas/internal/jobs"
	"github.com/zoosewu/kara-creator/nas/internal/pipeline"
)

// runner 是工作佇列實際做事的地方。
type runner struct{ a *App }

func (r *runner) Download(ctx context.Context, job jobs.Job, env jobs.Env) (string, string, error) {
	res, err := r.a.Down.Download(ctx, download.Request{URL: job.URL, Folder: job.Options.Folder,
		Lyrics: job.Options.Lyrics, Prebuilt: job.Options.Prebuilt, Log: env.Log, Progress: env.Progress})
	if err != nil {
		return "", "", err
	}
	if job.Options.Import != "" {
		if err := r.a.finishImport(res.ID, job.Options.Import, env.Log); err != nil {
			return "", "", err
		}
	}
	r.a.invalidate(res.ID)
	return res.ID, res.Title, nil
}

func (r *runner) Process(ctx context.Context, job jobs.Job, env jobs.Env) error {
	run := pipeline.Run{Log: env.Log, Progress: env.Progress, Stage: env.Stage, Result: env.Result, Priority: job.Priority}
	p, id, opt := r.a.Pipe, job.Song, job.Options
	defer r.a.invalidate(id)
	for _, step := range job.Steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		switch step {
		case jobs.StepSeparate:
			err = p.Separate(ctx, id, opt.Force, run)
		case jobs.StepAlign:
			err = p.Karaoke(ctx, id, pipeline.KaraokeOptions{Realign: opt.Realign, AlignOnly: true}, run)
		case jobs.StepKaraoke:
			err = p.Karaoke(ctx, id, pipeline.KaraokeOptions{Force: opt.Force, Realign: opt.Realign}, run)
		case jobs.StepCheck:
			err = p.Check(ctx, id, opt.Force, run)
		case jobs.StepRetime:
			err = p.Retime(ctx, id, pipeline.RetimeOptions{Line: opt.Line, Mode: opt.Mode, Anchor: opt.Anchor, Next: opt.Next}, run)
		}
		if err != nil {
			return err
		}
		if step == jobs.StepAlign {
			r.a.afterAlign(id)
		}
	}
	return nil
}

// Finished 處理佇列的工作結束後：不自動匯出（只匯出已確認的歌，而且由使用者按「匯出」）。
func (r *runner) Finished(job jobs.Job, env jobs.Env) {}
