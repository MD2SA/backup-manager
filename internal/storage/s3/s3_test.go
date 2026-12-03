package s3

import "testing"

func TestNormalizeEndpoint(t *testing.T) {
	tests := []struct {
		endpoint string
		useSSL   bool
		want     string
	}{
		{"minio:9000", false, "http://minio:9000"},
		{"minio:9000", true, "https://minio:9000"},
		{"http://minio:9000", true, "http://minio:9000"},
		{"https://s3.example.com", false, "https://s3.example.com"},
		{"", true, ""},
	}
	for _, tt := range tests {
		if got := normalizeEndpoint(tt.endpoint, tt.useSSL); got != tt.want {
			t.Errorf("normalizeEndpoint(%q,%v) = %q, want %q", tt.endpoint, tt.useSSL, got, tt.want)
		}
	}
}

func TestStaticCredentials(t *testing.T) {
	tests := []struct {
		name       string
		opts       Options
		wantStatic bool
		wantErr    bool
	}{
		{name: "aws default credentials", opts: Options{UseAWSDefaultCredentials: true}, wantStatic: false},
		{name: "static keys", opts: Options{AccessKey: "a", SecretKey: "s"}, wantStatic: true},
		{name: "temporary static keys", opts: Options{AccessKey: "a", SecretKey: "s", SessionToken: "t"}, wantStatic: true},
		{name: "no keys without explicit mode", opts: Options{}, wantErr: true},
		{name: "access key only", opts: Options{AccessKey: "a"}, wantErr: true},
		{name: "secret key only", opts: Options{SecretKey: "s"}, wantErr: true},
		{name: "session token only", opts: Options{SessionToken: "t"}, wantErr: true},
		{name: "aws default credentials with access key", opts: Options{UseAWSDefaultCredentials: true, AccessKey: "a"}, wantErr: true},
		{name: "aws default credentials with secret key", opts: Options{UseAWSDefaultCredentials: true, SecretKey: "s"}, wantErr: true},
		{name: "aws default credentials with session token", opts: Options{UseAWSDefaultCredentials: true, SessionToken: "t"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotStatic, err := staticCredentials(tt.opts)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotStatic != tt.wantStatic {
				t.Errorf("staticCredentials() = %v, want %v", gotStatic, tt.wantStatic)
			}
		})
	}
}
