package integrity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/metrics"
	"github.com/MD2SA/backup-manager/internal/notification"
	appcrypto "github.com/MD2SA/backup-manager/internal/pkg/crypto"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/storage"
	"github.com/MD2SA/backup-manager/internal/storage/local"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type fakeIntegrityStore struct {
	mu            sync.Mutex
	executions    map[pgtype.UUID]db.Execution
	profiles      map[pgtype.UUID]repository.ProfileFull
	storage       map[pgtype.UUID][]db.ExecutionStorage
	verifications map[string]db.ExecutionVerification
	candidates    []db.Execution
}

func newFakeStore() *fakeIntegrityStore {
	return &fakeIntegrityStore{
		executions:    make(map[pgtype.UUID]db.Execution),
		profiles:      make(map[pgtype.UUID]repository.ProfileFull),
		storage:       make(map[pgtype.UUID][]db.ExecutionStorage),
		verifications: make(map[string]db.ExecutionVerification),
	}
}

func verificationKey(executionID, providerID pgtype.UUID) string {
	return fmt.Sprintf("%x/%x", executionID.Bytes, providerID.Bytes)
}

func (s *fakeIntegrityStore) GetExecution(_ context.Context, id pgtype.UUID) (db.Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	execution, ok := s.executions[id]
	if !ok {
		return db.Execution{}, pgx.ErrNoRows
	}
	return execution, nil
}

func (s *fakeIntegrityStore) ListExecutionsByProfile(_ context.Context, profileID pgtype.UUID) ([]db.Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.Execution
	for _, execution := range s.executions {
		if execution.ProfileID == profileID {
			out = append(out, execution)
		}
	}
	return out, nil
}

func (s *fakeIntegrityStore) ListExecutionStorage(_ context.Context, executionID pgtype.UUID) ([]db.ExecutionStorage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.ExecutionStorage(nil), s.storage[executionID]...), nil
}

func (s *fakeIntegrityStore) GetProfile(_ context.Context, id pgtype.UUID) (repository.ProfileFull, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profile, ok := s.profiles[id]
	if !ok {
		return repository.ProfileFull{}, pgx.ErrNoRows
	}
	return profile, nil
}

func (s *fakeIntegrityStore) GetExecutionVerification(_ context.Context, arg db.GetExecutionVerificationParams) (db.ExecutionVerification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	verification, ok := s.verifications[verificationKey(arg.ExecutionID, arg.ProviderID)]
	if !ok {
		return db.ExecutionVerification{}, pgx.ErrNoRows
	}
	return verification, nil
}

func (s *fakeIntegrityStore) UpsertExecutionVerification(_ context.Context, arg db.UpsertExecutionVerificationParams) (db.ExecutionVerification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	verification := db.ExecutionVerification{
		ExecutionID:      arg.ExecutionID,
		ProviderID:       arg.ProviderID,
		Status:           arg.Status,
		ChecksumVerified: arg.ChecksumVerified,
		CheckedAt:        pgtype.Timestamptz{Time: time.Now(), Valid: true},
		DurationMs:       arg.DurationMs,
		ErrorMessage:     arg.ErrorMessage,
	}
	s.verifications[verificationKey(arg.ExecutionID, arg.ProviderID)] = verification
	return verification, nil
}

func (s *fakeIntegrityStore) ListVerificationCandidates(_ context.Context, _ db.ListVerificationCandidatesParams) ([]db.Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.Execution(nil), s.candidates...), nil
}

func (s *fakeIntegrityStore) removeStorage(executionID, providerID pgtype.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []db.ExecutionStorage
	for _, record := range s.storage[executionID] {
		if record.ProviderID != providerID {
			kept = append(kept, record)
		}
	}
	s.storage[executionID] = kept
}

type fakeResolver struct {
	provider storage.StorageProvider
	err      error
}

func (r *fakeResolver) ResolveStorageProvider(_ context.Context, _ pgtype.UUID) (storage.StorageProvider, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.provider, nil
}

type notifierCall struct {
	event    notification.Event
	message  string
	metadata map[string]interface{}
}

type fakeNotifier struct {
	mu    sync.Mutex
	calls []notifierCall
}

func (n *fakeNotifier) All(_ context.Context, _ []pgtype.UUID, event notification.Event, message string, metadata map[string]interface{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, notifierCall{event: event, message: message, metadata: metadata})
}

func (n *fakeNotifier) callsSnapshot() []notifierCall {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]notifierCall(nil), n.calls...)
}

type testFixture struct {
	checker    *Checker
	store      *fakeIntegrityStore
	notifier   *fakeNotifier
	execution  db.Execution
	providerID pgtype.UUID
	root       string
}

