package dto

type LocalConfig struct {
}

type S3Config struct {
	Region         string `json:"region" validate:"required"`
	Bucket         string `json:"bucket" validate:"required"`
	AccessKey      string `json:"access_key" validate:"required"`
	SecretKey      string `json:"secret_key" validate:"required"`
	Endpoint       string `json:"endpoint,omitempty"`
	ForcePathStyle bool   `json:"force_path_style,omitempty"`
	UseSSL         bool   `json:"use_ssl,omitempty"`
}

type SFTPConfig struct {
	Host       string `json:"host" validate:"required"`
	Port       int    `json:"port,omitempty" validate:"omitempty,min=1,max=65535"`
	User       string `json:"user" validate:"required"`
	PrivateKey string `json:"private_key" validate:"required"`
	HostKey    string `json:"host_key" validate:"required"`
	BasePath   string `json:"base_path,omitempty"`
}

type DiscordConfig struct {
	WebhookURL string `json:"webhook_url" validate:"required,url"`
}
