package auth

import (
	"context"
	"strings"

	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// SeedAdmin crée le compte administrateur s'il n'existe pas
// et complète son opérateur et son dépôt s'ils sont vides.
func SeedAdmin(ctx context.Context, store Store, cfg *config.Config) error {
	email := strings.ToLower(strings.TrimSpace(cfg.AdminEmail))

	if email == "" || cfg.AdminPassword == "" {
		return nil
	}

	if len(cfg.AdminPassword) < 8 {
		return ErrSeedIncomplete
	}

	existing, err := store.FindByEmail(ctx, email)
	if err == nil {
		return completeAdminScope(ctx, store, existing, cfg)
	}

	if err != gorm.ErrRecordNotFound {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword(
		[]byte(cfg.AdminPassword),
		bcrypt.DefaultCost,
	)
	if err != nil {
		return err
	}

	return store.CreateUser(ctx, &models.AdminUser{
		ID:           id.New(),
		Email:        email,
		PasswordHash: string(hash),
		OperatorCode: cfg.AdminOperatorCode,
		DepotCode:    cfg.AdminDepotCode,
	})
}

func completeAdminScope(
	ctx context.Context,
	store Store,
	user *models.AdminUser,
	cfg *config.Config,
) error {
	op := strings.TrimSpace(cfg.AdminOperatorCode)
	depot := strings.TrimSpace(cfg.AdminDepotCode)

	changed := false

	if user.OperatorCode == "" && op != "" {
		user.OperatorCode = op
		changed = true
	}

	if user.DepotCode == "" && depot != "" {
		user.DepotCode = depot
		changed = true
	}

	if !changed {
		return nil
	}

	return store.UpdateUser(ctx, user)
}
