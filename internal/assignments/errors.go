package assignments

import "errors"

var (
	ErrInvalidAssignment = errors.New("invalid route assignment")

	ErrNetworkNotFound = errors.New("network not found")

	ErrVersionNotFound = errors.New("feed version not found")

	ErrActiveVersion = errors.New("active feed version cannot be used")

	ErrRouteNotFound = errors.New("route not found in feed version")

	ErrInvalidDepot = errors.New("depot does not belong to operator")

	ErrAlreadyAssigned = errors.New("route already assigned")

	ErrAssignmentNotFound = errors.New("assignment not found")

	ErrRevisionConflict = errors.New("assignment revision conflict")

	ErrAssignmentState  = errors.New("invalid assignment state")
	ErrInvalidMigration = errors.New("invalid legacy assignment migration")

	ErrMigrationReviewRequired = errors.New("assignment migration requires review")
)
