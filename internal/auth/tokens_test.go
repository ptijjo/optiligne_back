package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	"strings"
	"testing"
	"time"
)

func TestHS256_RoundTrip(t *testing.T) {
	secret := []byte("test-access-secret-0123456789-abcdef")

	expected := validTestClaims()

	token, err := signHS256(secret, expected)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	if token == "" {
		t.Fatal("expected a non-empty token")
	}

	actual, err := parseHS256(secret, token, testJWTNow)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}

	if actual != expected {
		t.Errorf(
			"unexpected claims:\nwant: %+v\ngot:  %+v",
			expected,
			actual,
		)
	}
}

func validTestClaims() Claims {
	now := testJWTNow()

	return Claims{
		Sub:          "user-123",
		Email:        "admin@optiligne.test",
		OperatorCode: "transavold",
		DepotCode:    "fluo57",
		Typ:          "access",
		JTI:          "token-123",
		Iat:          now.Unix(),
		Exp:          now.Add(15 * time.Minute).Unix(),
	}
}

func TestHS256_RejectsWrongSecret(t *testing.T) {
	signingSecret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	wrongSecret := []byte(
		"test-wrong-secret-0123456789-abcdef",
	)

	token, err := signHS256(
		signingSecret,
		validTestClaims(),
	)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	_, err = parseHS256(wrongSecret, token, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

func TestHS256_RejectsTamperedPayload(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	parts := strings.Split(token, ".")

	if len(parts) != 3 {
		t.Fatal("expected three JWT segments")
	}

	// Modification des claims après signature.
	claims.Sub = "another-user"
	claims.OperatorCode = "another-operator"
	claims.DepotCode = "another-depot"

	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	parts[1] = base64.RawURLEncoding.EncodeToString(payload)

	// Conservation de la signature originale.
	tamperedToken := strings.Join(parts, ".")

	_, err = parseHS256(secret, tamperedToken, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

func TestHS256_RejectsMalformedToken(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name  string
		token string
	}{
		{
			name:  "empty token",
			token: "",
		},
		{
			name:  "single segment",
			token: "invalid",
		},
		{
			name:  "two segments",
			token: "header.payload",
		},
		{
			name:  "four segments",
			token: "header.payload.signature.extra",
		},
		{
			name:  "empty segments",
			token: "..",
		},
		{
			name:  "invalid base64 signature",
			token: "header.payload.!!!",
		},
		{
			name:  "empty signature",
			token: "header.payload.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims, err := parseHS256(secret, tt.token, testJWTNow)

			if !errors.Is(err, ErrInvalidToken) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}

			if claims != (Claims{}) {
				t.Error("expected empty claims")
			}
		})
	}
}

func TestHS256_RejectsExpiredToken(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	now := testJWTNow().UTC()

	claims.Iat = now.Add(-30 * time.Minute).Unix()
	claims.Exp = now.Add(-15 * time.Minute).Unix()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	actual, err := parseHS256(secret, token, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if actual != (Claims{}) {
		t.Error("expected empty claims")
	}
}

func TestHS256_RejectsInvalidExpiration(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name string
		exp  int64
	}{
		{
			name: "zero expiration",
			exp:  0,
		},
		{
			name: "negative expiration",
			exp:  -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Exp = tt.exp

			token, err := signHS256(secret, claims)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			actual, err := parseHS256(secret, token, testJWTNow)

			if !errors.Is(err, ErrInvalidToken) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}

			if actual != (Claims{}) {
				t.Error("expected empty claims")
			}
		})
	}
}

func signRawTestToken(
	secret []byte,
	header string,
	payload string,
) string {
	encodedHeader := base64.RawURLEncoding.EncodeToString(
		[]byte(header),
	)

	encodedPayload := base64.RawURLEncoding.EncodeToString(
		[]byte(payload),
	)

	body := encodedHeader + "." + encodedPayload

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))

	signature := base64.RawURLEncoding.EncodeToString(
		mac.Sum(nil),
	)

	return body + "." + signature
}

