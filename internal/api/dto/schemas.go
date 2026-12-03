package dto

type LocalConfig struct {
}

type S3Config struct {
	Region                   string `json:"region" validate:"required"`
	Bucket                   string `json:"bucket" validate:"required"`
	UseAWSDefaultCredentials bool   `json:"use_aws_default_credentials,omitempty"`
	AccessKey                string `json:"access_key,omitempty"`
	SecretKey                string `json:"secret_key,omitempty"`
	SessionToken             string `json:"session_token,omitempty"`
	Endpoint                 string `json:"endpoint,omitempty"`
	ForcePathStyle           bool   `json:"force_path_style,omitempty"`
	UseSSL                   bool   `json:"use_ssl,omitempty"`
}

type DiscordConfig struct {
	WebhookURL string `json:"webhook_url" validate:"required,url"`
}
