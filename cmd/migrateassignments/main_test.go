package main

import "testing"

func TestValidateLocalDSN(t *testing.T) {
	tests := []struct {
		name  string
		dsn   string
		valid bool
	}{
		{
			"localhost",
			"postgres://user:pass@localhost:5437/optiligne?sslmode=disable",
			true,
		},
		{
			"loopback",
			"postgres://user:pass@127.0.0.1:5437/optiligne?sslmode=disable",
			true,
		},
		{
			"remote_database",
			"postgres://user:pass@example.com:5437/optiligne?sslmode=disable",
			false,
		},
		{
			"wrong_port",
			"postgres://user:pass@localhost:5432/optiligne?sslmode=disable",
			false,
		},
		{
			"wrong_database",
			"postgres://user:pass@localhost:5437/postgres?sslmode=disable",
			false,
		},
		{
			"test_database",
			"postgres://user:pass@localhost:5437/optiligne_test?sslmode=disable",
			false,
		},
		{
			"invalid_url",
			"not-a-database-url",
			false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateLocalDSN(tc.dsn)

			if (err == nil) != tc.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}
