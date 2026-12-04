package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MD2SA/backup-manager/internal/integrity"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type verificationRepoStub struct {
	repository.Repository
	execution     db.Execution
	executionErr  error
	copies        int64
	verifications []db.ExecutionVerification
}

func (s *verificationRepoStub) GetExecution(_ context.Context, _ pgtype.UUID) (db.Execution, error) {
	if s.executionErr != nil {
		return db.Execution{}, s.executionErr
	}
	return s.execution, nil
}

func (s *verificationRepoStub) CountExecutionStorage(_ context.Context, _ pgtype.UUID) (int64, error) {
	return s.copies, nil
}

func (s *verificationRepoStub) ListExecutionVerifications(_ context.Context, _ pgtype.UUID) ([]db.ExecutionVerification, error) {
	return s.verifications, nil
}

func newVerifyRouter(handler *ExecutionHandler) *chi.Mux {
	router := chi.NewRouter()
	router.Post("/executions/{id}/verify", handler.Verify)
	router.Get("/executions/{id}/verifications", handler.ListVerifications)
	return router
}

func TestVerifyHandlerQueuesCheck(t *testing.T) {
	var queued pgtype.UUID
	handler := &ExecutionHandler{
		Repo: &verificationRepoStub{
			execution: db.Execution{Status: "success"},
			copies:    1,
		},
		OnVerify: func(id pgtype.UUID) error {
			queued = id
			return nil
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/executions/11111111-1111-4111-8111-111111111111/verify", nil)
	newVerifyRouter(handler).ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	if !queued.Valid {
		t.Fatal("OnVerify was not called")
	}
}

func TestVerifyHandlerRejectsNonSuccessfulExecution(t *testing.T) {
	called := false
	handler := &ExecutionHandler{
		Repo: &verificationRepoStub{
			execution: db.Execution{Status: "failed"},
			copies:    1,
		},
		OnVerify: func(pgtype.UUID) error {
			called = true
			return nil
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/executions/11111111-1111-4111-8111-111111111111/verify", nil)
	newVerifyRouter(handler).ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	if called {
		t.Fatal("OnVerify must not be called")
	}
}

func TestVerifyHandlerReturnsNotFound(t *testing.T) {
	handler := &ExecutionHandler{
		Repo: &verificationRepoStub{executionErr: pgx.ErrNoRows},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/executions/11111111-1111-4111-8111-111111111111/verify", nil)
	newVerifyRouter(handler).ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestVerifyHandlerQueueFull(t *testing.T) {
	handler := &ExecutionHandler{
		Repo: &verificationRepoStub{
			execution: db.Execution{Status: "success"},
			copies:    1,
		},
		OnVerify: func(pgtype.UUID) error {
			return integrity.ErrVerificationQueueFull
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/executions/11111111-1111-4111-8111-111111111111/verify", nil)
	newVerifyRouter(handler).ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
}

func TestListVerificationsHandler(t *testing.T) {
	checkedAt := time.Now().Round(time.Second)
	handler := &ExecutionHandler{
		Repo: &verificationRepoStub{
			execution: db.Execution{Status: "success"},
			verifications: []db.ExecutionVerification{{
				Status:           "ok",
				ChecksumVerified: true,
				CheckedAt:        pgtype.Timestamptz{Time: checkedAt, Valid: true},
				DurationMs:       2500,
			}},
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/executions/11111111-1111-4111-8111-111111111111/verifications", nil)
	newVerifyRouter(handler).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var body struct {
		Items []struct {
			Status   string `json:"status"`
			Duration string `json:"duration"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(body.Items))
	}
	if body.Items[0].Status != "ok" {
		t.Errorf("status = %q", body.Items[0].Status)
	}
	if body.Items[0].Duration != "2.5s" {
		t.Errorf("duration = %q, want 2.5s", body.Items[0].Duration)
	}
}
