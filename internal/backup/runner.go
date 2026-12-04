package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5/pgtype"
)

var (
	ErrTaskAlreadyQueued = errors.New("task is already queued or running")
	ErrQueueFull         = errors.New("task queue is full")
)

// TaskKind distinguishes the work a queued task performs. Backups and drills
// share one serial worker so a drill never competes with a dump for the target
// server.
type TaskKind string

const (
	TaskBackup TaskKind = "backup"
	TaskDrill  TaskKind = "drill"
)

type Task struct {
	Kind TaskKind
	// ID identifies the work: a profile ID for backups, a drill row ID for
	// drills.
	ID        pgtype.UUID
	ProfileID pgtype.UUID
}

func (t Task) String() string {
	return fmt.Sprintf("%s/%s", t.Kind, t.ID)
}

func (t Task) key() Task {
	return Task{Kind: t.Kind, ID: t.ID}
}

// Runner executes backups and drills serially but accepts different profiles
// in its queue. This lets several enabled profiles be scheduled close together
// without dropping triggers.
type Runner struct {
	logger   *slog.Logger
	queue    chan Task
	executor func(ctx context.Context, task Task) error

	mu      sync.Mutex
	pending map[Task]struct{}
	wg      sync.WaitGroup
}

func NewRunner(logger *slog.Logger, executor func(ctx context.Context, task Task) error) *Runner {
	return &Runner{
		logger:   logger,
		queue:    make(chan Task, 100),
		executor: executor,
		pending:  make(map[Task]struct{}),
	}
}

func (r *Runner) Start(ctx context.Context) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case task := <-r.queue:
				r.logger.Info("Processing task", "kind", task.Kind, "id", task.ID, "profile_id", task.ProfileID)
				if err := r.executor(ctx, task); err != nil {
					r.logger.Error("Task failed", "kind", task.Kind, "id", task.ID, "profile_id", task.ProfileID, "error", err)
				}
				r.mu.Lock()
				delete(r.pending, task.key())
				r.mu.Unlock()
			}
		}
	}()
}

// Depth returns queued plus running tasks.
func (r *Runner) Depth() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.queue) + len(r.pending)
}

// Wait blocks until the runner goroutine stops.
func (r *Runner) Wait() {
	r.wg.Wait()
}

// Enqueue schedules a task. Different tasks may be queued; the same task kind
// for the same profile cannot be queued twice while pending or running.
func (r *Runner) Enqueue(task Task) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := task.key()
	if _, exists := r.pending[key]; exists {
		return fmt.Errorf("%w: %s", ErrTaskAlreadyQueued, task)
	}
	select {
	case r.queue <- task:
		r.pending[key] = struct{}{}
		return nil
	default:
		return ErrQueueFull
	}
}
