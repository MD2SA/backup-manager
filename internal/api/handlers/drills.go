package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/MD2SA/backup-manager/internal/api/dto"
	apimiddleware "github.com/MD2SA/backup-manager/internal/api/middleware"
	"github.com/MD2SA/backup-manager/internal/auth"
	"github.com/MD2SA/backup-manager/internal/pagination"
	"github.com/MD2SA/backup-manager/internal/pkg/apiutil"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/service"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type DrillHandler struct {
	Repo      repository.Repository
	OnEnqueue func(ctx context.Context, profileID pgtype.UUID, opts service.DrillOptions) (db.RestoreDrill, error)
}

// Trigger restore drill
// @Summary Run a restore drill now
// @Description Restore the latest successful backup of a profile into an ephemeral
// @Description database, verify its tables and row counts, and drop the database.
// @Description Pass "execution_id" to drill a specific successful execution.
// @Tags restore-drills
// @Accept json
// @Produce json
// @Param id path string true "Profile ID"
// @Param request body dto.DrillRequest false "Drill options"
// @Success 202 {object} dto.DrillResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 404 {object} apiutil.ErrorResponse
// @Failure 409 {object} apiutil.ErrorResponse
// @Failure 503 {object} apiutil.ErrorResponse
// @Router /profiles/{id}/drill [post]
func (h *DrillHandler) Trigger(w http.ResponseWriter, r *http.Request) {
	profileID, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid profile ID")
		return
	}

	var req dto.DrillRequest
	if r.Body != nil {
		if decodeErr := json.NewDecoder(r.Body).Decode(&req); decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
			apiutil.Error(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	if err := req.Validate(); err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	executionID, err := pgutil.ParseUUID(req.ExecutionID)
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid execution ID")
		return
	}

	principal, _ := auth.PrincipalFromContext(r.Context())
	row, err := h.OnEnqueue(r.Context(), profileID, service.DrillOptions{
		ExecutionID:   executionID,
		RequestID:     apimiddleware.GetRequestID(r.Context()),
		UserID:        principal.UserID,
		KeyID:         principal.KeyID,
		ResetBaseline: req.ResetBaseline,
	})
	if err != nil {
		writeDrillError(w, err)
		return
	}

	w.Header().Set("Location", "/api/v1/restore-drills/"+pgutil.UUIDToString(row.ID))
	apiutil.Success(w, http.StatusAccepted, dto.ToDrillResponse(row))
}

// Get restore drill
// @Summary Get a restore drill
// @Description Get the status, checks and logs of one restore drill.
// @Tags restore-drills
// @Produce json
// @Param id path string true "Drill ID"
// @Success 200 {object} dto.DrillResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 404 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /restore-drills/{id} [get]
func (h *DrillHandler) Get(w http.ResponseWriter, r *http.Request) {
	drillID, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid drill ID")
		return
	}

	row, err := h.Repo.GetRestoreDrill(r.Context(), drillID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.Error(w, http.StatusNotFound, "Restore drill not found")
			return
		}
		apiutil.InternalError(w, err)
		return
	}

	apiutil.Success(w, http.StatusOK, dto.ToDrillResponse(row))
}

// List restore drills
// @Summary List restore drills
// @Description Get the restore drill history across all profiles, newest first.
// @Tags restore-drills
// @Produce json
// @Param limit query int false "Page size (default 50, max 200)"
// @Param cursor query string false "Opaque next cursor"
// @Success 200 {object} dto.DrillPage
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /restore-drills [get]
func (h *DrillHandler) List(w http.ResponseWriter, r *http.Request) {
	pageReq, err := pagination.ParseRequest(r)
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	cursorTime, cursorID, hasCursor, err := pagination.ParseTimeCursor(pageReq.Cursor, "restore_drills")
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.ListRestoreDrillsPageParams{PageLimit: pageReq.Limit + 1}
	if hasCursor {
		params.CursorTime = pgutil.ToTimestamptz(cursorTime)
		params.CursorID = cursorID
	}

	rows, err := h.Repo.ListRestoreDrillsPage(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	rows, hasMore := pagination.TrimPage(rows, pageReq.Limit)
	next := ""
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		next = pagination.TimeCursor("restore_drills", last.CreatedAt.Time, last.ID)
	}
	pagination.SetNextLink(w, r, next)
	apiutil.Success(w, http.StatusOK, dto.DrillPage{
		Items:      toDrillResponses(rows),
		NextCursor: next,
		HasMore:    hasMore,
	})
}

// List restore drills for a profile
// @Summary List restore drills for a profile
// @Description Get the restore drill history of one profile, newest first.
// @Tags restore-drills
// @Produce json
// @Param id path string true "Profile ID"
// @Param limit query int false "Page size (default 50, max 200)"
// @Param cursor query string false "Opaque next cursor"
// @Success 200 {object} dto.DrillPage
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 404 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /profiles/{id}/restore-drills [get]
func (h *DrillHandler) ListByProfile(w http.ResponseWriter, r *http.Request) {
	profileID, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid profile ID")
		return
	}
	if _, err := h.Repo.GetProfile(r.Context(), profileID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.Error(w, http.StatusNotFound, "Profile not found")
			return
		}
		apiutil.InternalError(w, err)
		return
	}

	pageReq, err := pagination.ParseRequest(r)
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	cursorTime, cursorID, hasCursor, err := pagination.ParseTimeCursor(pageReq.Cursor, "profile_restore_drills")
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.ListRestoreDrillsByProfilePageParams{
		ProfileID: profileID,
		PageLimit: pageReq.Limit + 1,
	}
	if hasCursor {
		params.CursorTime = pgutil.ToTimestamptz(cursorTime)
		params.CursorID = cursorID
	}

	rows, err := h.Repo.ListRestoreDrillsByProfilePage(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	rows, hasMore := pagination.TrimPage(rows, pageReq.Limit)
	next := ""
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		next = pagination.TimeCursor("profile_restore_drills", last.CreatedAt.Time, last.ID)
	}
	pagination.SetNextLink(w, r, next)
	apiutil.Success(w, http.StatusOK, dto.DrillPage{
		Items:      toDrillResponses(rows),
		NextCursor: next,
		HasMore:    hasMore,
	})
}

func toDrillResponses(rows []db.RestoreDrill) []dto.DrillResponse {
	out := make([]dto.DrillResponse, len(rows))
	for i, row := range rows {
		out[i] = dto.ToDrillResponse(row)
	}
	return out
}

func writeDrillError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apiutil.Error(w, http.StatusNotFound, "Profile not found")
	case errors.Is(err, service.ErrDrillConflict):
		apiutil.Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrDrillNoBackup):
		apiutil.Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrDrillNoArtifact):
		apiutil.Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrDrillTargetNotConfigured):
		apiutil.Error(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, service.ErrDrillQueueFull):
		apiutil.Error(w, http.StatusServiceUnavailable, err.Error())
	default:
		apiutil.InternalError(w, err)
	}
}
