package migrations

import _ "embed"

//go:embed 0004_manual_overrides.sql
var ManualOverridesSQL string

//go:embed 0005_gtfs_reconciliation.sql
var GTFSReconciliationSQL string
