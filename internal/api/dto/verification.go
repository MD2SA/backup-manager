package dto

import (
	"time"

	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository/db"
)

// VerificationResponse is the latest integrity check result for one stored
// copy of an execution.
type VerificationResponse struct {
	ExecutionID      string    `json:"execution_id"`
	ProviderID       string    `json:"provider_id"`
	Status           string    `json:"status"`
	ChecksumVerified bool      `json:"checksum_verified"`
	CheckedAt        time.Time `json:"checked_at"`
	Duration         string    `json:"duration"`
	ErrorMessage     string    `json:"error_message,omitempty"`
}

func ToVerificationResponse(v db.ExecutionVerification) VerificationResponse {
	return VerificationResponse{
		ExecutionID:      pgutil.UUIDToString(v.ExecutionID),
		ProviderID:       pgutil.UUIDToString(v.ProviderID),
		Status:           v.Status,
		ChecksumVerified: v.ChecksumVerified,
		CheckedAt:        v.CheckedAt.Time,
		Duration:         durationMillisString(v.DurationMs),
		ErrorMessage:     v.ErrorMessage.String,
	}
}

func durationMillisString(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).String()
}

type VerificationListResponse struct {
	Items []VerificationResponse `json:"items"`
}

type VerificationQueuedResponse struct {
	ExecutionID string `json:"execution_id"`
	Status      string `json:"status"`
}
