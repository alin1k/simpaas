package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Job is a unit of queued work, with the deploy it belongs to.
type Job struct {
	ID       int64
	Type     string
	DeployID int64
	AppID    int64
	AppName  string
	Image    string
}

// ErrAppNotFound is an InputError.
var ErrAppNotFound error = InputError{"there is no app with that name"}

// QueueDeploy records a deploy and the job that will run it, and returns the
// deploy's ID.
func (s *Store) QueueDeploy(appName, image string) (int64, error) {
	var deployID int64
	err := s.inTx(func(tx *sql.Tx) error {
		var appID int64
		err := tx.QueryRow(`SELECT id FROM apps WHERE name = ?`, appName).Scan(&appID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAppNotFound
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(`INSERT INTO deploys (app_id, image) VALUES (?, ?) RETURNING id`,
			appID, image).Scan(&deployID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO jobs (type, deploy_id) VALUES ('deploy', ?)`, deployID); err != nil {
			return err
		}
		return addEvent(tx, appID, deployID, "info", "Deploy queued: "+image)
	})
	if err != nil {
		return 0, fmt.Errorf("queue deploy of %q: %w", appName, err)
	}
	return deployID, nil
}

// StartNextJob marks the oldest queued job as running and returns it, or nil if
// the queue is empty.
func (s *Store) StartNextJob() (*Job, error) {
	var job *Job
	err := s.inTx(func(tx *sql.Tx) error {
		next, err := findJob(tx, "queued")
		if err != nil || next == nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE jobs SET status = 'running', started_at = unixepoch() WHERE id = ?`, next.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE deploys SET status = 'running' WHERE id = ?`, next.DeployID); err != nil {
			return err
		}
		job = next
		return addEvent(tx, next.AppID, next.DeployID, "info", "Deploy started")
	})
	if err != nil {
		return nil, fmt.Errorf("start next job: %w", err)
	}
	return job, nil
}

// FinishJob records how a running job ended. A nil jobErr means it succeeded.
func (s *Store) FinishJob(job *Job, jobErr error) error {
	err := s.inTx(func(tx *sql.Tx) error { return finishJob(tx, job, jobErr) })
	if err != nil {
		return fmt.Errorf("finish job %d: %w", job.ID, err)
	}
	return nil
}

// CloseInterruptedJob settles a job left running by a crash or restart. It
// succeeded if its deploy had already become the active version, and failed
// otherwise. Call it at startup, before running any jobs. It returns the job,
// or nil if nothing was interrupted.
func (s *Store) CloseInterruptedJob() (*Job, error) {
	var job *Job
	err := s.inTx(func(tx *sql.Tx) error {
		var err error
		// The database allows only one running job, so there is at most one.
		job, err = findJob(tx, "running")
		if err != nil || job == nil {
			return err
		}
		var active bool
		err = tx.QueryRow(`SELECT active_deploy_id IS ? FROM apps WHERE id = ?`,
			job.DeployID, job.AppID).Scan(&active)
		if err != nil {
			return err
		}
		if active {
			return finishJob(tx, job, nil)
		}
		return finishJob(tx, job, errors.New("interrupted by a restart"))
	})
	if err != nil {
		return nil, fmt.Errorf("close interrupted job: %w", err)
	}
	return job, nil
}

// findJob returns the oldest job with the given status, or nil.
func findJob(tx *sql.Tx, status string) (*Job, error) {
	var j Job
	err := tx.QueryRow(`
		SELECT jobs.id, jobs.type, deploys.id, apps.id, apps.name, deploys.image
		FROM jobs
		JOIN deploys ON deploys.id = jobs.deploy_id
		JOIN apps ON apps.id = deploys.app_id
		WHERE jobs.status = ?
		ORDER BY jobs.id LIMIT 1`, status,
	).Scan(&j.ID, &j.Type, &j.DeployID, &j.AppID, &j.AppName, &j.Image)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func finishJob(tx *sql.Tx, job *Job, jobErr error) error {
	status, level, message := "succeeded", "info", "Deploy succeeded"
	var errText any // NULL unless the job failed
	if jobErr != nil {
		status, level, message = "failed", "error", "Deploy failed: "+jobErr.Error()
		errText = jobErr.Error()
	}
	if _, err := tx.Exec(`UPDATE jobs SET status = ?, error = ?, finished_at = unixepoch() WHERE id = ?`,
		status, errText, job.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE deploys SET status = ?, error = ?, finished_at = unixepoch() WHERE id = ?`,
		status, errText, job.DeployID); err != nil {
		return err
	}
	return addEvent(tx, job.AppID, job.DeployID, level, message)
}

func addEvent(tx *sql.Tx, appID, deployID int64, level, message string) error {
	_, err := tx.Exec(`INSERT INTO events (app_id, deploy_id, level, message) VALUES (?, nullif(?, 0), ?, ?)`,
		appID, deployID, level, message)
	return err
}

// inTx runs fn in a transaction, so its changes are saved together or not at all.
func (s *Store) inTx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
