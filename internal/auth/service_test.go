package auth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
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

type forbiddenStore struct {
	auth.Store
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

func (m *memStore) FindByID(
	_ context.Context,
	userID string,
) (*models.AdminUser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	u, ok := m.users[userID]

	if !ok {
		return nil, auth.ErrUserNotFound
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

func TestParseAccess_ExpirationBoundary(t *testing.T) {
	ctx := context.Background()

	m := newMem()
	user := seedUser(t, m)

	svc := newTestService(t, m)

	issuedAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	now := issuedAt

	auth.SetClockForTest(svc, func() time.Time {
		return now
	})

	pair, err := svc.Login(
		ctx,
		"exploitant@optiligne.test",
		"motdepasse1",
	)
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	expiresAt := issuedAt.Add(15 * time.Minute)

	tests := []struct {
		name    string
		at      time.Time
		wantErr bool
	}{
		{
			name:    "at issuance",
			at:      issuedAt,
			wantErr: false,
		},
		{
			name:    "during validity",
			at:      issuedAt.Add(7 * time.Minute),
			wantErr: false,
		},
		{
			name:    "one second before expiration",
			at:      expiresAt.Add(-time.Second),
			wantErr: false,
		},
		{
			name:    "exact expiration",
			at:      expiresAt,
			wantErr: true,
		},
		{
			name:    "one second after expiration",
			at:      expiresAt.Add(time.Second),
			wantErr: true,
		},
		{
			name:    "five minutes after expiration",
			at:      expiresAt.Add(5 * time.Minute),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now = tt.at

			claims, err := svc.ParseAccess(
				pair.AccessToken,
			)

			if tt.wantErr {
				if !errors.Is(err, auth.ErrUnauthorized) {
					t.Fatalf(
						"expected ErrUnauthorized, got %v",
						err,
					)
				}

				if claims != (auth.Claims{}) {
					t.Error("expected empty claims")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if claims.Sub != user.ID {
				t.Error("unexpected subject")
			}

			if claims.Email != user.Email {
				t.Error("unexpected email")
			}

			if claims.OperatorCode != user.OperatorCode {
				t.Error("unexpected operator code")
			}

			if claims.DepotCode != user.DepotCode {
				t.Error("unexpected depot code")
			}

			if claims.Typ != "access" {
				t.Error("unexpected token type")
			}

			if claims.JTI == "" {
				t.Error("expected non-empty token ID")
			}

			if claims.Iat != issuedAt.Unix() {
				t.Error("unexpected issuance date")
			}

			if claims.Exp != expiresAt.Unix() {
				t.Error("unexpected expiration date")
			}
		})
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

func TestRefresh_StoredExpirationBoundary(t *testing.T) {
	tests := []struct {
		name    string
		offset  time.Duration
		wantErr bool
	}{
		{
			name:    "before stored expiration",
			offset:  -time.Second,
			wantErr: false,
		},
		{
			name:    "exact stored expiration",
			offset:  0,
			wantErr: true,
		},
		{
			name:    "after stored expiration",
			offset:  time.Second,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			m := newMem()
			seedUser(t, m)

			svc := newTestService(t, m)

			issuedAt := time.Date(
				2020, time.January, 1,
				12, 0, 0, 0, time.UTC,
			)

			now := issuedAt

			auth.SetClockForTest(svc, func() time.Time {
				return now
			})

			pair, err := svc.Login(
				ctx,
				"exploitant@optiligne.test",
				"motdepasse1",
			)
			if err != nil {
				t.Fatalf("login: %v", err)
			}

			storedExpiration := issuedAt.Add(
				5 * time.Minute,
			)

			m.mu.Lock()

			if len(m.refresh) != 1 {
				m.mu.Unlock()
				t.Fatal("expected exactly one refresh token")
			}

			var tokenHash string

			for hash, row := range m.refresh {
				tokenHash = hash
				row.ExpiresAt = storedExpiration
			}

			m.mu.Unlock()

			now = storedExpiration.Add(tt.offset)

			next, err := svc.Refresh(
				ctx,
				pair.RefreshToken,
			)

			if tt.wantErr {
				if !errors.Is(err, auth.ErrInvalidToken) {
					t.Errorf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}

				if next != nil {
					t.Error("expected no new token pair")
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				if next == nil {
					t.Fatal("expected a new token pair")
				}

				if next.AccessToken == "" ||
					next.RefreshToken == "" {
					t.Error("expected non-empty tokens")
				}

				if next.RefreshToken == pair.RefreshToken {
					t.Error("expected a rotated refresh token")
				}
			}

			m.mu.Lock()
			defer m.mu.Unlock()

			expectedCount := 2

			if tt.wantErr {
				expectedCount = 1
			}

			if len(m.refresh) != expectedCount {
				t.Errorf(
					"expected %d stored refresh tokens, got %d",
					expectedCount,
					len(m.refresh),
				)
			}

			row, ok := m.refresh[tokenHash]
			if !ok {
				t.Fatal("original refresh token is missing")
			}

			if row.Revoked != !tt.wantErr {
				t.Errorf(
					"unexpected revocation state: %v",
					row.Revoked,
				)
			}

			if !row.ExpiresAt.Equal(storedExpiration) {
				t.Error("stored expiration must remain unchanged")
			}

			if !tt.wantErr {
				for hash, newRow := range m.refresh {
					if hash == tokenHash {
						continue
					}

					if newRow.Revoked {
						t.Error("new refresh token must not be revoked")
					}

					if newRow.UserID != row.UserID {
						t.Error("new refresh token belongs to another user")
					}

					expectedExpiration := now.Add(
						7 * 24 * time.Hour,
					)

					if !newRow.ExpiresAt.Equal(expectedExpiration) {
						t.Error("unexpected new refresh expiration")
					}
				}
			}
		})
	}
}

func TestParseAccess_RejectsRefreshToken(t *testing.T) {
	ctx := context.Background()

	store := newMem()
	user := seedUser(t, store)
	svc := newTestService(t, store)

	issuedAt := time.Date(
		2020,
		time.January,
		1,
		12, 0, 0, 0,
		time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return issuedAt
	})

	pair, err := svc.Login(
		ctx,
		user.Email,
		"motdepasse1",
	)
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	if pair == nil {
		t.Fatal("expected token pair")
	}

	if pair.AccessToken == "" || pair.RefreshToken == "" {
		t.Fatal("expected non-empty tokens")
	}

	// Contrôle positif : l'access token doit être accepté.
	accessClaims, err := svc.ParseAccess(pair.AccessToken)
	if err != nil {
		t.Fatalf("parse valid access token: %v", err)
	}

	if accessClaims.Sub != user.ID {
		t.Errorf(
			"unexpected subject: %s",
			accessClaims.Sub,
		)
	}

	if accessClaims.Typ != "access" {
		t.Errorf(
			"unexpected token type: %s",
			accessClaims.Typ,
		)
	}

	// Contrôle négatif : le refresh token doit être rejeté.
	claims, err := svc.ParseAccess(pair.RefreshToken)

	if !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf(
			"expected ErrUnauthorized, got %v",
			err,
		)
	}

	if claims != (auth.Claims{}) {
		t.Error("expected empty claims")
	}
}

func TestRefresh_RejectsAccessToken(t *testing.T) {
	ctx := context.Background()

	store := newMem()
	user := seedUser(t, store)
	svc := newTestService(t, store)

	issuedAt := time.Date(
		2020,
		time.January,
		1,
		12, 0, 0, 0,
		time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return issuedAt
	})

	pair, err := svc.Login(
		ctx,
		user.Email,
		"motdepasse1",
	)
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	if pair == nil {
		t.Fatal("expected token pair")
	}

	if pair.AccessToken == "" || pair.RefreshToken == "" {
		t.Fatal("expected non-empty tokens")
	}

	// Contrôle positif : l'access token est valide.
	if _, err := svc.ParseAccess(pair.AccessToken); err != nil {
		t.Fatalf("parse valid access token: %v", err)
	}

	// Vérification de l'état initial du stockage.
	if len(store.refresh) != 1 {
		t.Fatalf(
			"expected one refresh token, got %d",
			len(store.refresh),
		)
	}

	var originalHash string
	var originalExpiration time.Time

	for hash, row := range store.refresh {
		originalHash = hash
		originalExpiration = row.ExpiresAt

		if row.Revoked {
			t.Fatal("original refresh token is revoked")
		}
	}

	// Tentative de renouvellement avec un access token.
	nextPair, err := svc.Refresh(
		ctx,
		pair.AccessToken,
	)

	if !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if nextPair != nil {
		t.Error("expected no token pair")
	}

	// Vérification de l'absence de mutation.
	if len(store.refresh) != 1 {
		t.Errorf(
			"expected one refresh token, got %d",
			len(store.refresh),
		)
	}

	original, exists := store.refresh[originalHash]
	if !exists {
		t.Fatal("original refresh token was removed")
	}

	if original.Revoked {
		t.Error("original refresh token was revoked")
	}

	if !original.ExpiresAt.Equal(originalExpiration) {
		t.Error("original expiration was modified")
	}

	if original.UserID != user.ID {
		t.Error("original user ID was modified")
	}
}

func TestParseAccess_RejectsWrongTokenType(t *testing.T) {
	store := newMem()
	svc := newTestService(t, store)

	issuedAt := time.Date(
		2020,
		time.January,
		1,
		12, 0, 0, 0,
		time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return issuedAt
	})

	secret := []byte(testCfg().JWTAccessSecret)

	claims := auth.Claims{
		Sub: "user-123",
		Typ: "refresh",
		JTI: "test-token-123",
		Iat: issuedAt.Unix(),
		Exp: issuedAt.Add(15 * time.Minute).Unix(),
	}

	token := jwt.NewWithClaims(
		jwt.SigningMethodHS256,
		claims,
	)

	signedToken, err := token.SignedString(secret)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	// Contrôle positif : la signature et les claims
	// sont valides indépendamment de ParseAccess.
	parsed, err := jwt.ParseWithClaims(
		signedToken,
		&auth.Claims{},
		func(token *jwt.Token) (any, error) {
			return secret, nil
		},
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(func() time.Time {
			return issuedAt
		}),
	)

	if err != nil {
		t.Fatalf("validate signed token: %v", err)
	}

	if parsed == nil || !parsed.Valid {
		t.Fatal("expected a valid signed token")
	}

	// Le service doit néanmoins refuser ce type.
	actual, err := svc.ParseAccess(signedToken)

	if !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf(
			"expected ErrUnauthorized, got %v",
			err,
		)
	}

	if actual != (auth.Claims{}) {
		t.Error("expected empty claims")
	}
}

type refreshLookupSpy struct {
	auth.Store
	findRefreshCalls int
}

func (s *refreshLookupSpy) FindRefresh(
	ctx context.Context,
	hash string,
) (*models.RefreshToken, error) {
	s.findRefreshCalls++

	return s.Store.FindRefresh(ctx, hash)
}

func TestRefresh_RejectsWrongTokenType(t *testing.T) {
	ctx := context.Background()

	store := &refreshLookupSpy{
		Store: newMem(),
	}

	svc := newTestService(t, store)

	issuedAt := time.Date(
		2020,
		time.January,
		1,
		12, 0, 0, 0,
		time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return issuedAt
	})

	secret := []byte(testCfg().JWTRefreshSecret)

	claims := auth.Claims{
		Sub: "user-123",
		Typ: "access",
		JTI: "test-token-123",
		Iat: issuedAt.Unix(),
		Exp: issuedAt.Add(15 * time.Minute).Unix(),
	}

	token := jwt.NewWithClaims(
		jwt.SigningMethodHS256,
		claims,
	)

	signedToken, err := token.SignedString(secret)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	// Contrôle positif : le token est
	// cryptographiquement valide.
	parsed, err := jwt.ParseWithClaims(
		signedToken,
		&auth.Claims{},
		func(token *jwt.Token) (any, error) {
			return secret, nil
		},
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(func() time.Time {
			return issuedAt
		}),
	)

	if err != nil {
		t.Fatalf("validate signed token: %v", err)
	}

	if parsed == nil || !parsed.Valid {
		t.Fatal("expected a valid signed token")
	}

	// Le service doit refuser le mauvais type.
	pair, err := svc.Refresh(ctx, signedToken)

	if !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if pair != nil {
		t.Error("expected no token pair")
	}

	// Le rejet doit intervenir avant
	// toute recherche de session.
	if store.findRefreshCalls != 0 {
		t.Errorf(
			"expected zero FindRefresh calls, got %d",
			store.findRefreshCalls,
		)
	}
}

