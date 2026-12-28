package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestLegacyEditorHTTPConflict(t *testing.T) {
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	writeAdminErr(ctx, fmt.Errorf("wrapped: %w", ErrLegacyEditorReadOnly))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "legacy_editor_read_only") {
		t.Fatalf("unexpected HTTP response: %d %s", rec.Code, rec.Body.String())
	}
}
