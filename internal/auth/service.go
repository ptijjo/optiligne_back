package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth/dto"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"golang.org/x/crypto/bcrypt"
)

const accessTTL = 15 * time.Minute
const refreshTTL = 7 * 24 * time.Hour

// Service authentifie les exploitants admin (pas les chauffeurs).
type Service struct {
	store         Store
	accessSecret  []byte
	refreshSecret []byte
	now           func() time.Time
}

func NewService(store Store, cfg *config.Config) (*Service, error) {
	if cfg == nil {
		return nil, fmt.Errorf("auth: configuration is required")
	}

	if err := cfg.ValidateJWT(); err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}

	return &Service{
		store:         store,
		accessSecret:  []byte(cfg.JWTAccessSecret),
		refreshSecret: []byte(cfg.JWTRefreshSecret),
		now:           time.Now,
	}, nil
}

// Login vérifie email + mot de passe et émet les jetons.
func (s *Service) Login(ctx context.Context, email, password string) (*dto.TokenPair, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	user, err := s.store.FindByEmail(ctx, email)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return nil, ErrInvalidCredentials
	}
	return s.issue(ctx, user)
}

// Refresh tourne le refresh token.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (*dto.TokenPair, error) {
	c, err := parseHS256(s.refreshSecret, refreshToken, s.now)
	if err != nil || c.Typ != "refresh" {
		return nil, ErrInvalidToken
	}
	row, err := s.store.FindRefresh(ctx, hashToken(refreshToken))
	if err != nil {
		return nil, ErrInvalidToken
	}
	if row.Revoked || !s.now().Before(row.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if err := s.store.RevokeRefresh(ctx, row.TokenHash); err != nil {
		return nil, err
	}
	user, err := s.store.FindByID(ctx, row.UserID)
	if err != nil {
		return nil, ErrInvalidToken
	}
	return s.issue(ctx, user)
}

// Logout révoque le refresh.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	if refreshToken == "" {
		return nil
	}
	return s.store.RevokeRefresh(ctx, hashToken(refreshToken))
}

// ParseAccess valide un Bearer access.
func (s *Service) ParseAccess(token string) (Claims, error) {
	c, err := parseHS256(s.accessSecret, token, s.now)
	if err != nil || c.Typ != "access" {
		return Claims{}, ErrUnauthorized
	}
	return c, nil
}

func (s *Service) issue(ctx context.Context, user *models.AdminUser) (*dto.TokenPair, error) {
	now := s.now()
	access, err := signHS256(s.accessSecret, Claims{
		Sub: user.ID, Email: user.Email, OperatorCode: user.OperatorCode,
		DepotCode: user.DepotCode, Typ: "access", JTI: id.New(),
		Iat: now.Unix(), Exp: now.Add(accessTTL).Unix(),
	})
	if err != nil {
		return nil, err
	}
	jti := id.New()
	refresh, err := signHS256(s.refreshSecret, Claims{
		Sub: user.ID, Typ: "refresh", JTI: jti,
		Iat: now.Unix(), Exp: now.Add(refreshTTL).Unix(),
	})
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveRefresh(ctx, newRefreshRow(user.ID, hashToken(refresh), now.Add(refreshTTL))); err != nil {
		return nil, err
	}
	return &dto.TokenPair{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresIn:    int(accessTTL.Seconds()),
		User: dto.User{
			ID: user.ID, Email: user.Email,
			OperatorCode: user.OperatorCode, DepotCode: user.DepotCode,
		},
	}, nil
}
