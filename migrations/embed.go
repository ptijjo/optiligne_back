package migrations

import _ "embed"

//go:embed 0004_manual_overrides.sql
var ManualOverridesSQL string

//go:embed 0005_gtfs_reconciliation.sql
var GTFSReconciliationSQL string

//go:embed 0006_gtfs_reconciliation_decisions.sql
var GTFSReconciliationDecisionsSQL string

//go:embed 0007_gtfs_reconciliation_applications.sql
var GTFSReconciliationApplicationsSQL string

//go:embed 0008_network_route_assignments.sql
var NetworkRouteAssignmentsSQL string

//go:embed 0009_network_route_assignment_events.sql
var NetworkRouteAssignmentEventsSQL string

//go:embed 0010_feed_publication_provenance.sql
var FeedPublicationProvenanceSQL string

//go:embed 0011_feed_publication_builds.sql
var FeedPublicationBuildsSQL string

//go:embed 0012_feed_publication_activations.sql
var FeedPublicationActivationsSQL string

//go:embed 0013_legacy_publication_recovery.sql
var LegacyPublicationRecoverySQL string

//go:embed 0014_publication_authorization.sql
var PublicationAuthorizationSQL string

//go:embed 0015_publication_grant_events.sql
var PublicationGrantEventsSQL string

//go:embed 0016_network_editor_authorization.sql
var NetworkEditorAuthorizationSQL string

//go:embed 0017_network_editor_grant_events.sql
var NetworkEditorGrantEventsSQL string

//go:embed 0018_progressive_publication.sql
var ProgressivePublicationSQL string
