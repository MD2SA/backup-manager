package scheduler

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/robfig/cron/v3"
)

// Kind is the work triggered by a schedule.
type Kind string

const (
	KindBackup Kind = "backup"
	KindDrill  Kind = "drill"
)

// Job is one enabled schedule. A profile can have a backup job and a drill
// job at the same time.
type Job struct {
	ProfileID pgtype.UUID
	Kind      Kind
	Schedule  string
}

func (j Job) key() jobKey {
	kind := j.Kind
	if kind == "" {
		kind = KindBackup
	}
	return jobKey{profileID: j.ProfileID, kind: kind}
}

type jobKey struct {
	profileID pgtype.UUID
	kind      Kind
}

type scheduledJob struct {
	entryID  cron.EntryID
	schedule string
	parsed   cron.Schedule
}

// Scheduler owns one cron entry per (profile, kind).
type Scheduler struct {
	cron    *cron.Cron
	logger  *slog.Logger
	mu      sync.Mutex
	jobs    map[jobKey]scheduledJob
	started bool

	onTrigger func(profileID pgtype.UUID, kind Kind)
}

func New(logger *slog.Logger, onTrigger func(profileID pgtype.UUID, kind Kind)) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		cron:      cron.New(),
		logger:    logger,
		jobs:      make(map[jobKey]scheduledJob),
		onTrigger: onTrigger,
	}
}

func (s *Scheduler) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return
	}
	s.cron.Start()
	s.started = true
}

func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cron.Stop()
	s.started = false
}

// Sync reconciles the scheduler with the desired set of enabled jobs.
// Schedules are validated before any existing job is touched.
func (s *Scheduler) Sync(jobs []Job) error {
	desired := make(map[jobKey]Job, len(jobs))
	parsedSchedules := make(map[jobKey]cron.Schedule, len(jobs))
	for _, job := range jobs {
		parsed, err := cron.ParseStandard(job.Schedule)
		if err != nil {
			return fmt.Errorf("invalid schedule for profile %s (%s): %w", job.ProfileID, job.key().kind, err)
		}
		key := job.key()
		desired[key] = job
		parsedSchedules[key] = parsed
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Remove schedules that are no longer desired.
	for key, existing := range s.jobs {
		if _, keep := desired[key]; !keep {
			s.cron.Remove(existing.entryID)
			delete(s.jobs, key)
			s.logger.Info("Unscheduled", "profile_id", key.profileID, "kind", key.kind)
		}
	}

	// Add or update the remaining schedules. The new entry is added before the
	// old one is removed so an AddFunc failure cannot leave us without a job.
	for key, job := range desired {
		key := key
		job := job
		if existing, ok := s.jobs[key]; ok && existing.schedule == job.Schedule {
			continue
		}

		entryID, err := s.cron.AddFunc(job.Schedule, func() {
			s.logger.Info("Triggering scheduled job", "profile_id", job.ProfileID, "kind", key.kind)
			if s.onTrigger != nil {
				s.onTrigger(job.ProfileID, key.kind)
			}
		})
		if err != nil {
			return fmt.Errorf("schedule profile %s (%s): %w", job.ProfileID, key.kind, err)
		}

		if existing, ok := s.jobs[key]; ok {
			s.cron.Remove(existing.entryID)
		}
		s.jobs[key] = scheduledJob{
			entryID:  entryID,
			schedule: job.Schedule,
			parsed:   parsedSchedules[key],
		}
		s.logger.Info("Scheduled", "profile_id", job.ProfileID, "kind", key.kind, "schedule", job.Schedule)
	}

	return nil
}

// RemoveJob unschedules every kind for one profile.
func (s *Scheduler) RemoveJob(profileID pgtype.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, existing := range s.jobs {
		if key.profileID == profileID {
			s.cron.Remove(existing.entryID)
			delete(s.jobs, key)
		}
	}
}

func (s *Scheduler) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, existing := range s.jobs {
		s.cron.Remove(existing.entryID)
		delete(s.jobs, key)
	}
}

// ActiveJobs returns the number of scheduled entries.
func (s *Scheduler) ActiveJobs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs)
}

// NextRun returns the next execution time for a profile and kind, if it is
// scheduled.
func (s *Scheduler) NextRun(profileID pgtype.UUID, kind Kind) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == "" {
		kind = KindBackup
	}
	job, ok := s.jobs[jobKey{profileID: profileID, kind: kind}]
	if !ok || job.parsed == nil {
		return time.Time{}, false
	}
	next := job.parsed.Next(time.Now())
	if next.IsZero() {
		return time.Time{}, false
	}
	return next, true
}

// NextRunAny returns the earliest next run across both kinds for a profile.
func (s *Scheduler) NextRunAny(profileID pgtype.UUID) (time.Time, bool) {
	var next time.Time
	found := false
	for _, kind := range []Kind{KindBackup, KindDrill} {
		if at, ok := s.NextRun(profileID, kind); ok && (!found || at.Before(next)) {
			next = at
			found = true
		}
	}
	return next, found
}
