package auth

import (
	"context"
	"errors"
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
func (s *Service) Refresh(
	ctx context.Context,
	refreshToken string,
) (*dto.TokenPair, error) {
	claims, err := parseHS256(
		s.refreshSecret,
		refreshToken,
		s.now,
	)

	if err != nil || claims.Typ != "refresh" {
		return nil, ErrInvalidToken
	}

	tokenHash := hashToken(refreshToken)

	var pair *dto.TokenPair

	err = s.store.WithTransaction(
		ctx,
		func(tx Store) error {
			if err := tx.ConsumeRefresh(
				ctx,
				tokenHash,
				claims.Sub,
				s.now(),
			); err != nil {
				return err
			}

			user, err := tx.FindByID(ctx, claims.Sub)

			if errors.Is(err, ErrUserNotFound) {
				return ErrInvalidToken
			}

			if err != nil {
				return err
			}

			generatedPair, row, err := s.generateTokens(user)

			if err != nil {
				return err
			}

			if err := tx.SaveRefresh(ctx, row); err != nil {
				return err
			}

			pair = generatedPair

			return nil
		},
	)

	if err != nil {
		return nil, err
	}

	return pair, nil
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

func (s *Service) issue(
	ctx context.Context,
	user *models.AdminUser,
) (*dto.TokenPair, error) {
	pair, row, err := s.generateTokens(user)
	if err != nil {
		return nil, err
	}

	if err := s.store.SaveRefresh(ctx, row); err != nil {
		return nil, err
	}

	return pair, nil
}

func (s *Service) generateTokens(
	user *models.AdminUser,
) (*dto.TokenPair, *models.RefreshToken, error) {
	now := s.now()

	access, err := signHS256(s.accessSecret, Claims{
		Sub:          user.ID,
		Email:        user.Email,
		OperatorCode: user.OperatorCode,
		DepotCode:    user.DepotCode,
		Typ:          "access",
		JTI:          id.New(),
		Iat:          now.Unix(),
		Exp:          now.Add(accessTTL).Unix(),
	})
	if err != nil {
		return nil, nil, err
	}

	refresh, err := signHS256(s.refreshSecret, Claims{
		Sub: user.ID,
		Typ: "refresh",
		JTI: id.New(),
		Iat: now.Unix(),
		Exp: now.Add(refreshTTL).Unix(),
	})
	if err != nil {
		return nil, nil, err
	}

	row := newRefreshRow(
		user.ID,
		hashToken(refresh),
		now.Add(refreshTTL),
	)

	pair := &dto.TokenPair{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresIn:    int(accessTTL.Seconds()),
		User: dto.User{
			ID:           user.ID,
			Email:        user.Email,
			OperatorCode: user.OperatorCode,
			DepotCode:    user.DepotCode,
		},
	}

	return pair, row, nil
}
