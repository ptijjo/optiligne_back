package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Claims est le payload JWT access / refresh.
type Claims struct {
	Sub          string `json:"sub"`
	Email        string `json:"email,omitempty"`
	OperatorCode string `json:"operatorCode,omitempty"`
	DepotCode    string `json:"depotCode,omitempty"`
	Typ          string `json:"typ"`
	JTI          string `json:"jti,omitempty"`
	Exp          int64  `json:"exp"`
	Iat          int64  `json:"iat"`
	Nbf          int64  `json:"nbf,omitempty"`
}

var _ jwt.Claims = Claims{}
var _ jwt.ClaimsValidator = Claims{}

func (c Claims) GetExpirationTime() (*jwt.NumericDate, error) {
	if c.Exp == 0 {
		return nil, nil
	}

	return jwt.NewNumericDate(time.Unix(c.Exp, 0)), nil
}

func (c Claims) GetIssuedAt() (*jwt.NumericDate, error) {
	if c.Iat == 0 {
		return nil, nil
	}

	return jwt.NewNumericDate(time.Unix(c.Iat, 0)), nil
}

func (c Claims) GetNotBefore() (*jwt.NumericDate, error) {
	if c.Nbf == 0 {
		return nil, nil
	}

	return jwt.NewNumericDate(time.Unix(c.Nbf, 0)), nil
}

func (c Claims) GetIssuer() (string, error) {
	return "", nil
}

func (c Claims) GetSubject() (string, error) {
	return c.Sub, nil
}

func (c Claims) GetAudience() (jwt.ClaimStrings, error) {
	return nil, nil
}

func (c Claims) Validate() error {
	if strings.TrimSpace(c.Sub) == "" {
		return ErrInvalidToken
	}

	if strings.TrimSpace(c.JTI) == "" {
		return ErrInvalidToken
	}

	switch c.Typ {
	case "access", "refresh":
		// Types autorisés.
	default:
		return ErrInvalidToken
	}

	if c.Iat <= 0 {
		return ErrInvalidToken
	}

	if c.Exp <= c.Iat {
		return ErrInvalidToken
	}

	return nil
}

func signHS256(secret []byte, c Claims) (string, error) {
	token := jwt.NewWithClaims(
		jwt.SigningMethodHS256,
		c,
	)

	return token.SignedString(secret)
}

func parseHS256(
	secret []byte,
	token string,
	now func() time.Time,
) (Claims, error) {
	var zero Claims
	var claims Claims

	parsed, err := jwt.ParseWithClaims(
		token,
		&claims,
		func(token *jwt.Token) (any, error) {
			return secret, nil
		},
		jwt.WithValidMethods(
			[]string{jwt.SigningMethodHS256.Alg()},
		),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(now),
	)

	if err != nil || parsed == nil || !parsed.Valid {
		return zero, ErrInvalidToken
	}

	return claims, nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