func TestHS256_RejectsMissingExpiration(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	payload := map[string]any{
		"sub":          claims.Sub,
		"email":        claims.Email,
		"operatorCode": claims.OperatorCode,
		"depotCode":    claims.DepotCode,
		"typ":          claims.Typ,
		"jti":          claims.JTI,
		"iat":          claims.Iat,
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	token := signRawTestToken(
		secret,
		`{"alg":"HS256","typ":"JWT"}`,
		string(raw),
	)

	actual, err := parseHS256(secret, token, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if actual != (Claims{}) {
		t.Error("expected empty claims")
	}
}

func TestHS256_SignatureCompatibility(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	token, err := signHS256(secret, validTestClaims())
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	parts := strings.Split(token, ".")

	if len(parts) != 3 {
		t.Fatal("expected three JWT segments")
	}

	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}

	var header map[string]string

	if err := json.Unmarshal(rawHeader, &header); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}

	if header["alg"] != "HS256" {
		t.Errorf("unexpected algorithm: %s", header["alg"])
	}

	if header["typ"] != "JWT" {
		t.Errorf("unexpected token type: %s", header["typ"])
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}

	if !hmac.Equal(mac.Sum(nil), signature) {
		t.Error("invalid HMAC-SHA256 signature")
	}
}

func TestHS256_ValidatesNotBefore(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	now := testJWTNow().UTC()

	tests := []struct {
		name    string
		nbf     int64
		wantErr bool
	}{
		{
			name:    "not before in the future",
			nbf:     now.Add(5 * time.Minute).Unix(),
			wantErr: true,
		},
		{
			name:    "not before in the past",
			nbf:     now.Add(-5 * time.Minute).Unix(),
			wantErr: false,
		},
		{
			name:    "not before absent",
			nbf:     0,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Nbf = tt.nbf

			raw, err := json.Marshal(claims)
			if err != nil {
				t.Fatalf("marshal claims: %v", err)
			}

			token := signRawTestToken(
				secret,
				`{"alg":"HS256","typ":"JWT"}`,
				string(raw),
			)

			actual, err := parseHS256(secret, token, testJWTNow)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToken) {
					t.Fatalf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}

				if actual != (Claims{}) {
					t.Error("expected empty claims")
				}

				return
			}

			if err != nil {
				t.Fatalf("parse token: %v", err)
			}

			if actual != claims {
				t.Errorf(
					"unexpected claims:\nwant: %+v\ngot: %+v",
					claims,
					actual,
				)
			}
		})
	}
}

func TestHS256_OmitsOptionalClaims(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()
	claims.Email = ""
	claims.OperatorCode = ""
	claims.DepotCode = ""
	claims.Nbf = 0

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("expected three JWT segments")
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}

	var payload map[string]json.RawMessage

	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	optionalClaims := []string{
		"email",
		"operatorCode",
		"depotCode",
		"nbf",
	}

	for _, name := range optionalClaims {
		if _, exists := payload[name]; exists {
			t.Errorf("expected claim %q to be omitted", name)
		}
	}

	actual, err := parseHS256(secret, token, testJWTNow)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}

	if actual != claims {
		t.Errorf(
			"unexpected claims:\nwant: %+v\ngot: %+v",
			claims,
			actual,
		)
	}
}

func TestHS256_RoundTripWithNotBefore(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	expected := validTestClaims()
	expected.Nbf = expected.Iat

	token, err := signHS256(secret, expected)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	actual, err := parseHS256(secret, token, testJWTNow)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}

	if actual != expected {
		t.Errorf(
			"unexpected claims:\nwant: %+v\ngot: %+v",
			expected,
			actual,
		)
	}
}

func TestHS256_RejectsInvalidSubject(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name string
		sub  string
	}{
		{
			name: "empty subject",
			sub:  "",
		},
		{
			name: "whitespace subject",
			sub:  "   ",
		},
		{
			name: "tab subject",
			sub:  "\t",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Sub = tt.sub

			token, err := signHS256(secret, claims)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			actual, err := parseHS256(secret, token, testJWTNow)

			if !errors.Is(err, ErrInvalidToken) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}

			if actual != (Claims{}) {
				t.Error("expected empty claims")
			}
		})
	}
}

func TestHS256_RejectsMissingSubject(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	payload := map[string]any{
		"email":        claims.Email,
		"operatorCode": claims.OperatorCode,
		"depotCode":    claims.DepotCode,
		"typ":          claims.Typ,
		"jti":          claims.JTI,
		"iat":          claims.Iat,
		"exp":          claims.Exp,
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	token := signRawTestToken(
		secret,
		`{"alg":"HS256","typ":"JWT"}`,
		string(raw),
	)

	actual, err := parseHS256(secret, token, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if actual != (Claims{}) {
		t.Error("expected empty claims")
	}
}

func TestHS256_RejectsInvalidTokenID(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name string
		jti  string
	}{
		{
			name: "missing token id",
			jti:  "",
		},
		{
			name: "whitespace token id",
			jti:  "   ",
		},
		{
			name: "tab token id",
			jti:  "\t",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.JTI = tt.jti

			token, err := signHS256(secret, claims)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			actual, err := parseHS256(secret, token, testJWTNow)

			if !errors.Is(err, ErrInvalidToken) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}

			if actual != (Claims{}) {
				t.Error("expected empty claims")
			}
		})
	}
}

