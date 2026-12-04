package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/service"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestDrillHandler_TriggerAcceptsAndForwardsExecution(t *testing.T) {
	var captured service.DrillOptions
	handler := &DrillHandler{
		OnEnqueue: func(_ context.Context, _ pgtype.UUID, opts service.DrillOptions) (db.RestoreDrill, error) {
			captured = opts
			return db.RestoreDrill{ID: testUUID(), Status: "pending"}, nil
		},
	}

	rec := httptest.NewRecorder()
	body := `{"execution_id":"11111111-1111-4111-8111-111111111111","reset_baseline":true}`
	req := httptest.NewRequest(http.MethodPost, "/profiles/22222222-2222-4222-8222-222222222222/drill", strings.NewReader(body))
	router := chi.NewRouter()
	router.Post("/profiles/{id}/drill", handler.Trigger)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	if !captured.ExecutionID.Valid {
		t.Fatal("execution_id was not forwarded")
	}
	if !captured.ResetBaseline {
		t.Fatal("reset_baseline was not forwarded")
	}
	if rec.Header().Get("Location") == "" {
		t.Error("Location header is missing")
	}
}

func TestDrillHandler_TriggerRejectsInvalidProfile(t *testing.T) {
	handler := &DrillHandler{
		OnEnqueue: func(context.Context, pgtype.UUID, service.DrillOptions) (db.RestoreDrill, error) {
			t.Fatal("OnEnqueue must not be called")
			return db.RestoreDrill{}, nil
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/profiles/not-a-uuid/drill", strings.NewReader(`{}`))
	router := chi.NewRouter()
	router.Post("/profiles/{id}/drill", handler.Trigger)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestDrillHandler_ConflictMapsTo409(t *testing.T) {
	handler := &DrillHandler{
		OnEnqueue: func(context.Context, pgtype.UUID, service.DrillOptions) (db.RestoreDrill, error) {
			return db.RestoreDrill{}, service.ErrDrillConflict
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/profiles/22222222-2222-4222-8222-222222222222/drill", strings.NewReader(`{}`))
	router := chi.NewRouter()
	router.Post("/profiles/{id}/drill", handler.Trigger)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDrillHandler_NoBackupMapsTo409(t *testing.T) {
	handler := &DrillHandler{
		OnEnqueue: func(context.Context, pgtype.UUID, service.DrillOptions) (db.RestoreDrill, error) {
			return db.RestoreDrill{}, service.ErrDrillNoBackup
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/profiles/22222222-2222-4222-8222-222222222222/drill", strings.NewReader(`{}`))
	router := chi.NewRouter()
	router.Post("/profiles/{id}/drill", handler.Trigger)
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}
