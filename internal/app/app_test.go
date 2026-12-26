package app

import (
	"strings"
	"testing"

	"github.com/ptijjo/optiligne_back/config"
)

func TestNew_RejectsInvalidJWTConfiguration(t *testing.T) {
	validAccess := strings.Repeat("a", 32)
	validRefresh := strings.Repeat("b", 32)

	tests := []struct {
		name      string
		access    string
		refresh   string
		wantError string
	}{
		{
			name:      "missing access secret",
			access:    "",
			refresh:   validRefresh,
			wantError: "JWT_ACCESS_SECRET",
		},
		{
			name:      "missing refresh secret",
			access:    validAccess,
			refresh:   "",
			wantError: "JWT_REFRESH_SECRET",
		},
		{
			name:      "short access secret",
			access:    "short",
			refresh:   validRefresh,
			wantError: "JWT_ACCESS_SECRET",
		},
		{
			name:      "short refresh secret",
			access:    validAccess,
			refresh:   "short",
			wantError: "JWT_REFRESH_SECRET",
		},
		{
			name:      "identical secrets",
			access:    validAccess,
			refresh:   validAccess,
			wantError: "JWT secrets must be different",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				AppEnv:           "test",
				DatabaseURL:      "invalid-database-url",
				JWTAccessSecret:  tt.access,
				JWTRefreshSecret: tt.refresh,
			}

			application, err := New(cfg)

			if err == nil {
				t.Fatal("expected an error")
			}

			if application != nil {
				t.Fatal("expected a nil application")
			}

			if !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf(
					"expected error containing %q, got %v",
					tt.wantError,
					err,
				)
			}
		})
	}
}