func TestHS256_ValidatesTokenType(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name    string
		typ     string
		wantErr bool
	}{
		{
			name:    "valid access token",
			typ:     "access",
			wantErr: false,
		},
		{
			name:    "valid refresh token",
			typ:     "refresh",
			wantErr: false,
		},
		{
			name:    "empty token type",
			typ:     "",
			wantErr: true,
		},
		{
			name:    "whitespace token type",
			typ:     "   ",
			wantErr: true,
		},
		{
			name:    "unknown token type",
			typ:     "admin",
			wantErr: true,
		},
		{
			name:    "uppercase token type",
			typ:     "ACCESS",
			wantErr: true,
		},
		{
			name:    "token type with spaces",
			typ:     " access ",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Typ = tt.typ

			token, err := signHS256(secret, claims)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			actual, err := parseHS256(secret, token, testJWTNow)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToken) {
					t.Fatalf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}

				if actual != (Claims{}) {
					t.Error("expected empty claims")
				}

				return
			}

			if err != nil {
				t.Fatalf("parse token: %v", err)
			}

			if actual != claims {
				t.Errorf(
					"unexpected claims:\nwant: %+v\ngot: %+v",
					claims,
					actual,
				)
			}
		})
	}
}

func TestHS256_ValidatesIssuedAt(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	now := testJWTNow().UTC().Truncate(time.Second)

	tests := []struct {
		name    string
		iat     int64
		wantErr bool
	}{
		{
			name:    "issued in the past",
			iat:     now.Add(-time.Minute).Unix(),
			wantErr: false,
		},
		{
			name:    "issued now",
			iat:     now.Unix(),
			wantErr: false,
		},
		{
			name:    "zero issued at",
			iat:     0,
			wantErr: true,
		},
		{
			name:    "negative issued at",
			iat:     -1,
			wantErr: true,
		},
		{
			name:    "issued in the future",
			iat:     now.Add(5 * time.Minute).Unix(),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Iat = tt.iat
			claims.Exp = now.Add(15 * time.Minute).Unix()

			token, err := signHS256(secret, claims)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			actual, err := parseHS256(secret, token, testJWTNow)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToken) {
					t.Fatalf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}

				if actual != (Claims{}) {
					t.Error("expected empty claims")
				}

				return
			}

			if err != nil {
				t.Fatalf("parse token: %v", err)
			}

			if actual != claims {
				t.Errorf(
					"unexpected claims:\nwant: %+v\ngot: %+v",
					claims,
					actual,
				)
			}
		})
	}
}

