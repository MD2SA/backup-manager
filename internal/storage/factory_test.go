package storage

import (
	"context"
	"strings"
	"testing"
)

func TestNewProviderSFTPRequiresValidConfig(t *testing.T) {
	_, err := NewProvider(context.Background(), "sftp", map[string]interface{}{
		"host": "storage.example.com",
	}, "/backups")
	if err == nil || !strings.Contains(err.Error(), "invalid sftp options") {
		t.Fatalf("expected invalid sftp options, got %v", err)
	}
}

func TestNewProviderSFTPAcceptsNumericStringPort(t *testing.T) {
	_, err := NewProvider(context.Background(), "sftp", map[string]interface{}{
		"host":        "storage.example.com",
		"port":        "not-a-number",
		"user":        "backup",
		"private_key": "not a key",
		"host_key":    "not a key",
	}, "/backups")
	if err == nil || !strings.Contains(err.Error(), "private_key") {
		t.Fatalf("expected the private key to be rejected, got %v", err)
	}
}
