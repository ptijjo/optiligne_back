package importjobs

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

type JobRepository interface {
	FindNetwork(
		ctx context.Context,
		networkID string,
	) (*models.Network, error)

	Enqueue(
		ctx context.Context,
		jobID string,
		networkID string,
		requestedBy string,
		archiveName string,
		archiveBytes int64,
	) (*models.GTFSImportJob, error)

	FindByID(
		ctx context.Context,
		jobID string,
	) (*models.GTFSImportJob, error)

	ListByNetwork(
		ctx context.Context,
		networkID string,
	) ([]models.GTFSImportJob, error)
}

type Handler struct {
	repo    JobRepository
	storage *ArchiveStore
	authSvc *auth.Service
}

func NewHandler(
	repo JobRepository,
	storage *ArchiveStore,
	authSvc *auth.Service,
) *Handler {
	return &Handler{
		repo:    repo,
		storage: storage,
		authSvc: authSvc,
	}
}

func (h *Handler) RegisterRoutes(r *gin.Engine) {
	g := r.Group("/admin/networks")
	g.Use(auth.Bearer(h.authSvc))

	// Fail closed if a production repository was not supplied.
	var db *gorm.DB
	scoped := *h
	if repo, ok := h.repo.(*Repository); ok && repo != nil {
		db = repo.db
		scoped.repo = &authorizedJobRepository{Repository: repo, db: db}
	}
	g.Use(networkaccess.Require(db))
	g.POST("/:networkId/imports", scoped.upload)
	g.GET("/:networkId/imports", scoped.list)
	g.GET("/:networkId/imports/:jobId", scoped.get)
}

func (h *Handler) upload(c *gin.Context) {
	ctx := c.Request.Context()

	value, exists := c.Get("auth")
	claims, valid := value.(auth.Claims)

	if !exists || !valid || claims.Sub == "" {
		response.Error(
			c, http.StatusUnauthorized,
			"unauthorized", "Authentification requise.",
		)
		return
	}

	network, err := h.repo.FindNetwork(
		ctx,
		c.Param("networkId"),
	)
	if err != nil {
		writeImportError(c, err)
		return
	}

	if !network.Enabled {
		response.Error(
			c, http.StatusConflict,
			"network_disabled", "Ce réseau est désactivé.",
		)
		return
	}

	// Limite de l'archive + marge pour l'enveloppe multipart.
	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		h.storage.maxBytes+1024*1024,
	)

	multipartReader, err := c.Request.MultipartReader()
	if err != nil {
		writeUploadError(c, err)
		return
	}

	part, err := multipartReader.NextPart()
	if err != nil {
		writeUploadError(c, err)
		return
	}

	originalName := path.Base(
		strings.ReplaceAll(part.FileName(), `\`, "/"),
	)

	if part.FormName() != "file" ||
		!utf8.ValidString(originalName) ||
		utf8.RuneCountInString(originalName) > 255 ||
		!strings.EqualFold(path.Ext(originalName), ".zip") {
		response.Error(
			c, http.StatusBadRequest,
			"invalid_archive", "Une archive ZIP est requise.",
		)
		return
	}

	stored, err := h.storage.Save(ctx, part)
	if err != nil {
		switch {
		case errors.Is(err, ErrArchiveTooLarge),
			errors.Is(err, ErrEmptyArchive):
			writeUploadError(c, err)

		default:
			var sizeError *http.MaxBytesError

			if errors.As(err, &sizeError) ||
				errors.Is(err, io.ErrUnexpectedEOF) {
				writeUploadError(c, err)
			} else {
				writeImportError(c, err)
			}
		}
		return
	}

	// Un seul fichier est accepté dans la requête.
	_, err = multipartReader.NextPart()

	if err != io.EOF {
		h.removeArchive(stored.JobID)
		writeUploadError(c, err)
		return
	}

	if err := ctx.Err(); err != nil {
		h.removeArchive(stored.JobID)
		return
	}

	job, err := h.repo.Enqueue(
		ctx,
		stored.JobID,
		network.ID,
		claims.Sub,
		originalName,
		stored.Size,
	)
	if err != nil {
		if errors.Is(err, networkaccess.ErrForbidden) ||
			errors.Is(err, ErrOpenJob) ||
			errors.Is(err, ErrInvalidJob) {
			h.removeArchive(stored.JobID)
		}

		// En cas d'erreur DB ambiguë, conserver l'archive.
		// Le job a potentiellement été enregistré.
		writeImportError(c, err)
		return
	}

	c.JSON(http.StatusAccepted, gin.H{
		"data": toJobResponse(*job),
	})
}

func (h *Handler) list(c *gin.Context) {
	ctx := c.Request.Context()
	networkID := c.Param("networkId")

	if _, err := h.repo.FindNetwork(ctx, networkID); err != nil {
		writeImportError(c, err)
		return
	}

	jobs, err := h.repo.ListByNetwork(ctx, networkID)
	if err != nil {
		writeImportError(c, err)
		return
	}

	out := make([]JobResponse, 0, len(jobs))

	for _, job := range jobs {
		out = append(out, toJobResponse(job))
	}

	response.OK(c, out)
}

func (h *Handler) get(c *gin.Context) {
	job, err := h.repo.FindByID(
		c.Request.Context(),
		c.Param("jobId"),
	)
	if err != nil {
		writeImportError(c, err)
		return
	}

	if job.NetworkID != c.Param("networkId") {
		writeImportError(c, gorm.ErrRecordNotFound)
		return
	}

	response.OK(c, toJobResponse(*job))
}

func (h *Handler) removeArchive(jobID string) {
	if err := h.storage.Remove(jobID); err != nil {
		log.Printf("import archive cleanup failed: job=%s", jobID)
	}
}

func writeUploadError(c *gin.Context, err error) {
	var sizeError *http.MaxBytesError

	if errors.Is(err, ErrArchiveTooLarge) ||
		errors.As(err, &sizeError) {
		response.Error(
			c, http.StatusRequestEntityTooLarge,
			"archive_too_large", "Archive trop volumineuse.",
		)
		return
	}

	response.Error(
		c, http.StatusBadRequest,
		"invalid_archive", "Archive ou requête invalide.",
	)
}

func writeImportError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, networkaccess.ErrForbidden):
		networkaccess.WriteForbidden(c)
		return

	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Error(
			c, http.StatusNotFound,
			"not_found", "Ressource introuvable.",
		)

	case errors.Is(err, ErrOpenJob):
		response.Error(
			c, http.StatusConflict,
			"network_import_already_open",
			"Un import est déjà en attente ou en cours.",
		)

	default:
		log.Printf("GTFS import request failed: %v", err)

		response.Error(
			c, http.StatusInternalServerError,
			"internal", "Erreur interne.",
		)
	}
}