func TestHS256_RejectsMissingIssuedAt(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	payload := map[string]any{
		"sub":          claims.Sub,
		"email":        claims.Email,
		"operatorCode": claims.OperatorCode,
		"depotCode":    claims.DepotCode,
		"typ":          claims.Typ,
		"jti":          claims.JTI,
		"exp":          claims.Exp,
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	token := signRawTestToken(
		secret,
		`{"alg":"HS256","typ":"JWT"}`,
		string(raw),
	)

	actual, err := parseHS256(secret, token, testJWTNow)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if actual != (Claims{}) {
		t.Error("expected empty claims")
	}
}

func TestClaims_ValidatesTemporalConsistency(t *testing.T) {
	tests := []struct {
		name    string
		iat     int64
		exp     int64
		wantErr bool
	}{
		{
			name:    "expiration after issuance",
			iat:     1000,
			exp:     1900,
			wantErr: false,
		},
		{
			name:    "expiration one second after issuance",
			iat:     1000,
			exp:     1001,
			wantErr: false,
		},
		{
			name:    "expiration equal to issuance",
			iat:     1000,
			exp:     1000,
			wantErr: true,
		},
		{
			name:    "expiration before issuance",
			iat:     1000,
			exp:     999,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()
			claims.Iat = tt.iat
			claims.Exp = tt.exp

			err := claims.Validate()

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToken) {
					t.Fatalf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestHS256_UsesInjectedClock(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	issuedAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	claims := validTestClaims()
	claims.Iat = issuedAt.Unix()
	claims.Exp = issuedAt.Add(15 * time.Minute).Unix()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	clock := func() time.Time {
		return issuedAt.Add(5 * time.Minute)
	}

	actual, err := parseHS256(secret, token, clock)

	if err != nil {
		t.Fatalf(
			"expected token to be valid with injected clock, got %v",
			err,
		)
	}

	if actual != claims {
		t.Errorf(
			"unexpected claims:\nwant: %+v\ngot: %+v",
			claims,
			actual,
		)
	}
}

func TestHS256_ExpirationBoundary(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	issuedAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	expiresAt := issuedAt.Add(15 * time.Minute)

	claims := validTestClaims()
	claims.Iat = issuedAt.Unix()
	claims.Exp = expiresAt.Unix()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	tests := []struct {
		name    string
		offset  time.Duration
		wantErr bool
	}{
		{
			name:    "two seconds before expiration",
			offset:  -2 * time.Second,
			wantErr: false,
		},
		{
			name:    "one second before expiration",
			offset:  -time.Second,
			wantErr: false,
		},
		{
			name:    "exact expiration",
			offset:  0,
			wantErr: true,
		},
		{
			name:    "one second after expiration",
			offset:  time.Second,
			wantErr: true,
		},
		{
			name:    "two seconds after expiration",
			offset:  2 * time.Second,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := func() time.Time {
				return expiresAt.Add(tt.offset)
			}

			assertTokenValidation(
				t,
				secret,
				token,
				clock,
				claims,
				tt.wantErr,
			)
		})
	}
}

func TestHS256_IssuedAtBoundary(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	issuedAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	claims := validTestClaims()
	claims.Iat = issuedAt.Unix()
	claims.Exp = issuedAt.Add(15 * time.Minute).Unix()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	tests := []struct {
		name    string
		offset  time.Duration
		wantErr bool
	}{
		{
			name:    "two seconds before issuance",
			offset:  -2 * time.Second,
			wantErr: true,
		},
		{
			name:    "one second before issuance",
			offset:  -time.Second,
			wantErr: true,
		},
		{
			name:    "exact issuance",
			offset:  0,
			wantErr: false,
		},
		{
			name:    "one second after issuance",
			offset:  time.Second,
			wantErr: false,
		},
		{
			name:    "two seconds after issuance",
			offset:  2 * time.Second,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := func() time.Time {
				return issuedAt.Add(tt.offset)
			}

			assertTokenValidation(
				t,
				secret,
				token,
				clock,
				claims,
				tt.wantErr,
			)
		})
	}
}

func TestHS256_NotBeforeBoundary(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	issuedAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	notBefore := issuedAt.Add(5 * time.Minute)
	expiresAt := issuedAt.Add(15 * time.Minute)

	claims := validTestClaims()
	claims.Iat = issuedAt.Unix()
	claims.Nbf = notBefore.Unix()
	claims.Exp = expiresAt.Unix()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	tests := []struct {
		name    string
		offset  time.Duration
		wantErr bool
	}{
		{
			name:    "two seconds before activation",
			offset:  -2 * time.Second,
			wantErr: true,
		},
		{
			name:    "one second before activation",
			offset:  -time.Second,
			wantErr: true,
		},
		{
			name:    "exact activation",
			offset:  0,
			wantErr: false,
		},
		{
			name:    "one second after activation",
			offset:  time.Second,
			wantErr: false,
		},
		{
			name:    "two seconds after activation",
			offset:  2 * time.Second,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := func() time.Time {
				return notBefore.Add(tt.offset)
			}

			assertTokenValidation(
				t,
				secret,
				token,
				clock,
				claims,
				tt.wantErr,
			)
		})
	}
}

func assertTokenValidation(
	t *testing.T,
	secret []byte,
	token string,
	clock func() time.Time,
	expected Claims,
	wantErr bool,
) {
	t.Helper()

	actual, err := parseHS256(
		secret,
		token,
		clock,
	)

	if wantErr {
		if !errors.Is(err, ErrInvalidToken) {
			t.Fatalf(
				"expected ErrInvalidToken, got %v",
				err,
			)
		}

		if actual != (Claims{}) {
			t.Error("expected empty claims")
		}

		return
	}

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if actual != expected {
		t.Errorf(
			"unexpected claims:\nwant: %+v\ngot: %+v",
			expected,
			actual,
		)
	}
}

func testJWTNow() time.Time {
	return time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)
}

