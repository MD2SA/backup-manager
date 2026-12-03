package dto

import (
	"encoding/json"
	"testing"

	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestToStorageProviderResponse_MasksS3Secrets(t *testing.T) {
	cfg := `{"region":"us-east-1","bucket":"b","access_key":"AKIA123","secret_key":"supersecret","session_token":"token123","endpoint":"s3.amazonaws.com"}`
	p := db.StorageProvider{
		ID:     pgtype.UUID{},
		Name:   "S3",
		Type:   "s3",
		Config: []byte(cfg),
	}

	resp := ToStorageProviderResponse(p)

	config, ok := resp.Config.(map[string]any)
	if !ok {
		t.Fatalf("expected map config, got %T", resp.Config)
	}

	if config["secret_key"] != maskedSecret {
		t.Errorf("secret_key should be masked, got %v", config["secret_key"])
	}
	if config["access_key"] != maskedSecret {
		t.Errorf("access_key should be masked, got %v", config["access_key"])
	}
	if config["session_token"] != maskedSecret {
		t.Errorf("session_token should be masked, got %v", config["session_token"])
	}
	if config["region"] != "us-east-1" {
		t.Errorf("region should be preserved, got %v", config["region"])
	}
}

func TestToNotificationProviderResponse_MasksWebhook(t *testing.T) {
	cfg := `{"webhook_url":"https://discord.com/api/webhooks/abc"}`
	p := db.NotificationProvider{
		ID:     pgtype.UUID{},
		Name:   "Discord",
		Type:   "discord",
		Config: []byte(cfg),
	}

	resp := ToNotificationProviderResponse(p)

	config, ok := resp.Config.(map[string]any)
	if !ok {
		t.Fatalf("expected map config, got %T", resp.Config)
	}

	if config["webhook_url"] != maskedSecret {
		t.Errorf("webhook_url should be masked, got %v", config["webhook_url"])
	}
}

func TestMergeProviderSecrets(t *testing.T) {
	incoming := map[string]any{
		"region":        "us-east-1",
		"bucket":        "b",
		"access_key":    maskedSecret,
		"secret_key":    maskedSecret,
		"session_token": maskedSecret,
		"endpoint":      "new",
	}
	existing := map[string]any{
		"region":        "us-east-1",
		"bucket":        "b",
		"access_key":    "AKIA123",
		"secret_key":    "supersecret",
		"session_token": "token123",
		"endpoint":      "old",
	}

	merged := MergeProviderSecrets(incoming, existing, "s3")

	if merged["secret_key"] != "supersecret" {
		t.Errorf("secret_key should be preserved, got %v", merged["secret_key"])
	}
	if merged["access_key"] != "AKIA123" {
		t.Errorf("access_key should be preserved, got %v", merged["access_key"])
	}
	if merged["session_token"] != "token123" {
		t.Errorf("session_token should be preserved, got %v", merged["session_token"])
	}
	if merged["endpoint"] != "new" {
		t.Errorf("other fields should be updated, got %v", merged["endpoint"])
	}
}

func TestStorageProviderRequest_ValidateS3Credentials(t *testing.T) {
	tests := []struct {
		name    string
		cfg     S3Config
		wantErr bool
	}{
		{
			name: "static keys",
			cfg:  S3Config{Region: "us-east-1", Bucket: "b", AccessKey: "a", SecretKey: "s"},
		},
		{
			name: "temporary static keys",
			cfg:  S3Config{Region: "us-east-1", Bucket: "b", AccessKey: "a", SecretKey: "s", SessionToken: "t"},
		},
		{
			name: "aws default credentials",
			cfg:  S3Config{Region: "us-east-1", Bucket: "b", UseAWSDefaultCredentials: true},
		},
		{
			name:    "no keys without explicit mode",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b"},
			wantErr: true,
		},
		{
			name:    "access key only",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", AccessKey: "a"},
			wantErr: true,
		},
		{
			name:    "secret key only",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", SecretKey: "s"},
			wantErr: true,
		},
		{
			name:    "session token only",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", SessionToken: "t"},
			wantErr: true,
		},
		{
			name:    "aws default credentials with access key",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", UseAWSDefaultCredentials: true, AccessKey: "a"},
			wantErr: true,
		},
		{
			name:    "aws default credentials with secret key",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", UseAWSDefaultCredentials: true, SecretKey: "s"},
			wantErr: true,
		},
		{
			name:    "aws default credentials with session token",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", UseAWSDefaultCredentials: true, SessionToken: "t"},
			wantErr: true,
		},
		{
			name:    "aws default credentials with static keys",
			cfg:     S3Config{Region: "us-east-1", Bucket: "b", UseAWSDefaultCredentials: true, AccessKey: "a", SecretKey: "s"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.cfg)
			if err != nil {
				t.Fatalf("marshal config: %v", err)
			}

			req := StorageProviderRequest{Name: "s3", Type: "s3", Config: raw}
			err = req.Validate()
			if tt.wantErr && err == nil {
				t.Fatal("expected validation error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

func TestMaskConfigJSONRoundtrip(t *testing.T) {
	m := map[string]any{
		"a": "1",
		"b": maskedSecret,
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back["b"] != maskedSecret {
		t.Errorf("expected masked secret to survive roundtrip, got %v", back["b"])
	}
}
