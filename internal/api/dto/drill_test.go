package dto

import (
	"encoding/json"
	"testing"

	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestToDrillResponseDecodesChecksAndCounts(t *testing.T) {
	checks, _ := json.Marshal([]map[string]string{{"name": "tables_present", "status": "passed"}})
	counts, _ := json.Marshal(map[string]int64{"public.users": 12})

	d := db.RestoreDrill{
		ID:            pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
		ProfileID:     pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
		ExecutionID:   pgtype.UUID{Bytes: [16]byte{3}, Valid: true},
		Status:        "passed",
		TableCount:    1,
		RowCount:      12,
		Checks:        checks,
		TableCounts:   counts,
		DatabaseName:  "bm_drill_abc",
		RequestID:     "req-1",
		ResetBaseline: true,
	}

	resp := ToDrillResponse(d)
	if resp.Status != "passed" || resp.TableCount != 1 || resp.RowCount != 12 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp.DatabaseName != "bm_drill_abc" {
		t.Fatalf("database = %q", resp.DatabaseName)
	}
	if !resp.ResetBaseline {
		t.Fatal("reset_baseline should be preserved")
	}
	if resp.Checks == nil || resp.TableCounts == nil {
		t.Fatalf("checks and table counts should be decoded: %+v", resp)
	}
}

func TestProfileRequestValidatesDrillSchedule(t *testing.T) {
	valid := ProfileRequest{
		Name:               "app",
		Schedule:           "0 * * * *",
		DrillSchedule:      "0 3 * * 0",
		StorageProviderIDs: []string{"11111111-1111-4111-8111-111111111111"},
		RetentionPolicyID:  "22222222-2222-4222-8222-222222222222",
		CompressionType:    "gzip",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}

	invalid := valid
	invalid.DrillSchedule = "not a cron"
	if err := invalid.Validate(); err == nil {
		t.Fatal("invalid drill schedule accepted")
	}
}