func TestHS256_RejectsUnauthorizedAlgorithms(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	tests := []struct {
		name   string
		method jwt.SigningMethod
	}{
		{
			name:   "HS384",
			method: jwt.SigningMethodHS384,
		},
		{
			name:   "HS512",
			method: jwt.SigningMethodHS512,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := validTestClaims()

			token := jwt.NewWithClaims(
				tt.method,
				claims,
			)

			signedToken, err := token.SignedString(secret)
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}

			// Vérifie que le token est réellement valide
			// avec son propre algorithme.
			parsed, err := jwt.ParseWithClaims(
				signedToken,
				&Claims{},
				func(token *jwt.Token) (any, error) {
					return secret, nil
				},
				jwt.WithValidMethods(
					[]string{tt.method.Alg()},
				),
				jwt.WithTimeFunc(testJWTNow),
				jwt.WithExpirationRequired(),
				jwt.WithIssuedAt(),
			)

			if err != nil {
				t.Fatalf(
					"expected a valid signed token: %v",
					err,
				)
			}

			if parsed == nil || !parsed.Valid {
				t.Fatal("expected a valid token")
			}

			// Notre parseur doit néanmoins le refuser.
			assertTokenValidation(
				t,
				secret,
				signedToken,
				testJWTNow,
				claims,
				true,
			)
		})
	}
}

func TestHS256_RejectsUnsignedToken(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	token := jwt.NewWithClaims(
		jwt.SigningMethodNone,
		claims,
	)

	unsignedToken, err := token.SignedString(
		jwt.UnsafeAllowNoneSignatureType,
	)
	if err != nil {
		t.Fatalf("create unsigned token: %v", err)
	}

	assertTokenValidation(
		t,
		secret,
		unsignedToken,
		testJWTNow,
		claims,
		true,
	)
}

func TestHS256_RejectsTamperedSignature(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	token, err := signHS256(secret, claims)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	// Vérification du token original.
	assertTokenValidation(
		t,
		secret,
		token,
		testJWTNow,
		claims,
		false,
	)

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("expected three JWT segments")
	}

	signature, err := base64.RawURLEncoding.DecodeString(
		parts[2],
	)
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}

	if len(signature) != sha256.Size {
		t.Fatalf(
			"unexpected signature size: %d",
			len(signature),
		)
	}

	// Modification d'un seul bit.
	signature[0] ^= 0x01

	parts[2] = base64.RawURLEncoding.EncodeToString(
		signature,
	)

	tamperedToken := strings.Join(parts, ".")

	assertTokenValidation(
		t,
		secret,
		tamperedToken,
		testJWTNow,
		claims,
		true,
	)
}

func TestHS256_ValidatesHeader(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	tests := []struct {
		name    string
		header  string
		wantErr bool
	}{
		{
			name:    "valid_header",
			header:  `{"alg":"HS256","typ":"JWT"}`,
			wantErr: false,
		},
		{
			name:    "malformed_json",
			header:  `{"alg":`,
			wantErr: true,
		},
		{
			name:    "empty_object",
			header:  `{}`,
			wantErr: true,
		},
		{
			name:    "missing_algorithm",
			header:  `{"typ":"JWT"}`,
			wantErr: true,
		},
		{
			name:    "empty_algorithm",
			header:  `{"alg":""}`,
			wantErr: true,
		},
		{
			name:    "numeric_algorithm",
			header:  `{"alg":256}`,
			wantErr: true,
		},
		{
			name:    "null_algorithm",
			header:  `{"alg":null}`,
			wantErr: true,
		},
		{
			name:    "unknown_algorithm",
			header:  `{"alg":"UNKNOWN"}`,
			wantErr: true,
		},
		{
			name:    "json_array",
			header:  `[]`,
			wantErr: true,
		},
		{
			name:    "json_string",
			header:  `"HS256"`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token := signRawTestToken(
				secret,
				tt.header,
				string(payload),
			)

			assertTokenValidation(
				t,
				secret,
				token,
				testJWTNow,
				claims,
				tt.wantErr,
			)
		})
	}
}

func TestHS256_ValidatesPayload(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	validPayload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	tests := []struct {
		name    string
		payload string
		wantErr bool
	}{
		{
			name:    "valid_payload",
			payload: string(validPayload),
			wantErr: false,
		},
		{
			name:    "malformed_json",
			payload: `{"sub":`,
			wantErr: true,
		},
		{
			name:    "empty_payload",
			payload: "",
			wantErr: true,
		},
		{
			name:    "empty_object",
			payload: `{}`,
			wantErr: true,
		},
		{
			name:    "null_payload",
			payload: `null`,
			wantErr: true,
		},
		{
			name:    "json_array",
			payload: `[]`,
			wantErr: true,
		},
		{
			name:    "json_string",
			payload: `"invalid"`,
			wantErr: true,
		},
		{
			name:    "json_number",
			payload: `123`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token := signRawTestToken(
				secret,
				`{"alg":"HS256","typ":"JWT"}`,
				tt.payload,
			)

			assertTokenValidation(
				t,
				secret,
				token,
				testJWTNow,
				claims,
				tt.wantErr,
			)
		})
	}
}

