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
		name         string
		accessKey    string
		secretKey    string
		sessionToken string
		wantStatic   bool
		wantErr      bool
	}{
		{name: "default chain", wantStatic: false},
		{name: "static keys", accessKey: "a", secretKey: "s", wantStatic: true},
		{name: "temporary static keys", accessKey: "a", secretKey: "s", sessionToken: "t", wantStatic: true},
		{name: "access key only", accessKey: "a", wantErr: true},
		{name: "secret key only", secretKey: "s", wantErr: true},
		{name: "session token only", sessionToken: "t", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotStatic, err := staticCredentials(tt.accessKey, tt.secretKey, tt.sessionToken)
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
