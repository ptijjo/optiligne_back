package networks

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

const (
	maxDecisionBodyBytes = 4 * 1024
	maxApplyBodyBytes    = 1024 * 1024
)

type reconciliationPositionRequest struct {
	Lat *float64 `json:"lat"`
	Lon *float64 `json:"lon"`
}

type reconciliationDecisionRequest struct {
	Action           overrides.ReconciliationChoice `json:"action"`
	ExpectedRevision *int64                         `json:"expectedRevision"`
	CustomPosition   *reconciliationPositionRequest `json:"customPosition"`
}

type expectedReconciliationDecision struct {
	ItemID   string `json:"itemId"`
	Revision int64  `json:"revision"`
}

type reconciliationApplyRequest struct {
	ExpectedDecisions *[]expectedReconciliationDecision `json:"expectedDecisions"`
}

func reconciliationActor(c *gin.Context) (string, bool) {
	rawClaims, ok := c.Get("auth")

	if ok {
		claims, valid := rawClaims.(auth.Claims)

		if valid && strings.TrimSpace(claims.Sub) != "" {
			return claims.Sub, true
		}
	}

	response.Error(
		c,
		http.StatusUnauthorized,
		"unauthorized",
		"Authentification requise.",
	)

	return "", false
}

// decodeReconciliationJSON borne la taille du corps
// et refuse les champs inconnus ou les objets supplémentaires.
func decodeReconciliationJSON(
	c *gin.Context,
	destination any,
	maxBytes int64,
) bool {
	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		maxBytes,
	)

	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()

	err := decoder.Decode(destination)

	if err == nil {
		var extra json.RawMessage

		err = decoder.Decode(&extra)

		if errors.Is(err, io.EOF) {
			return true
		}
	}

	var sizeError *http.MaxBytesError

	if errors.As(err, &sizeError) {
		response.Error(
			c,
			http.StatusRequestEntityTooLarge,
			"request_too_large",
			"Le corps de la requête est trop volumineux.",
		)

		return false
	}

	response.Error(
		c,
		http.StatusBadRequest,
		"invalid_request",
		"Corps JSON invalide.",
	)

	return false
}

func (h *Handler) recordReconciliationDecision(
	c *gin.Context,
) {
	author, ok := reconciliationActor(c)
	if !ok {
		return
	}

	var req reconciliationDecisionRequest

	if !decodeReconciliationJSON(
		c,
		&req,
		maxDecisionBodyBytes,
	) {
		return
	}

	if req.ExpectedRevision == nil ||
		*req.ExpectedRevision < 0 ||
		req.Action == "" {
		writeReconciliationErr(
			c,
			overrides.ErrInvalidDecision,
		)
		return
	}

	var custom *overrides.Position

	if req.CustomPosition != nil {
		if req.CustomPosition.Lat == nil ||
			req.CustomPosition.Lon == nil {
			writeReconciliationErr(
				c,
				overrides.ErrInvalidDecision,
			)
			return
		}

		custom = &overrides.Position{
			Lat: *req.CustomPosition.Lat,
			Lon: *req.CustomPosition.Lon,
		}

		if !custom.Valid() {
			writeReconciliationErr(
				c,
				overrides.ErrInvalidDecision,
			)
			return
		}
	}

	ctx := c.Request.Context()
	decision, err := editorMutation(h, ctx, author, c.Param("networkId"), func(tx *gorm.DB) (*models.GTFSReconciliationDecision, error) {
		return overrides.NewRepository(tx).RecordReconciliationDecision(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("runId"),
			c.Param("itemId"),
			author,
			*req.ExpectedRevision,
			req.Action,
			custom,
		)
	})
	if err != nil {
		writeReconciliationErr(c, err)
		return
	}

	var selectedValue json.RawMessage

	if decision.SelectedValue != nil {
		selectedValue = json.RawMessage(
			*decision.SelectedValue,
		)
	}

	c.JSON(http.StatusCreated, gin.H{
		"data": gin.H{
			"id":            decision.ID,
			"itemId":        decision.ItemID,
			"revision":      decision.Revision,
			"action":        decision.Action,
			"selectedValue": selectedValue,
			"requestedBy":   decision.RequestedBy,
			"createdAt":     decision.CreatedAt,
		},
	})
}

func (h *Handler) applyReconciliationRun(
	c *gin.Context,
) {
	author, ok := reconciliationActor(c)
	if !ok {
		return
	}

	var req reconciliationApplyRequest

	if !decodeReconciliationJSON(
		c,
		&req,
		maxApplyBodyBytes,
	) {
		return
	}

	if req.ExpectedDecisions == nil ||
		len(*req.ExpectedDecisions) > overrides.MaxReconciliationItems {
		writeReconciliationErr(
			c,
			overrides.ErrInvalidDecision,
		)
		return
	}

	expected := make(
		map[string]int64,
		len(*req.ExpectedDecisions),
	)

	for _, decision := range *req.ExpectedDecisions {
		if strings.TrimSpace(decision.ItemID) == "" ||
			decision.Revision <= 0 {
			writeReconciliationErr(
				c,
				overrides.ErrInvalidDecision,
			)
			return
		}

		if _, exists := expected[decision.ItemID]; exists {
			writeReconciliationErr(
				c,
				overrides.ErrInvalidDecision,
			)
			return
		}

		expected[decision.ItemID] = decision.Revision
	}

	ctx := c.Request.Context()
	application, err := editorMutation(h, ctx, author, c.Param("networkId"), func(tx *gorm.DB) (*models.GTFSReconciliationApplication, error) {
		return overrides.NewRepository(tx).ApplyReconciliationRun(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("runId"),
			author,
			expected,
		)
	})
	if err != nil {
		writeReconciliationErr(c, err)
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"data": gin.H{
			"runId":       application.RunID,
			"networkId":   application.NetworkID,
			"requestedBy": application.RequestedBy,
			"appliedAt":   application.CreatedAt,
		},
	})
}
