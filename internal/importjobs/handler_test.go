package importjobs

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
)

func TestHandler_ImportLifecycle(t *testing.T) {
	db := newTestDB(t, false)

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Région Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	if err := db.Create(&network).Error; err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()

	storage, err := NewArchiveStore(root)
	if err != nil {
		t.Fatal(err)
	}

	repo := NewRepository(db)
	handler := NewHandler(repo, storage, nil)

	router := gin.New()

	// Identité authentifiée simulée pour le test métier.
	router.Use(func(c *gin.Context) {
		c.Set("auth", auth.Claims{
			Sub: "admin-test",
		})
		c.Next()
	})

	router.POST(
		"/admin/networks/:networkId/imports",
		handler.upload,
	)

	router.GET(
		"/admin/networks/:networkId/imports",
		handler.list,
	)

	router.GET(
		"/admin/networks/:networkId/imports/:jobId",
		handler.get,
	)

	endpoint := "/admin/networks/network-rge/imports"
	content := "GTFS test archive"

	var job JobResponse

	t.Run("upload_archive", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			newUploadRequest(t, endpoint, "rge.zip", content),
		)

		if rec.Code != http.StatusAccepted {
			t.Fatalf(
				"expected 202, got %d: %s",
				rec.Code,
				rec.Body.String(),
			)
		}

		var envelope struct {
			Data JobResponse `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&envelope,
		); err != nil {
			t.Fatal(err)
		}

		job = envelope.Data

		if job.ID == "" ||
			job.Status != models.ImportPending ||
			job.NetworkID != network.ID ||
			job.RequestedBy != "admin-test" {
			t.Fatalf("unexpected job: %+v", job)
		}

		archivePath, err := storage.Path(job.ID)
		if err != nil {
			t.Fatal(err)
		}

		saved, err := os.ReadFile(archivePath)
		if err != nil {
			t.Fatal(err)
		}

		if string(saved) != content {
			t.Fatal("stored archive content does not match")
		}
	})

	if job.ID == "" {
		t.Fatal("upload must succeed before testing the lifecycle")
	}

	t.Run("duplicate_upload", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			newUploadRequest(t, endpoint, "another.zip", content),
		)

		if rec.Code != http.StatusConflict {
			t.Fatalf(
				"expected 409, got %d: %s",
				rec.Code,
				rec.Body.String(),
			)
		}

		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}

		if len(entries) != 1 {
			t.Fatalf(
				"expected one stored archive, got %d",
				len(entries),
			)
		}
	})

	t.Run("get_import", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			httptest.NewRequest(
				http.MethodGet,
				endpoint+"/"+job.ID,
				nil,
			),
		)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}

		if strings.Contains(
			rec.Body.String(),
			"lease_token",
		) {
			t.Fatal("lease token must not be exposed")
		}
	})

	t.Run("list_imports", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			httptest.NewRequest(
				http.MethodGet,
				endpoint,
				nil,
			),
		)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}

		var envelope struct {
			Data []JobResponse `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&envelope,
		); err != nil {
			t.Fatal(err)
		}

		if len(envelope.Data) != 1 ||
			envelope.Data[0].ID != job.ID {
			t.Fatal("unexpected import history")
		}
	})

	t.Run("wrong_network", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			httptest.NewRequest(
				http.MethodGet,
				"/admin/networks/network-other/imports/"+job.ID,
				nil,
			),
		)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("invalid_extension", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			newUploadRequest(t, endpoint, "rge.txt", content),
		)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("unknown_network", func(t *testing.T) {
		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			newUploadRequest(
				t,
				"/admin/networks/unknown/imports",
				"rge.zip",
				content,
			),
		)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("archive_too_large", func(t *testing.T) {
		storage.maxBytes = 8

		rec := httptest.NewRecorder()

		router.ServeHTTP(
			rec,
			newUploadRequest(
				t,
				endpoint,
				"rge.zip",
				"123456789",
			),
		)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d", rec.Code)
		}
	})
}

func TestHandler_RequiresAuthentication(t *testing.T) {
	handler := NewHandler(nil, nil, nil)

	router := gin.New()
	handler.RegisterRoutes(router)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{
			http.MethodPost,
			"/admin/networks/network-rge/imports",
		},
		{
			http.MethodGet,
			"/admin/networks/network-rge/imports",
		},
		{
			http.MethodGet,
			"/admin/networks/network-rge/imports/job-1",
		},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()

			router.ServeHTTP(
				rec,
				httptest.NewRequest(
					tc.method,
					tc.path,
					nil,
				),
			)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d", rec.Code)
			}
		})
	}
}

func newUploadRequest(
	t *testing.T,
	endpoint string,
	filename string,
	content string,
) *http.Request {
	t.Helper()

	var body bytes.Buffer

	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := part.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodPost,
		endpoint,
		&body,
	)

	req.Header.Set(
		"Content-Type",
		writer.FormDataContentType(),
	)

	return req
}
