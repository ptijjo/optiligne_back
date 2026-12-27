package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/admin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/catalog"
	"github.com/ptijjo/optiligne_back/internal/database"
	"github.com/ptijjo/optiligne_back/internal/guidance"
	"github.com/ptijjo/optiligne_back/internal/importjobs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networks"
	"github.com/ptijjo/optiligne_back/internal/ws"
	"gorm.io/gorm"
)

// App agrège les dépendances runtime.
type App struct {
	cfg          *config.Config
	db           *gorm.DB
	router       *gin.Engine
	auth         *auth.Handler
	catalog      *catalog.Handler
	guidance     *guidance.Handler
	admin        *admin.Handler
	hub          *ws.Hub
	networks     *networks.Handler
	importJobs   *importjobs.Handler
	importWorker *importjobs.Worker
}

// Run charge la config, monte l'appli et écoute HTTP.
func Run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	application, err := New(cfg)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)

	defer stop()

	workerDone := make(chan struct{})

	go func() {
		defer close(workerDone)

		if application.importWorker != nil {
			application.importWorker.Run(ctx)
		}
	}()

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           application.router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serverErrors := make(chan error, 1)

	go func() {
		log.Printf("HTTP server listening on %s", server.Addr)

		serverErrors <- server.ListenAndServe()
	}()

	var runErr error

	select {
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}

	case <-ctx.Done():
		log.Print("Shutdown requested")
	}

	stop()

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)

	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		runErr = errors.Join(runErr, err)
	}

	select {
	case <-workerDone:

	case <-shutdownCtx.Done():
		runErr = errors.Join(
			runErr,
			shutdownCtx.Err(),
		)
	}

	return runErr
}

// New assemble la DB, les modules et le router.
func New(cfg *config.Config) (*App, error) {
	if err := cfg.ValidateJWT(); err != nil {
		return nil, fmt.Errorf("config JWT: %w", err)
	}

	if cfg.AppEnv == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	db, err := database.Connect(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}

	if err := models.AutoMigrate(db); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	catSvc := catalog.NewService(
		catalog.NewRepository(db),
		cfg.ScopeOperatorID,
	)

	guideSvc := guidance.NewService(
		db,
		guidance.SystemClock{},
		cfg.GuidanceOffRouteM,
		cfg.ScopeOperatorID,
	)

	authRepo := auth.NewRepository(db)

	authSvc, err := auth.NewService(authRepo, cfg)
	if err != nil {
		return nil, fmt.Errorf("auth service: %w", err)
	}

	if err := auth.SeedAdmin(
		context.Background(),
		authRepo,
		cfg,
	); err != nil {
		log.Printf("seed admin: %v", err)
	}

	adminSvc := admin.NewService(
		admin.NewRepository(db),
		admin.NewOSRM(cfg.OSRMURL),
		admin.NewGTFSFiles(cfg.GTFSDataDir),
		guideSvc,
		cfg.ScopeOperatorID,
	)

	// Initialisation du module d'import GTFS.
	var importJobsHandler *importjobs.Handler
	var importWorker *importjobs.Worker

	if cfg.GTFSImportDir != "" {
		storage, err := importjobs.NewArchiveStore(
			cfg.GTFSImportDir,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"GTFS import storage: %w",
				err,
			)
		}

		repo := importjobs.NewRepository(db)

		importJobsHandler = importjobs.NewHandler(
			repo,
			storage,
			authSvc,
		)

		importWorker = importjobs.NewWorker(
			repo,
			importjobs.NewProcessor(db, storage),
		)
	}

	application := &App{
		cfg:      cfg,
		db:       db,
		auth:     auth.NewHandler(authSvc),
		catalog:  catalog.NewHandler(catSvc),
		guidance: guidance.NewHandler(guideSvc),
		admin:    admin.NewHandler(adminSvc, authSvc),

		hub: ws.NewHub(
			guideSvc,
			cfg.WSAllowedOrigins,
		),

		networks: networks.NewHandler(
			networks.NewRepository(db),
			authSvc,
		),

		importJobs:   importJobsHandler,
		importWorker: importWorker,
	}

	application.router = newRouter(application)

	return application, nil

	application.router = newRouter(application)

	return application, nil
}
