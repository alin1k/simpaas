// Package jobs runs queued work, one job at a time.
package jobs

import (
	"context"
	"log"

	"simpaas/internal/store"
)

// Handler does the actual work of a job. It should return soon after ctx is
// cancelled, which means simpaas is shutting down.
type Handler func(ctx context.Context, job *store.Job) error

type Runner struct {
	store  *store.Store
	handle Handler
	wake   chan struct{}
}

func NewRunner(s *store.Store, handle Handler) *Runner {
	return &Runner{store: s, handle: handle, wake: make(chan struct{}, 1)}
}

// Wake tells an idle runner to check the queue. Call it after queueing a job.
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default: // a check is already pending
	}
}

// Run settles any interrupted job, then runs queued jobs until ctx is
// cancelled. A failed job doesn't stop it; a database error does.
func (r *Runner) Run(ctx context.Context) error {
	job, err := r.store.CloseInterruptedJob()
	if err != nil {
		return err
	}
	if job != nil {
		log.Printf("deploy %d of %s was interrupted by a restart", job.DeployID, job.AppName)
	}

	for ctx.Err() == nil {
		job, err := r.store.StartNextJob()
		if err != nil {
			return err
		}
		if job == nil {
			select {
			case <-r.wake:
			case <-ctx.Done():
			}
			continue
		}
		if err := r.runJob(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) runJob(ctx context.Context, job *store.Job) error {
	log.Printf("deploy %d of %s started", job.DeployID, job.AppName)
	jobErr := r.handle(ctx, job)
	if jobErr != nil && ctx.Err() != nil {
		// Shutting down mid-job. Leave it marked as running, so the next start
		// recovers it the same way as after a crash.
		return nil
	}
	if jobErr != nil {
		log.Printf("deploy %d of %s failed: %v", job.DeployID, job.AppName, jobErr)
	} else {
		log.Printf("deploy %d of %s succeeded", job.DeployID, job.AppName)
	}
	return r.store.FinishJob(job, jobErr)
}