func newTestFixture(t *testing.T, content []byte, checksum string) *testFixture {
	t.Helper()

	root := t.TempDir()
	provider, err := local.New(root)
	if err != nil {
		t.Fatalf("local provider: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "profiles", "backup.sql.gz"), content, 0o644); err != nil {
		t.Fatal(err)
	}

	profileID := pgutil.NewUUID()
	providerID := pgutil.NewUUID()
	notificationID := pgutil.NewUUID()
	executionID := pgutil.NewUUID()

	execution := db.Execution{
		ID:          executionID,
		ProfileID:   profileID,
		Status:      "success",
		StoragePath: pgutil.ToText("profiles/backup.sql.gz"),
		CreatedAt:   pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}
	if checksum != "" {
		execution.Checksum = pgutil.ToText(checksum)
	}

	store := newFakeStore()
	store.executions[executionID] = execution
	store.profiles[profileID] = repository.ProfileFull{
		Profile: db.Profile{
			ID:      profileID,
			Name:    "test-profile",
			Enabled: true,
		},
		StorageProviderIDs:      []pgtype.UUID{providerID},
		NotificationProviderIDs: []pgtype.UUID{notificationID},
	}
	store.storage[executionID] = []db.ExecutionStorage{{
		ExecutionID: executionID,
		ProviderID:  providerID,
		StoragePath: "profiles/backup.sql.gz",
	}}
	store.candidates = []db.Execution{execution}

	notifier := &fakeNotifier{}
	cfg := config.Config{
		TempDir:                t.TempDir(),
		IntegritySampleSize:    3,
		IntegrityRecheckAfter:  time.Hour,
		IntegrityTimeout:       10 * time.Second,
		IntegrityChecksEnabled: true,
	}
	checker := NewChecker(slog.New(slog.NewTextHandler(io.Discard, nil)), store, &fakeResolver{provider: provider}, notifier, metrics.New(), cfg)

	return &testFixture{
		checker:    checker,
		store:      store,
		notifier:   notifier,
		execution:  execution,
		providerID: providerID,
		root:       root,
	}
}

func TestCheckerPassesWhenChecksumMatches(t *testing.T) {
	content := []byte("backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusOK {
		t.Fatalf("status = %q, want ok (%s)", verification.Status, verification.ErrorMessage.String)
	}
	if !verification.ChecksumVerified {
		t.Error("checksum_verified should be true")
	}
	if calls := fixture.notifier.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("unexpected notifications: %+v", calls)
	}
}

func TestCheckerFailsOnChecksumMismatchAndNotifiesOnce(t *testing.T) {
	content := []byte("backup payload")
	other := sha256.Sum256([]byte("different payload"))
	fixture := newTestFixture(t, content, hex.EncodeToString(other[:]))

	for i := 0; i < 2; i++ {
		if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
			t.Fatalf("checkExecution: %v", err)
		}
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusFailed {
		t.Fatalf("status = %q, want failed", verification.Status)
	}
	if !strings.Contains(verification.ErrorMessage.String, "checksum mismatch") {
		t.Fatalf("error message = %q", verification.ErrorMessage.String)
	}

	calls := fixture.notifier.callsSnapshot()
	if len(calls) != 1 {
		t.Fatalf("notifications = %d, want 1 (transition only)", len(calls))
	}
	if calls[0].event != notification.EventVerificationFailed {
		t.Errorf("event = %q", calls[0].event)
	}
}

func TestCheckerFailsWhenArtifactIsMissing(t *testing.T) {
	content := []byte("backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))
	if err := os.Remove(filepath.Join(fixture.root, "profiles", "backup.sql.gz")); err != nil {
		t.Fatal(err)
	}

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusFailed {
		t.Fatalf("status = %q, want failed", verification.Status)
	}
	if len(fixture.notifier.callsSnapshot()) != 1 {
		t.Error("expected one failure notification")
	}
}

func TestCheckerSkipsLegacyExecutionWithoutChecksum(t *testing.T) {
	fixture := newTestFixture(t, []byte("legacy payload"), "")

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusSkipped {
		t.Fatalf("status = %q, want skipped", verification.Status)
	}
	if verification.ChecksumVerified {
		t.Error("checksum_verified should be false")
	}
	if calls := fixture.notifier.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("unexpected notifications: %+v", calls)
	}
}

func TestCheckerSkipsEncryptedArtifactWithoutKey(t *testing.T) {
	content := []byte("encrypted payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	fixture.execution.IsEncrypted = true
	fixture.store.executions[fixture.execution.ID] = fixture.execution
	fixture.checker.providers = &fakeResolver{err: errors.New("provider must not be resolved")}

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusSkipped {
		t.Fatalf("status = %q, want skipped", verification.Status)
	}
	if !strings.Contains(verification.ErrorMessage.String, "decryption key") {
		t.Fatalf("error message = %q", verification.ErrorMessage.String)
	}
	if calls := fixture.notifier.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("unexpected notifications: %+v", calls)
	}
}

