package storage

import (
	"context"
	"testing"
)

func TestNewProviderS3DefaultCredentials(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")

	_, err := NewProvider(context.Background(), "s3", map[string]interface{}{
		"region":                      "us-east-1",
		"bucket":                      "backups",
		"use_aws_default_credentials": true,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("expected explicit AWS default credential mode to be accepted: %v", err)
	}
}

func TestNewProviderS3RejectsImplicitDefaultCredentials(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	_, err := NewProvider(context.Background(), "s3", map[string]interface{}{
		"region": "us-east-1",
		"bucket": "backups",
	}, t.TempDir())
	if err == nil {
		t.Fatal("expected missing credentials or explicit AWS default mode error")
	}
}

func TestNewProviderS3RejectsDefaultCredentialsWithKeys(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	_, err := NewProvider(context.Background(), "s3", map[string]interface{}{
		"region":                      "us-east-1",
		"bucket":                      "backups",
		"use_aws_default_credentials": true,
		"access_key":                  "access",
		"secret_key":                  "secret",
	}, t.TempDir())
	if err == nil {
		t.Fatal("expected static credentials to be rejected in AWS default mode")
	}
}

func TestNewProviderS3RejectsPartialCredentials(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	tests := []struct {
		name   string
		config map[string]interface{}
	}{
		{
			name: "access key only",
			config: map[string]interface{}{
				"region":     "us-east-1",
				"bucket":     "backups",
				"access_key": "access",
			},
		},
		{
			name: "secret key only",
			config: map[string]interface{}{
				"region":     "us-east-1",
				"bucket":     "backups",
				"secret_key": "secret",
			},
		},
		{
			name: "session token only",
			config: map[string]interface{}{
				"region":        "us-east-1",
				"bucket":        "backups",
				"session_token": "token",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewProvider(context.Background(), "s3", tt.config, t.TempDir()); err == nil {
				t.Fatal("expected credential validation error")
			}
		})
	}
}

func TestNewProviderS3RequiresRegionAndBucket(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	tests := []struct {
		name   string
		config map[string]interface{}
	}{
		{name: "missing region", config: map[string]interface{}{"bucket": "backups"}},
		{name: "missing bucket", config: map[string]interface{}{"region": "us-east-1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewProvider(context.Background(), "s3", tt.config, t.TempDir()); err == nil {
				t.Fatal("expected configuration validation error")
			}
		})
	}
}
