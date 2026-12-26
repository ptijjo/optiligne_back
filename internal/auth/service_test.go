package auth_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type memStore struct {
	mu      sync.Mutex
	users   map[string]*models.AdminUser
	byEmail map[string]string
	refresh map[string]*models.RefreshToken
}

func newMem() *memStore {
	return &memStore{
		users:   map[string]*models.AdminUser{},
		byEmail: map[string]string{},
		refresh: map[string]*models.RefreshToken{},
	}
}

func (m *memStore) FindByEmail(_ context.Context, email string) (*models.AdminUser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byEmail[email]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	u := *m.users[id]
	return &u, nil
}

func (m *memStore) FindByID(_ context.Context, userID string) (*models.AdminUser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	cp := *u
	return &cp, nil
}

func (m *memStore) CreateUser(_ context.Context, user *models.AdminUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[user.ID] = user
	m.byEmail[user.Email] = user.ID
	return nil
}

func (m *memStore) UpdateUser(_ context.Context, user *models.AdminUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[user.ID]; !ok {
		return gorm.ErrRecordNotFound
	}
	cp := *user
	m.users[user.ID] = &cp
	return nil
}

func (m *memStore) SaveRefresh(_ context.Context, tok *models.RefreshToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refresh[tok.TokenHash] = tok
	return nil
}

func (m *memStore) FindRefresh(_ context.Context, hash string) (*models.RefreshToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tok, ok := m.refresh[hash]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	cp := *tok
	return &cp, nil
}

func (m *memStore) RevokeRefresh(_ context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tok, ok := m.refresh[hash]; ok {
		tok.Revoked = true
	}
	return nil
}