func TestHS256_RejectsInvalidClaimTypes(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	validPayload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	tests := []struct {
		name  string
		field string
		value any
	}{
		{
			name:  "numeric_subject",
			field: "sub",
			value: 123,
		},
		{
			name:  "string_expiration",
			field: "exp",
			value: "1577880900",
		},
		{
			name:  "string_issued_at",
			field: "iat",
			value: "1577880000",
		},
		{
			name:  "numeric_token_type",
			field: "typ",
			value: 123,
		},
		{
			name:  "boolean_token_id",
			field: "jti",
			value: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var payload map[string]any

			if err := json.Unmarshal(
				validPayload,
				&payload,
			); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}

			// Modification du seul claim testé.
			payload[tt.field] = tt.value

			rawPayload, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}

			token := signRawTestToken(
				secret,
				`{"alg":"HS256","typ":"JWT"}`,
				string(rawPayload),
			)

			assertTokenValidation(
				t,
				secret,
				token,
				testJWTNow,
				claims,
				true,
			)
		})
	}
}

func TestHS256_LegacyTokenCompatibility(t *testing.T) {
	issuedAt := testJWTNow()

	tests := []struct {
		name   string
		secret []byte
		claims Claims
	}{
		{
			name: "legacy_access_token",
			secret: []byte(
				"test-access-secret-0123456789-abcdef",
			),
			claims: Claims{
				Sub:          "user-123",
				Email:        "admin@optiligne.test",
				OperatorCode: "transavold",
				DepotCode:    "fluo57",
				Typ:          "access",
				JTI:          "legacy-access-123",
				Iat:          issuedAt.Unix(),
				Exp:          issuedAt.Add(15 * time.Minute).Unix(),
			},
		},
		{
			name: "legacy_refresh_token",
			secret: []byte(
				"test-refresh-secret-0123456789-abcdef",
			),
			claims: Claims{
				Sub: "user-123",
				Typ: "refresh",
				JTI: "legacy-refresh-123",
				Iat: issuedAt.Unix(),
				Exp: issuedAt.Add(7 * 24 * time.Hour).Unix(),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := json.Marshal(tt.claims)
			if err != nil {
				t.Fatalf("marshal claims: %v", err)
			}

			// Reproduction de l'ancien mécanisme
			// de signature manuelle.
			legacyToken := signRawTestToken(
				tt.secret,
				`{"alg":"HS256","typ":"JWT"}`,
				string(payload),
			)

			// Lecture avec le nouveau parseur.
			assertTokenValidation(
				t,
				tt.secret,
				legacyToken,
				testJWTNow,
				tt.claims,
				false,
			)
		})
	}
}

func TestHS256_RejectsMissingOrNullRequiredClaims(t *testing.T) {
	secret := []byte(
		"test-access-secret-0123456789-abcdef",
	)

	claims := validTestClaims()

	validPayload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	requiredClaims := []string{
		"sub",
		"jti",
		"typ",
		"iat",
		"exp",
	}

	for _, field := range requiredClaims {
		t.Run(field, func(t *testing.T) {
			tests := []struct {
				name   string
				remove bool
			}{
				{
					name:   "missing",
					remove: true,
				},
				{
					name:   "null",
					remove: false,
				},
			}

			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					var payload map[string]any

					if err := json.Unmarshal(
						validPayload,
						&payload,
					); err != nil {
						t.Fatalf(
							"unmarshal payload: %v",
							err,
						)
					}

					if tt.remove {
						delete(payload, field)
					} else {
						payload[field] = nil
					}

					rawPayload, err := json.Marshal(payload)
					if err != nil {
						t.Fatalf(
							"marshal payload: %v",
							err,
						)
					}

					token := signRawTestToken(
						secret,
						`{"alg":"HS256","typ":"JWT"}`,
						string(rawPayload),
					)

					assertTokenValidation(
						t,
						secret,
						token,
						testJWTNow,
						claims,
						true,
					)
				})
			}
		})
	}
}
