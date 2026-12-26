package auth_test

import (
	"context"
	"errors"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"strings"
	"testing"
)

type failingSeedStore struct {
	auth.Store

	findErr   error
	createErr error
	updateErr error
}

func (s *failingSeedStore) FindByEmail(
	ctx context.Context,
	email string,
) (*models.AdminUser, error) {
	if s.findErr != nil {
		return nil, s.findErr
	}

	return s.Store.FindByEmail(ctx, email)
}

func (s *failingSeedStore) CreateUser(
	ctx context.Context,
	user *models.AdminUser,
) error {
	if s.createErr != nil {
		return s.createErr
	}

	return s.Store.CreateUser(ctx, user)
}

func (s *failingSeedStore) UpdateUser(
	ctx context.Context,
	user *models.AdminUser,
) error {
	if s.updateErr != nil {
		return s.updateErr
	}

	return s.Store.UpdateUser(ctx, user)
}

func TestSeedAdmin_WithoutJWTSecrets(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	cfg := &config.Config{
		AdminEmail:        "seed@optiligne.test",
		AdminPassword:     "motdepasse1",
		AdminOperatorCode: "transavold",
		AdminDepotCode:    "fluo57",
	}

	if err := auth.SeedAdmin(ctx, store, cfg); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	user, err := store.FindByEmail(ctx, cfg.AdminEmail)
	if err != nil {
		t.Fatalf("find admin: %v", err)
	}

	if user.OperatorCode != cfg.AdminOperatorCode {
		t.Fatalf("unexpected operator: %q", user.OperatorCode)
	}

	if user.DepotCode != cfg.AdminDepotCode {
		t.Fatalf("unexpected depot: %q", user.DepotCode)
	}

	if err := bcrypt.CompareHashAndPassword(
		[]byte(user.PasswordHash),
		[]byte(cfg.AdminPassword),
	); err != nil {
		t.Fatal("invalid password hash")
	}

	if err := auth.SeedAdmin(ctx, store, cfg); err != nil {
		t.Fatalf("second seed: %v", err)
	}

	existing, err := store.FindByEmail(ctx, cfg.AdminEmail)
	if err != nil {
		t.Fatal(err)
	}

	if existing.ID != user.ID {
		t.Fatal("seed created a different admin")
	}
}

func TestSeedAdmin_ValidatesCredentials(t *testing.T) {
	tests := []struct {
		name     string
		email    string
		password string
		wantErr  error
	}{
		{
			name:     "missing email",
			email:    "",
			password: "motdepasse1",
		},
		{
			name:     "blank email",
			email:    "   ",
			password: "motdepasse1",
		},
		{
			name:     "missing password",
			email:    "seed@optiligne.test",
			password: "",
		},
		{
			name:     "password too short",
			email:    "seed@optiligne.test",
			password: "1234567",
			wantErr:  auth.ErrSeedIncomplete,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := newMem()

			cfg := &config.Config{
				AdminEmail:    tt.email,
				AdminPassword: tt.password,
			}

			err := auth.SeedAdmin(ctx, store, cfg)

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf(
					"expected error %v, got %v",
					tt.wantErr,
					err,
				)
			}

			_, err = store.FindByEmail(ctx, tt.email)

			if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf(
					"expected no admin account, got %v",
					err,
				)
			}
		})
	}
}

func TestSeedAdmin_NormalizesEmail(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	cfg := &config.Config{
		AdminEmail:    "  ADMIN@OPTILIGNE.TEST  ",
		AdminPassword: "motdepasse1",
	}

	if err := auth.SeedAdmin(ctx, store, cfg); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	user, err := store.FindByEmail(
		ctx,
		"admin@optiligne.test",
	)
	if err != nil {
		t.Fatalf("find normalized admin: %v", err)
	}

	if user.Email != "admin@optiligne.test" {
		t.Fatalf("unexpected email: %q", user.Email)
	}
}

