package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// providerRepo implements only the lookup used by the test endpoint.
type providerRepo struct {
	repository.Repository
	provider db.StorageProvider
	err      error
}

func (r providerRepo) GetStorageProvider(context.Context, pgtype.UUID) (db.StorageProvider, error) {
	return r.provider, r.err
}

func runTest(t *testing.T, handler *ProviderHandler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/storage-providers/11111111-1111-4111-8111-111111111111/test", nil)
	router := chi.NewRouter()
	router.Post("/storage-providers/{id}/test", handler.TestStorage)
	router.ServeHTTP(rec, req)
	return rec
}

func TestProviderTestEndpointReportsSuccess(t *testing.T) {
	handler := &ProviderHandler{
		Repo:         providerRepo{provider: db.StorageProvider{Name: "p"}},
		ProbeStorage: func(context.Context, pgtype.UUID) error { return nil },
	}
	rec := runTest(t, handler)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestProviderTestEndpointReportsFailureAs502(t *testing.T) {
	handler := &ProviderHandler{
		Repo:         providerRepo{provider: db.StorageProvider{Name: "p"}},
		ProbeStorage: func(context.Context, pgtype.UUID) error { return errors.New("host key mismatch") },
	}
	rec := runTest(t, handler)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "host key mismatch") {
		t.Fatalf("failure message missing from body: %s", rec.Body.String())
	}
}

func TestProviderTestEndpointUnknownProvider(t *testing.T) {
	handler := &ProviderHandler{
		Repo:         providerRepo{err: pgx.ErrNoRows},
		ProbeStorage: func(context.Context, pgtype.UUID) error { t.Fatal("probe must not run"); return nil },
	}
	rec := runTest(t, handler)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
