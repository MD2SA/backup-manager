package backup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func runnerID(n byte) pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{n}, Valid: true}
}

func backupTask(n byte) Task {
	id := runnerID(n)
	return Task{Kind: TaskBackup, ID: id, ProfileID: id}
}

func TestRunnerQueuesDifferentTasksSerially(t *testing.T) {
	started := make(chan Task, 2)
	release := make(chan struct{}, 2)
	runner := NewRunner(discardLogger(), func(_ context.Context, task Task) error {
		started <- task
		<-release
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	runner.Start(ctx)
	defer func() {
		cancel()
		runner.Wait()
	}()

	task1, task2 := backupTask(1), backupTask(2)
	if err := runner.Enqueue(task1); err != nil {
		t.Fatal(err)
	}
	if err := runner.Enqueue(task2); err != nil {
		t.Fatal(err)
	}

	if got := <-started; got.ID != task1.ID {
		t.Fatalf("first = %v, want %v", got.ID, task1.ID)
	}
	select {
	case got := <-started:
		t.Fatalf("second started before the first finished: %v", got.ID)
	case <-time.After(150 * time.Millisecond):
	}

	release <- struct{}{}
	if got := <-started; got.ID != task2.ID {
		t.Fatalf("second = %v, want %v", got.ID, task2.ID)
	}
	release <- struct{}{}
}

func TestRunnerRejectsDuplicateTask(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	runner := NewRunner(discardLogger(), func(context.Context, Task) error {
		started <- struct{}{}
		<-release
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	runner.Start(ctx)
	defer func() {
		cancel()
		runner.Wait()
	}()

	task := backupTask(1)
	if err := runner.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := runner.Enqueue(task); !errors.Is(err, ErrTaskAlreadyQueued) {
		t.Fatalf("expected ErrTaskAlreadyQueued, got %v", err)
	}
	close(release)
}

func TestRunnerAllowsSameProfileWithDifferentKind(t *testing.T) {
	started := make(chan Task, 2)
	release := make(chan struct{}, 2)
	runner := NewRunner(discardLogger(), func(_ context.Context, task Task) error {
		started <- task
		<-release
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	runner.Start(ctx)
	defer func() {
		cancel()
		runner.Wait()
	}()

	profileID := runnerID(1)
	if err := runner.Enqueue(Task{Kind: TaskBackup, ID: profileID, ProfileID: profileID}); err != nil {
		t.Fatal(err)
	}
	drillID := runnerID(2)
	if err := runner.Enqueue(Task{Kind: TaskDrill, ID: drillID, ProfileID: profileID}); err != nil {
		t.Fatalf("drill for the same profile should be accepted: %v", err)
	}
	<-started
	release <- struct{}{}
	<-started
	release <- struct{}{}
}

func TestRunnerQueueFull(t *testing.T) {
	runner := NewRunner(discardLogger(), func(context.Context, Task) error { return nil })
	for i := 0; i < 100; i++ {
		if err := runner.Enqueue(backupTask(byte(i + 1))); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	if err := runner.Enqueue(backupTask(101)); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}
}
