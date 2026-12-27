package overrides

import "time"

type ReconciliationRunSummary struct {
	ID              string    `json:"id"`
	NetworkID       string    `json:"networkId"`
	TargetVersionID string    `json:"targetVersionId"`
	RequestedBy     string    `json:"requestedBy"`
	CreatedAt       time.Time `json:"createdAt"`

	Total        int64 `json:"total"`
	Preserved    int64 `json:"preserved"`
	Integrated   int64 `json:"integrated"`
	Conflicts    int64 `json:"conflicts"`
	Orphaned     int64 `json:"orphaned"`
	NoCorrection int64 `json:"noCorrection"`
	Unresolved   int64 `json:"unresolved"`

	AppliedAt *time.Time `json:"appliedAt"`
	AppliedBy *string    `json:"appliedBy"`
}

type ReconciliationDecisionView struct {
	ID            string               `json:"id"`
	Revision      int64                `json:"revision"`
	Action        ReconciliationChoice `json:"action"`
	SelectedValue *Position            `json:"selectedValue"`
	RequestedBy   string               `json:"requestedBy"`
}

type ReconciliationItemView struct {
	ID               string `json:"id"`
	StopID           string `json:"stopId"`
	StopName         string `json:"stopName"`
	BaseVersionID    string `json:"baseVersionId"`
	OverrideRevision int64  `json:"overrideRevision"`

	Status ReconciliationStatus `json:"status"`

	Base      Position  `json:"base"`
	Desired   Position  `json:"desired"`
	Incoming  *Position `json:"incoming"`
	Effective *Position `json:"effective"`

	Decision      *ReconciliationDecisionView `json:"decision"`
	NewOverrideID *string                     `json:"newOverrideId"`
}

type ReconciliationRunPage struct {
	Items   []ReconciliationRunSummary `json:"items"`
	Offset  int                        `json:"offset"`
	HasMore bool                       `json:"hasMore"`
}

type ReconciliationRunDetails struct {
	Run     ReconciliationRunSummary `json:"run"`
	Items   []ReconciliationItemView `json:"items"`
	Offset  int                      `json:"offset"`
	HasMore bool                     `json:"hasMore"`
}