func TestCheckerDecryptsAndVerifiesEncryptedArtifact(t *testing.T) {
	content := []byte("encrypted backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	publicKey, privateKey, err := appcrypto.GenerateX25519KeyPair()
	if err != nil {
		t.Fatalf("generate keypair: %v", err)
	}
	plain := filepath.Join(t.TempDir(), "plain.sql")
	if err := os.WriteFile(plain, content, 0o600); err != nil {
		t.Fatal(err)
	}
	encrypted := filepath.Join(fixture.root, "profiles", "backup.sql.gz")
	if err := appcrypto.EncryptWithAge(plain, encrypted, publicKey); err != nil {
		t.Fatalf("encrypt artifact: %v", err)
	}

	fixture.execution.IsEncrypted = true
	fixture.store.executions[fixture.execution.ID] = fixture.execution
	fixture.checker.cfg.AgePrivateKey = privateKey

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusOK || !verification.ChecksumVerified {
		t.Fatalf("unexpected verification: %+v", verification)
	}
}

type pruningProvider struct {
	storage.StorageProvider
	store      *fakeIntegrityStore
	execution  pgtype.UUID
	providerID pgtype.UUID
}

func (p *pruningProvider) Download(_ context.Context, _ string) (io.ReadCloser, error) {
	p.store.removeStorage(p.execution, p.providerID)
	return nil, errors.New("object not found")
}

func TestCheckerSkipsCopyRemovedDuringCheck(t *testing.T) {
	content := []byte("backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	fixture.checker.providers = &fakeResolver{provider: &pruningProvider{
		store:      fixture.store,
		execution:  fixture.execution.ID,
		providerID: fixture.providerID,
	}}

	if err := fixture.checker.checkExecution(context.Background(), fixture.execution.ID, true); err != nil {
		t.Fatalf("checkExecution: %v", err)
	}

	verification, err := fixture.store.GetExecutionVerification(context.Background(), db.GetExecutionVerificationParams{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
	})
	if err != nil {
		t.Fatalf("verification: %v", err)
	}
	if verification.Status != VerificationStatusSkipped {
		t.Fatalf("status = %q, want skipped", verification.Status)
	}
	if calls := fixture.notifier.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("unexpected notifications: %+v", calls)
	}
}

func TestScheduledPassSkipsRecentlyCheckedCopies(t *testing.T) {
	content := []byte("backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	// Make the download fail. If the scheduled pass ignores the recent result,
	// the verification would flip to failed.
	if err := os.Remove(filepath.Join(fixture.root, "profiles", "backup.sql.gz")); err != nil {
		t.Fatal(err)
	}
	key := verificationKey(fixture.execution.ID, fixture.providerID)
	fixture.store.verifications[key] = db.ExecutionVerification{
		ExecutionID:      fixture.execution.ID,
		ProviderID:       fixture.providerID,
		Status:           VerificationStatusOK,
		ChecksumVerified: true,
		CheckedAt:        pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}

	fixture.checker.runScheduled(context.Background())

	verification := fixture.store.verifications[key]
	if verification.Status != VerificationStatusOK {
		t.Fatalf("status = %q, want ok (recent check should be skipped)", verification.Status)
	}
}

func TestScheduledPassRetriesFailedCopies(t *testing.T) {
	content := []byte("backup payload")
	sum := sha256.Sum256(content)
	fixture := newTestFixture(t, content, hex.EncodeToString(sum[:]))

	key := verificationKey(fixture.execution.ID, fixture.providerID)
	fixture.store.verifications[key] = db.ExecutionVerification{
		ExecutionID: fixture.execution.ID,
		ProviderID:  fixture.providerID,
		Status:      VerificationStatusFailed,
		CheckedAt:   pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}

	fixture.checker.runScheduled(context.Background())

	verification := fixture.store.verifications[key]
	if verification.Status != VerificationStatusOK {
		t.Fatalf("status = %q, want ok (failed copies are retried)", verification.Status)
	}
}

func TestEnqueueRejectsFullQueue(t *testing.T) {
	fixture := newTestFixture(t, []byte("payload"), "")
	fixture.checker.queue = make(chan pgtype.UUID)

	if err := fixture.checker.Enqueue(fixture.execution.ID); !errors.Is(err, ErrVerificationQueueFull) {
		t.Fatalf("error = %v, want ErrVerificationQueueFull", err)
	}
}