func seedUser(t *testing.T, m *memStore) *models.AdminUser {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("motdepasse1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	u := &models.AdminUser{
		ID: id.New(), Email: "exploitant@optiligne.test",
		PasswordHash: string(hash), OperatorCode: "transavold", DepotCode: "fluo57",
	}
	if err := m.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func testCfg() *config.Config {
	return &config.Config{
		JWTAccessSecret:  "test-access-secret-0123456789-abcdef",
		JWTRefreshSecret: "test-refresh-secret-0123456789-abcdef",
	}
}

func TestLogin_MauvaisMotDePasse(t *testing.T) {
	m := newMem()
	seedUser(t, m)
	svc := newTestService(t, m)
	_, err := svc.Login(context.Background(), "exploitant@optiligne.test", "wrongpass")
	if err != auth.ErrInvalidCredentials {
		t.Fatalf("err = %v", err)
	}
}

func TestLogin_EmailInconnu(t *testing.T) {
	svc := newTestService(t, newMem())
	_, err := svc.Login(context.Background(), "inconnu@optiligne.test", "motdepasse1")
	if err != auth.ErrInvalidCredentials {
		t.Fatalf("err = %v", err)
	}
}

func TestLogin_OK_PuisRefresh(t *testing.T) {
	m := newMem()
	seedUser(t, m)
	svc := newTestService(t, m)
	pair, err := svc.Login(context.Background(), "exploitant@optiligne.test", "motdepasse1")
	if err != nil {
		t.Fatal(err)
	}
	if pair.AccessToken == "" || pair.RefreshToken == "" || pair.User.OperatorCode != "transavold" {
		t.Fatalf("pair %+v", pair)
	}
	cl, err := svc.ParseAccess(pair.AccessToken)
	if err != nil || cl.Email != "exploitant@optiligne.test" {
		t.Fatalf("parse %v %+v", err, cl)
	}
	next, err := svc.Refresh(context.Background(), pair.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if next.AccessToken == pair.AccessToken {
		t.Fatal("le refresh doit émettre un nouvel access")
	}
	_, err = svc.Refresh(context.Background(), pair.RefreshToken)
	if err != auth.ErrInvalidToken {
		t.Fatalf("ancien refresh encore valide: %v", err)
	}
}

func TestParseAccess_RefuseRefresh(t *testing.T) {
	m := newMem()
	seedUser(t, m)
	svc := newTestService(t, m)
	pair, err := svc.Login(context.Background(), "exploitant@optiligne.test", "motdepasse1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ParseAccess(pair.RefreshToken); err != auth.ErrUnauthorized {
		t.Fatalf("err = %v", err)
	}
}

func TestSeedAdmin_CreeUneFois(t *testing.T) {
	m := newMem()
	ctx := context.Background()

	cfg := &config.Config{
		AdminEmail:        "seed@optiligne.test",
		AdminPassword:     "motdepasse1",
		AdminOperatorCode: "transavold",
		AdminDepotCode:    "fluo57",
	}

	if err := auth.SeedAdmin(ctx, m, cfg); err != nil {
		t.Fatal(err)
	}

	if err := auth.SeedAdmin(ctx, m, cfg); err != nil {
		t.Fatal(err)
	}

	u, err := m.FindByEmail(ctx, "seed@optiligne.test")
	if err != nil || u.DepotCode != "fluo57" {
		t.Fatalf("%v %+v", err, u)
	}
}

func TestSeedAdmin_CompleteDepotManquant(t *testing.T) {
	m := newMem()
	ctx := context.Background()

	hash, err := bcrypt.GenerateFromPassword(
		[]byte("motdepasse1"),
		bcrypt.MinCost,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := m.CreateUser(ctx, &models.AdminUser{
		ID:           id.New(),
		Email:        "seed@optiligne.test",
		PasswordHash: string(hash),
		OperatorCode: "transavold",
		DepotCode:    "",
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		AdminEmail:        "seed@optiligne.test",
		AdminPassword:     "motdepasse1",
		AdminOperatorCode: "transavold",
		AdminDepotCode:    "fluo57",
	}

	if err := auth.SeedAdmin(ctx, m, cfg); err != nil {
		t.Fatal(err)
	}

	u, err := m.FindByEmail(ctx, "seed@optiligne.test")
	if err != nil || u.DepotCode != "fluo57" {
		t.Fatalf("dépôt non complété: %v %+v", err, u)
	}
}

func TestLogout_Revoque(t *testing.T) {
	m := newMem()
	seedUser(t, m)
	svc := newTestService(t, m)
	pair, _ := svc.Login(context.Background(), "exploitant@optiligne.test", "motdepasse1")
	if err := svc.Logout(context.Background(), pair.RefreshToken); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), pair.RefreshToken); err != auth.ErrInvalidToken {
		t.Fatalf("err = %v", err)
	}
}

func TestParseAccess_Expire(t *testing.T) {
	m := newMem()
	seedUser(t, m)
	svc := newTestService(t, m)
	pair, _ := svc.Login(context.Background(), "exploitant@optiligne.test", "motdepasse1")
	time.Sleep(10 * time.Millisecond)
	if _, err := svc.ParseAccess(pair.AccessToken); err != nil {
		t.Fatal(err)
	}
}

func TestNewService_ValidatesJWTConfiguration(t *testing.T) {
	validAccess := strings.Repeat("a", 32)
	validRefresh := strings.Repeat("b", 32)

	tests := []struct {
		name    string
		access  string
		refresh string
		wantErr bool
	}{
		{
			name:    "missing access secret",
			refresh: validRefresh,
			wantErr: true,
		},
		{
			name:    "missing refresh secret",
			access:  validAccess,
			wantErr: true,
		},
		{
			name:    "short access secret",
			access:  "short",
			refresh: validRefresh,
			wantErr: true,
		},
		{
			name:    "short refresh secret",
			access:  validAccess,
			refresh: "short",
			wantErr: true,
		},
		{
			name:    "blank access secret",
			access:  strings.Repeat(" ", 32),
			refresh: validRefresh,
			wantErr: true,
		},
		{
			name:    "blank refresh secret",
			access:  validAccess,
			refresh: strings.Repeat(" ", 32),
			wantErr: true,
		},
		{
			name:    "identical secrets",
			access:  validAccess,
			refresh: validAccess,
			wantErr: true,
		},
		{
			name:    "valid distinct secrets",
			access:  validAccess,
			refresh: validRefresh,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				JWTAccessSecret:  tt.access,
				JWTRefreshSecret: tt.refresh,
			}

			svc, err := auth.NewService(newMem(), cfg)

			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}

				if svc != nil {
					t.Fatal("expected a nil service")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if svc == nil {
				t.Fatal("expected a valid service")
			}
		})
	}
}

func newTestService(t *testing.T, store auth.Store) *auth.Service {
	t.Helper()

	svc, err := auth.NewService(store, testCfg())
	if err != nil {
		t.Fatalf("cannot create auth service: %v", err)
	}

	return svc
}

func TestNewService_RejectsNilConfiguration(t *testing.T) {
	svc, err := auth.NewService(newMem(), nil)

	if err == nil {
		t.Fatal("expected an error")
	}

	if svc != nil {
		t.Fatal("expected a nil service")
	}
}
