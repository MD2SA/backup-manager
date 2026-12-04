package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"time"
)

const probeCleanupTimeout = 10 * time.Second

// Probe checks that a provider can store, read back and delete an object. It
// writes one throwaway object under a unique key and removes it again, even
// when a later step fails.
func Probe(ctx context.Context, provider StorageProvider) error {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("generate probe key: %w", err)
	}
	key := "backup-manager-probe/" + hex.EncodeToString(buf) + ".txt"
	payload := []byte("backup-manager storage probe")

	removed := false
	defer func() {
		if removed {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeCleanupTimeout)
		defer cancel()
		_ = provider.Delete(cleanupCtx, key)
	}()

	if err := provider.Upload(ctx, key, bytes.NewReader(payload)); err != nil {
		return fmt.Errorf("write test object: %w", err)
	}

	exists, err := provider.Exists(ctx, key)
	if err != nil {
		return fmt.Errorf("check test object: %w", err)
	}
	if !exists {
		return fmt.Errorf("test object is not visible after writing it")
	}

	reader, err := provider.Download(ctx, key)
	if err != nil {
		return fmt.Errorf("read test object: %w", err)
	}
	got, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		return fmt.Errorf("read test object: %w", readErr)
	}
	if !bytes.Equal(got, payload) {
		return fmt.Errorf("test object content does not match what was written")
	}

	if err := provider.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete test object: %w", err)
	}
	removed = true
	return nil
}
