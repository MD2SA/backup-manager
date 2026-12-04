package handlers

import (
	"errors"
	"net/http"

	"github.com/MD2SA/backup-manager/internal/api/dto"
	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/integrity"
	"github.com/MD2SA/backup-manager/internal/pkg/apiutil"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// Verify execution
// @Summary Queue an integrity check for a stored backup
// @Description Downloads, decrypts and re-checks the SHA-256 of every stored copy of a successful execution.
// @Description The check runs asynchronously; poll GET /executions/{id}/verifications for the result.
// @Tags executions
// @Produce json
// @Param id path string true "Execution ID"
// @Success 202 {object} dto.VerificationQueuedResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 404 {object} apiutil.ErrorResponse
// @Failure 409 {object} apiutil.ErrorResponse
// @Failure 503 {object} apiutil.ErrorResponse
// @Router /executions/{id}/verify [post]
func (h *ExecutionHandler) Verify(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid execution ID")
		return
	}

	execution, err := h.Repo.GetExecution(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.Error(w, http.StatusNotFound, "Execution not found")
			return
		}
		apiutil.InternalError(w, err)
		return
	}
	if execution.Status != string(backup.StatusSuccess) {
		apiutil.Error(w, http.StatusConflict, "Only successful executions can be verified")
		return
	}

	copies, err := h.Repo.CountExecutionStorage(r.Context(), id)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	if copies == 0 && !execution.StoragePath.Valid {
		apiutil.Error(w, http.StatusConflict, "Execution has no stored copies")
		return
	}

	if h.OnVerify == nil {
		apiutil.Error(w, http.StatusServiceUnavailable, "Integrity checks are not available")
		return
	}
	if err := h.OnVerify(id); err != nil {
		if errors.Is(err, integrity.ErrVerificationQueueFull) {
			apiutil.Error(w, http.StatusServiceUnavailable, "Verification queue is full; try again later")
			return
		}
		apiutil.InternalError(w, err)
		return
	}

	apiutil.Success(w, http.StatusAccepted, dto.VerificationQueuedResponse{
		ExecutionID: pgutil.UUIDToString(id),
		Status:      "queued",
	})
}

// List execution verifications
// @Summary List integrity check results for an execution
// @Description Returns the latest integrity check result for every stored copy of the execution.
// @Description Status can be: ok, failed, skipped. Skipped means there was nothing to compare (legacy execution without checksum), the artifact was removed by retention, or no decryption key is configured.
// @Tags executions
// @Produce json
// @Param id path string true "Execution ID"
// @Success 200 {object} dto.VerificationListResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 404 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /executions/{id}/verifications [get]
func (h *ExecutionHandler) ListVerifications(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid execution ID")
		return
	}

	if _, err := h.Repo.GetExecution(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.Error(w, http.StatusNotFound, "Execution not found")
			return
		}
		apiutil.InternalError(w, err)
		return
	}

	verifications, err := h.Repo.ListExecutionVerifications(r.Context(), id)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}

	items := make([]dto.VerificationResponse, len(verifications))
	for i, verification := range verifications {
		items[i] = dto.ToVerificationResponse(verification)
	}
	apiutil.Success(w, http.StatusOK, dto.VerificationListResponse{Items: items})
}