func TestSeedAdmin_CompleteScope(t *testing.T) {
	tests := []struct {
		name         string
		initialOp    string
		initialDepot string
		configOp     string
		configDepot  string
		wantOp       string
		wantDepot    string
	}{
		{
			name:         "complete missing operator",
			initialDepot: "fluo57",
			configOp:     "transavold",
			configDepot:  "fluo57",
			wantOp:       "transavold",
			wantDepot:    "fluo57",
		},
		{
			name:        "complete missing depot",
			initialOp:   "transavold",
			configOp:    "transavold",
			configDepot: "fluo57",
			wantOp:      "transavold",
			wantDepot:   "fluo57",
		},
		{
			name:        "complete both missing values",
			configOp:    "transavold",
			configDepot: "fluo57",
			wantOp:      "transavold",
			wantDepot:   "fluo57",
		},
		{
			name:         "preserve existing scope",
			initialOp:    "transavold",
			initialDepot: "fluo57",
			configOp:     "other-operator",
			configDepot:  "other-depot",
			wantOp:       "transavold",
			wantDepot:    "fluo57",
		},
		{
			name:        "trim configured scope",
			configOp:    "  transavold  ",
			configDepot: "  fluo57  ",
			wantOp:      "transavold",
			wantDepot:   "fluo57",
		},
		{
			name:        "ignore blank configured scope",
			configOp:    "   ",
			configDepot: "   ",
			wantOp:      "",
			wantDepot:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := newMem()

			cfg := &config.Config{
				AdminEmail:        "seed@optiligne.test",
				AdminPassword:     "motdepasse1",
				AdminOperatorCode: tt.initialOp,
				AdminDepotCode:    tt.initialDepot,
			}

			if err := auth.SeedAdmin(ctx, store, cfg); err != nil {
				t.Fatalf("initial seed: %v", err)
			}

			initial, err := store.FindByEmail(ctx, cfg.AdminEmail)
			if err != nil {
				t.Fatalf("find initial admin: %v", err)
			}

			initialID := initial.ID
			initialHash := initial.PasswordHash

			cfg.AdminOperatorCode = tt.configOp
			cfg.AdminDepotCode = tt.configDepot
			cfg.AdminPassword = "nouveaumotdepasse1"

			if err := auth.SeedAdmin(ctx, store, cfg); err != nil {
				t.Fatalf("second seed: %v", err)
			}

			user, err := store.FindByEmail(ctx, cfg.AdminEmail)
			if err != nil {
				t.Fatalf("find admin: %v", err)
			}

			if user.OperatorCode != tt.wantOp {
				t.Errorf(
					"expected operator %q, got %q",
					tt.wantOp,
					user.OperatorCode,
				)
			}

			if user.DepotCode != tt.wantDepot {
				t.Errorf(
					"expected depot %q, got %q",
					tt.wantDepot,
					user.DepotCode,
				)
			}

			if user.ID != initialID {
				t.Error("admin ID was modified")
			}

			if user.PasswordHash != initialHash {
				t.Error("admin password hash was modified")
			}
		})
	}
}

func TestSeedAdmin_PropagatesStoreErrors(t *testing.T) {
	expectedErr := errors.New("simulated database failure")

	tests := []struct {
		name      string
		findErr   error
		createErr error
		updateErr error
		existing  bool
	}{
		{
			name:    "find user failure",
			findErr: expectedErr,
		},
		{
			name:      "create user failure",
			createErr: expectedErr,
		},
		{
			name:      "update user failure",
			updateErr: expectedErr,
			existing:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			mem := newMem()

			cfg := &config.Config{
				AdminEmail:    "seed@optiligne.test",
				AdminPassword: "motdepasse1",
			}

			if tt.existing {
				if err := auth.SeedAdmin(ctx, mem, cfg); err != nil {
					t.Fatalf("initial seed: %v", err)
				}
			}

			cfg.AdminOperatorCode = "transavold"
			cfg.AdminDepotCode = "fluo57"

			store := &failingSeedStore{
				Store:     mem,
				findErr:   tt.findErr,
				createErr: tt.createErr,
				updateErr: tt.updateErr,
			}

			err := auth.SeedAdmin(ctx, store, cfg)

			if !errors.Is(err, expectedErr) {
				t.Fatalf(
					"expected error %v, got %v",
					expectedErr,
					err,
				)
			}
		})
	}
}

func TestSeedAdmin_RejectsPasswordTooLong(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	cfg := &config.Config{
		AdminEmail:    "seed@optiligne.test",
		AdminPassword: strings.Repeat("a", 73),
	}

	err := auth.SeedAdmin(ctx, store, cfg)

	if !errors.Is(err, bcrypt.ErrPasswordTooLong) {
		t.Fatalf(
			"expected bcrypt.ErrPasswordTooLong, got %v",
			err,
		)
	}

	_, err = store.FindByEmail(ctx, cfg.AdminEmail)

	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected no admin account, got %v", err)
	}
}
