package dto

import (
	"encoding/json"
	"time"

	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/pkg/validator"
	"github.com/MD2SA/backup-manager/internal/repository/db"
)

type DrillRequest struct {
	ExecutionID   string `json:"execution_id,omitempty" validate:"omitempty,uuid4"`
	ResetBaseline bool   `json:"reset_baseline"`
}

func (r *DrillRequest) Validate() error {
	return validator.Get().Struct(r)
}

type DrillResponse struct {
	ID                string     `json:"id"`
	ProfileID         string     `json:"profile_id"`
	ExecutionID       string     `json:"execution_id"`
	Status            string     `json:"status"`
	RequestID         string     `json:"request_id,omitempty"`
	ResetBaseline     bool       `json:"reset_baseline"`
	DatabaseName      string     `json:"database_name,omitempty"`
	RequestedByUserID string     `json:"requested_by_user_id,omitempty"`
	RequestedByKeyID  string     `json:"requested_by_key_id,omitempty"`
	StartedAt         *time.Time `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at"`
	Duration          string     `json:"duration"`
	TableCount        int32      `json:"table_count"`
	RowCount          int64      `json:"row_count"`
	Checks            any        `json:"checks"`
	TableCounts       any        `json:"table_counts"`
	ErrorMessage      string     `json:"error_message,omitempty"`
	Logs              any        `json:"logs" swaggertype:"array,string"`
	CreatedAt         time.Time  `json:"created_at"`
}

func ToDrillResponse(d db.RestoreDrill) DrillResponse {
	var checks, tableCounts, logs any
	if len(d.Checks) > 0 {
		_ = json.Unmarshal(d.Checks, &checks)
	}
	if len(d.TableCounts) > 0 {
		_ = json.Unmarshal(d.TableCounts, &tableCounts)
	}
	if len(d.Logs) > 0 {
		_ = json.Unmarshal(d.Logs, &logs)
	}

	return DrillResponse{
		ID:                pgutil.UUIDToString(d.ID),
		ProfileID:         pgutil.UUIDToString(d.ProfileID),
		ExecutionID:       pgutil.UUIDToString(d.ExecutionID),
		Status:            d.Status,
		RequestID:         d.RequestID,
		ResetBaseline:     d.ResetBaseline,
		DatabaseName:      d.DatabaseName,
		RequestedByUserID: pgutil.UUIDToString(d.RequestedByUserID),
		RequestedByKeyID:  pgutil.UUIDToString(d.RequestedByKeyID),
		StartedAt:         timestamptzPtr(d.StartedAt),
		FinishedAt:        timestamptzPtr(d.FinishedAt),
		Duration:          pgutil.IntervalToString(d.Duration),
		TableCount:        d.TableCount,
		RowCount:          d.RowCount,
		Checks:            checks,
		TableCounts:       tableCounts,
		ErrorMessage:      d.ErrorMessage.String,
		Logs:              logs,
		CreatedAt:         d.CreatedAt.Time,
	}
}

type DrillPage struct {
	Items      []DrillResponse `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
	HasMore    bool            `json:"has_more"`
}