func TestRefresh_InvalidTokensNeverAccessStore(t *testing.T) {
	ctx := context.Background()

	svc := newTestService(t, &forbiddenStore{})

	issuedAt := time.Date(
		2020,
		time.January,
		1,
		12, 0, 0, 0,
		time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return issuedAt
	})

	secret := []byte(testCfg().JWTRefreshSecret)

	validClaims := auth.Claims{
		Sub: "user-123",
		Typ: "refresh",
		JTI: "test-token-123",
		Iat: issuedAt.Unix(),
		Exp: issuedAt.Add(7 * 24 * time.Hour).Unix(),
	}

	sign := func(
		t *testing.T,
		claims auth.Claims,
		key []byte,
	) string {
		t.Helper()

		token := jwt.NewWithClaims(
			jwt.SigningMethodHS256,
			claims,
		)

		signed, err := token.SignedString(key)
		if err != nil {
			t.Fatalf("sign token: %v", err)
		}

		return signed
	}

	expiredClaims := validClaims
	expiredClaims.Iat = issuedAt.Add(-time.Hour).Unix()
	expiredClaims.Exp = issuedAt.Add(-time.Second).Unix()

	futureClaims := validClaims
	futureClaims.Iat = issuedAt.Add(time.Minute).Unix()

	wrongTypeClaims := validClaims
	wrongTypeClaims.Typ = "access"

	tests := []struct {
		name  string
		token string
	}{
		{
			name:  "empty_token",
			token: "",
		},
		{
			name:  "malformed_token",
			token: "invalid.jwt",
		},
		{
			name: "wrong_signature",
			token: sign(
				t,
				validClaims,
				[]byte("wrong-secret-0123456789-abcdef"),
			),
		},
		{
			name:  "expired_token",
			token: sign(t, expiredClaims, secret),
		},
		{
			name:  "future_issued_at",
			token: sign(t, futureClaims, secret),
		},
		{
			name:  "wrong_token_type",
			token: sign(t, wrongTypeClaims, secret),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pair, err := svc.Refresh(ctx, tt.token)

			if !errors.Is(err, auth.ErrInvalidToken) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}

			if pair != nil {
				t.Error("expected no token pair")
			}
		})
	}
}
