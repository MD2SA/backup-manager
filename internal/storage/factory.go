package storage

import (
	"context"
	"fmt"
	"strconv"

	"github.com/MD2SA/backup-manager/internal/storage/local"
	"github.com/MD2SA/backup-manager/internal/storage/s3"
	"github.com/MD2SA/backup-manager/internal/storage/sftp"
)

// stringValue returns a provider config value as a string, or "" when unset.
func stringValue(value interface{}) string {
	text, _ := value.(string)
	return text
}

// intValue accepts JSON numbers (float64) and numeric strings. Unset or invalid
// values become 0, which the provider treats as its default.
func intValue(value interface{}) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func NewProvider(ctx context.Context, pType string, config map[string]interface{}, basePath string) (StorageProvider, error) {
	switch pType {
	case "local":
		return local.New(basePath)
	case "s3":
		region, _ := config["region"].(string)
		bucket, _ := config["bucket"].(string)
		accessKey, _ := config["access_key"].(string)
		secretKey, _ := config["secret_key"].(string)
		endpoint, _ := config["endpoint"].(string)
		forcePathStyle, _ := config["force_path_style"].(bool)
		useSSL := true
		if value, ok := config["use_ssl"].(bool); ok {
			useSSL = value
		}

		if region == "" || bucket == "" || accessKey == "" || secretKey == "" {
			return nil, fmt.Errorf("s3 storage requires region, bucket, access_key, and secret_key")
		}

		return s3.New(ctx, s3.Options{
			Region:         region,
			Bucket:         bucket,
			AccessKey:      accessKey,
			SecretKey:      secretKey,
			Endpoint:       endpoint,
			ForcePathStyle: forcePathStyle,
			UseSSL:         useSSL,
		})
	case "sftp":
		provider, err := sftp.New(sftp.Options{
			Host:       stringValue(config["host"]),
			Port:       intValue(config["port"]),
			User:       stringValue(config["user"]),
			PrivateKey: stringValue(config["private_key"]),
			HostKey:    stringValue(config["host_key"]),
			BasePath:   stringValue(config["base_path"]),
		})
		if err != nil {
			return nil, err
		}
		return provider, nil
	default:
		return nil, fmt.Errorf("unknown storage type: %s", pType)
	}
}
