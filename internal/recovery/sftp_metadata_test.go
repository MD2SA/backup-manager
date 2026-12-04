package recovery

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/metarestore"
	"github.com/MD2SA/backup-manager/internal/storage"
	"github.com/MD2SA/backup-manager/internal/storage/local"
)

func TestRunMetadata_SFTPDownload(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "meta", "p1", "metadata-20260103-000000.dump.age"), "sftp-body")
	provider, err := local.New(root)
	if err != nil {
		t.Fatal(err)
	}

	var gotOptions SFTPOptions
	var downloaded string
	call := &restoreCall{}
	deps := metadataDeps{
		newSFTP: func(_ context.Context, opts SFTPOptions) (storage.StorageProvider, error) {
			gotOptions = opts
			return provider, nil
		},
		restore: func(_ *slog.Logger, _ config.Config, opts metarestore.Options) error {
			data, readErr := os.ReadFile(opts.File)
			if readErr != nil {
				return readErr
			}
			downloaded = string(data)
			call.called = true
			return nil
		},
	}

	sftpOpts := SFTPOptions{Host: "storage.example.com", Port: 2222, User: "backup", PrivateKey: "key", HostKey: "host"}
	result, err := runMetadata(context.Background(), testConfig(t), MetadataOptions{SFTP: sftpOpts}, deps)
	if err != nil {
		t.Fatal(err)
	}
	wantSource := "sftp://storage.example.com:2222/meta/p1/metadata-20260103-000000.dump.age"
	if result.Source != wantSource {
		t.Fatalf("source = %q, want %q", result.Source, wantSource)
	}
	if gotOptions != sftpOpts {
		t.Fatalf("SFTP options = %+v, want %+v", gotOptions, sftpOpts)
	}
	if downloaded != "sftp-body" || !call.called {
		t.Fatalf("snapshot not restored from SFTP: downloaded=%q called=%v", downloaded, call.called)
	}
}

func TestRunMetadata_SFTPProviderErrorIsReturned(t *testing.T) {
	deps := metadataDeps{
		newSFTP: func(context.Context, SFTPOptions) (storage.StorageProvider, error) {
			return nil, os.ErrPermission
		},
		restore: fakeRestore(&restoreCall{}),
	}
	_, err := runMetadata(context.Background(), testConfig(t), MetadataOptions{SFTP: SFTPOptions{Host: "h"}}, deps)
	if err == nil {
		t.Fatal("expected the SFTP provider error")
	}
}

func TestMetadataSourceSFTPLabelIncludesBasePath(t *testing.T) {
	deps := metadataDeps{
		newSFTP: func(context.Context, SFTPOptions) (storage.StorageProvider, error) {
			return local.New(t.TempDir())
		},
	}
	_, _, _, label, err := metadataSource(context.Background(), testConfig(t), MetadataOptions{
		SFTP: SFTPOptions{Host: "storage.example.com", Port: 2222, BasePath: "/backups/pg/"},
	}, "", deps)
	if err != nil {
		t.Fatal(err)
	}
	if label != "sftp://storage.example.com:2222/backups/pg/" {
		t.Fatalf("label = %q", label)
	}
}
