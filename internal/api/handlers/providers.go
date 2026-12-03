package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/MD2SA/backup-manager/internal/api/dto"
	"github.com/MD2SA/backup-manager/internal/pagination"
	"github.com/MD2SA/backup-manager/internal/pkg/apiutil"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/go-chi/chi/v5"
)

type ProviderHandler struct {
	Repo repository.Repository
}

// List storage providers
// @Summary List all storage providers
// @Description Get a list of all configured storage providers.
// @Description The 'config' field varies by 'type':
// @Description - 'local': Use {"path": "/tmp/backups"} to define the base directory on the server.
// @Description - 's3': Use {"region": "us-east-1", "bucket": "my-backups", "access_key": "...", "secret_key": "...", "session_token": "...", "endpoint": "https://minio:9000", "force_path_style": true, "use_ssl": true} for AWS S3 or compatible storage. Set "use_aws_default_credentials": true, with no keys, to use the AWS SDK default credential chain (IAM roles, IRSA, SSO or environment credentials).
// @Tags storage-providers
// @Produce json
// @Param limit query int false "Page size (default 50, max 200)"
// @Param cursor query string false "Opaque next cursor"
// @Success 200 {object} dto.StorageProviderPage
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /storage-providers [get]
func (h *ProviderHandler) ListStorage(w http.ResponseWriter, r *http.Request) {
	pageReq, err := pagination.ParseRequest(r)
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	cursorName, cursorID, hasCursor, err := pagination.ParseNameCursor(pageReq.Cursor, "storage_providers")
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.ListStorageProvidersPageParams{PageLimit: pageReq.Limit + 1}
	if hasCursor {
		params.CursorName = pgutil.ToText(cursorName)
		params.CursorID = cursorID
	}
	providers, err := h.Repo.ListStorageProvidersPage(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	providers, hasMore := pagination.TrimPage(providers, pageReq.Limit)

	res := make([]dto.StorageProviderResponse, len(providers))
	for i, p := range providers {
		res[i] = dto.ToStorageProviderResponse(p)
	}
	next := ""
	if hasMore && len(providers) > 0 {
		last := providers[len(providers)-1]
		next = pagination.NameCursor("storage_providers", last.Name, last.ID)
	}
	pagination.SetNextLink(w, r, next)
	apiutil.Success(w, http.StatusOK, dto.StorageProviderPage{Items: res, NextCursor: next, HasMore: hasMore})
}

// Create storage provider
// @Summary Create a new storage provider
// @Description Configure a new storage destination for backups.
// @Description You must specify a 'type' and its corresponding 'config' object:
// @Description - 'local': Base directory for storing backups locally. Requires 'path'.
// @Description - 's3': AWS S3 or compatible storage. Requires 'region' and 'bucket'. Provide 'access_key' and 'secret_key' together, optionally with 'session_token'. For AWS IAM roles, IRSA or SSO set 'use_aws_default_credentials' to true and provide no keys.
// @Tags storage-providers
// @Accept json
// @Produce json
// @Param provider body dto.StorageProviderRequest true "Storage provider configuration"
// @Success 201 {object} dto.StorageProviderResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /storage-providers [post]
func (h *ProviderHandler) CreateStorage(w http.ResponseWriter, r *http.Request) {
	var req dto.StorageProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := req.Validate(); err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.CreateStorageProviderParams{
		Name:   req.Name,
		Type:   req.Type,
		Config: req.Config,
	}

	provider, err := h.Repo.CreateStorageProvider(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusCreated, dto.ToStorageProviderResponse(provider))
}

// Update storage provider
// @Summary Update an existing storage provider
// @Description Update a storage provider's configuration by ID.
// @Description Ensure the 'config' object matches the 'type':
// @Description - 'local': {"path": "/tmp/backups"}
// @Description - 's3': {"region": "us-east-1", "bucket": "my-backups", "access_key": "...", "secret_key": "...", "session_token": "...", "endpoint": "https://minio:9000", "force_path_style": true, "use_ssl": true}. Set "use_aws_default_credentials": true with no keys for AWS IAM roles, IRSA or SSO.
// @Tags storage-providers
// @Accept json
// @Produce json
// @Param id path string true "Provider ID"
// @Param provider body dto.StorageProviderRequest true "Updated configuration"
// @Success 200 {object} dto.StorageProviderResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /storage-providers/{id} [put]
func (h *ProviderHandler) UpdateStorage(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	var req dto.StorageProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := req.Validate(); err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	// Preserve secret values when the client sends back masked placeholders.
	if existing, exErr := h.Repo.GetStorageProvider(r.Context(), id); exErr == nil {
		var incoming, existingMap map[string]any
		if json.Unmarshal(req.Config, &incoming) == nil && json.Unmarshal(existing.Config, &existingMap) == nil {
			merged := dto.MergeProviderSecrets(incoming, existingMap, req.Type)
			mergedBytes, err := json.Marshal(merged)
			if err == nil {
				req.Config = mergedBytes
			}
		}
	}

	params := db.UpdateStorageProviderParams{
		ID:     id,
		Name:   req.Name,
		Type:   req.Type,
		Config: req.Config,
	}

	provider, err := h.Repo.UpdateStorageProvider(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusOK, dto.ToStorageProviderResponse(provider))
}

// Delete storage provider
// @Summary Delete a storage provider
// @Description Remove a storage provider configuration
// @Tags storage-providers
// @Param id path string true "Provider ID"
// @Success 204 "No Content"
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /storage-providers/{id} [delete]
func (h *ProviderHandler) DeleteStorage(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	if err := h.Repo.DeleteStorageProvider(r.Context(), id); err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusNoContent, nil)
}

// List notification providers
// @Summary List all notification providers
// @Description Get a list of all configured notification providers.
// @Description The 'config' field varies by 'type':
// @Description - 'discord': Requires {"webhook_url": "https://discord.com/api/webhooks/..."} to send alerts to a Discord channel.
// @Tags notification-providers
// @Produce json
// @Param limit query int false "Page size (default 50, max 200)"
// @Param cursor query string false "Opaque next cursor"
// @Success 200 {object} dto.NotificationProviderPage
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /notification-providers [get]
func (h *ProviderHandler) ListNotification(w http.ResponseWriter, r *http.Request) {
	pageReq, err := pagination.ParseRequest(r)
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	cursorName, cursorID, hasCursor, err := pagination.ParseNameCursor(pageReq.Cursor, "notification_providers")
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.ListNotificationProvidersPageParams{PageLimit: pageReq.Limit + 1}
	if hasCursor {
		params.CursorName = pgutil.ToText(cursorName)
		params.CursorID = cursorID
	}
	providers, err := h.Repo.ListNotificationProvidersPage(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	providers, hasMore := pagination.TrimPage(providers, pageReq.Limit)

	res := make([]dto.NotificationProviderResponse, len(providers))
	for i, p := range providers {
		res[i] = dto.ToNotificationProviderResponse(p)
	}
	next := ""
	if hasMore && len(providers) > 0 {
		last := providers[len(providers)-1]
		next = pagination.NameCursor("notification_providers", last.Name, last.ID)
	}
	pagination.SetNextLink(w, r, next)
	apiutil.Success(w, http.StatusOK, dto.NotificationProviderPage{Items: res, NextCursor: next, HasMore: hasMore})
}

// Create notification provider
// @Summary Create a new notification provider
// @Description Configure a new destination for backup alerts.
// @Description You must specify a 'type' and its corresponding 'config' object:
// @Description - 'discord': Requires 'webhook_url' in the config object.
// @Tags notification-providers
// @Accept json
// @Produce json
// @Param provider body dto.NotificationProviderRequest true "Notification provider configuration"
// @Success 201 {object} dto.NotificationProviderResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /notification-providers [post]
func (h *ProviderHandler) CreateNotification(w http.ResponseWriter, r *http.Request) {
	var req dto.NotificationProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := req.Validate(); err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	params := db.CreateNotificationProviderParams{
		Name:   req.Name,
		Type:   req.Type,
		Config: req.Config,
	}

	provider, err := h.Repo.CreateNotificationProvider(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusCreated, dto.ToNotificationProviderResponse(provider))
}

// Update notification provider
// @Summary Update an existing notification provider
// @Description Update a notification provider's configuration by ID.
// @Description Ensure the 'config' object matches the 'type':
// @Description - 'discord': {"webhook_url": "https://discord.com/api/webhooks/..."}
// @Tags notification-providers
// @Accept json
// @Produce json
// @Param id path string true "Provider ID"
// @Param provider body dto.NotificationProviderRequest true "Updated configuration"
// @Success 200 {object} dto.NotificationProviderResponse
// @Failure 400 {object} apiutil.ErrorResponse
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /notification-providers/{id} [put]
func (h *ProviderHandler) UpdateNotification(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	var req dto.NotificationProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := req.Validate(); err != nil {
		apiutil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	// Preserve secret values when the client sends back masked placeholders.
	if existing, exErr := h.Repo.GetNotificationProvider(r.Context(), id); exErr == nil {
		var incoming, existingMap map[string]any
		if json.Unmarshal(req.Config, &incoming) == nil && json.Unmarshal(existing.Config, &existingMap) == nil {
			merged := dto.MergeProviderSecrets(incoming, existingMap, req.Type)
			mergedBytes, err := json.Marshal(merged)
			if err == nil {
				req.Config = mergedBytes
			}
		}
	}

	params := db.UpdateNotificationProviderParams{
		ID:     id,
		Name:   req.Name,
		Type:   req.Type,
		Config: req.Config,
	}

	provider, err := h.Repo.UpdateNotificationProvider(r.Context(), params)
	if err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusOK, dto.ToNotificationProviderResponse(provider))
}

// Delete notification provider
// @Summary Delete a notification provider
// @Description Remove a notification provider configuration
// @Tags notification-providers
// @Param id path string true "Provider ID"
// @Success 204 "No Content"
// @Failure 500 {object} apiutil.ErrorResponse
// @Router /notification-providers/{id} [delete]
func (h *ProviderHandler) DeleteNotification(w http.ResponseWriter, r *http.Request) {
	id, err := pgutil.ParseUUID(chi.URLParam(r, "id"))
	if err != nil {
		apiutil.Error(w, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	if err := h.Repo.DeleteNotificationProvider(r.Context(), id); err != nil {
		apiutil.InternalError(w, err)
		return
	}
	apiutil.Success(w, http.StatusNoContent, nil)
}
