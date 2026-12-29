package publications

import (
	"os"
	"strings"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

// setupPublicationBuildFixture runs inside a schema-scoped transaction.
func setupPublicationBuildFixture(t *testing.T, tx *gorm.DB, forActivation ...bool) {
	t.Helper()
	setupPublicationBuildFixtureWithData(t, tx, nil, forActivation...)
}

func setupPublicationBuildFixtureWithData(t *testing.T, tx *gorm.DB, beforeReview func(), forActivation ...bool) {
	t.Helper()
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Historical GTFS table definitions, with actual feature migrations.
	// The caller either rolls back the transaction or drops its unique schema.
	base, err := os.ReadFile("../../migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(base), ";") {
		if strings.TrimSpace(statement) != "" {
			exec(t, statement)
		}
	}
	exec(t, `
		CREATE TABLE networks (
			id varchar(32) PRIMARY KEY,
			code varchar(64) NOT NULL UNIQUE,
			name varchar(255) NOT NULL
		)
	`)
	exec(t, "ALTER TABLE feed_versions ADD COLUMN network_id varchar(32)")
	exec(t, "CREATE UNIQUE INDEX ux_build_feed_scope ON feed_versions(network_id,id)")

	for _, migrate := range []func(*gorm.DB) error{
		models.MigrateManualOverrides,
		models.MigrateGTFSReconciliation,
		models.MigrateGTFSReconciliationDecisions,
		models.MigrateGTFSReconciliationApplications,
		models.MigrateNetworkRouteAssignments,
		models.MigrateNetworkRouteAssignmentEvents,
		models.MigrateFeedPublicationProvenance,
		models.MigrateFeedPublicationBuilds,
	} {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}

	fixtures := []string{
		`INSERT INTO networks VALUES
			('network-rge','rge','Grand Est'),
			('network-other','other','Other network')`,
		`INSERT INTO feed_versions (id,network_id,checksum,publisher,feed_version,start_date,end_date,active) VALUES
			('legacy',NULL,'legacy-checksum','Legacy','20260101','20260101','20261231',true),
			('source-1','network-rge','source-checksum','Verified publisher','20261201','20261201','20271231',false),
			('source-test','network-rge','test-checksum','Test publisher','20261202','20261201','20271231',false)`,
		`INSERT INTO operators (id,code,name) VALUES ('operator-1','operator','Operator')`,
		`INSERT INTO depots (id,code,operator_id,name) VALUES
			('depot-1','one','operator-1','Depot One'),
			('depot-2','two','operator-1','Depot Two')`,
		`INSERT INTO agencies (id,feed_version_id,agency_id,name,timezone) VALUES
			('agency-1','source-1','A1','Test Agency','Europe/Paris')`,
		`INSERT INTO routes (id,feed_version_id,route_id,agency_id,short_name,long_name,route_type) VALUES
			('route-1','source-1','R1','A1','L1','Assigned line',3),
			('route-2','source-1','R2','A1','L2','Unassigned line',3)`,
		`INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id) VALUES
			('trip-1','source-1','T1','R1','WK','SH1','Destination',0),
			('trip-2','source-1','T2','R2','WK',NULL,'Unassigned',1)`,
		`INSERT INTO stops (id,feed_version_id,stop_id,name,lat,lon) VALUES
			('stop-1','source-1','S1','First stop',49.0,6.702),
			('stop-2','source-1','S2','Second stop',49.0,6.708)`,
		`INSERT INTO shapes (id,feed_version_id,shape_id,geom) VALUES
			('shape-1','source-1','SH1',ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326))`,
		`INSERT INTO stop_times (id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec,shape_dist) VALUES
			('time-1','source-1','T1','S1',1,90000,90030,100),
			('time-2','source-1','T1','S2',2,90100,90110,500)`,
		`INSERT INTO stop_fracs (id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name) VALUES
			('frac-1','source-1','T1','S1',1,0.2,90000,'First stop'),
			('frac-2','source-1','T1','S2',2,0.8,90100,'Second stop')`,
		`INSERT INTO calendars (id,feed_version_id,service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date) VALUES
			('calendar-1','source-1','WK',true,true,true,true,true,false,false,'20261201','20271231')`,
		`INSERT INTO calendar_dates (id,feed_version_id,service_id,date,exception_type) VALUES
			('exception-1','source-1','WK','20261225',2)`,
		// Decoy in the official feed; only network-scoped assignments should
		// become assignments in the effective version.
		`INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id) VALUES
			('legacy-assignment','legacy','operator-1','depot-1','old-route'),
			('source-assignment','source-1','operator-1','depot-1','R2')`,
		`INSERT INTO network_route_assignments (
			id,network_id,route_id,operator_id,depot_id,created_by,created_at,updated_at,revision,revoked_at,revoked_by
		) VALUES
			('assignment-1','network-rge','R1','operator-1','depot-1','admin-1',now(),now(),1,NULL,NULL),
			('assignment-2','network-rge','R1','operator-1','depot-2','admin-1',now(),now(),1,NULL,NULL),
			('assignment-3','network-rge','R2','operator-1','depot-1','admin-1',now(),now(),2,now(),'admin-1'),
			('assignment-4','network-other','R9','operator-1','depot-1','admin-1',now(),now(),1,NULL,NULL)`,
		`INSERT INTO manual_overrides (
			id,network_id,entity_kind,entity_id,field,revision,base_version_id,base_value,desired_value,requested_by
		) VALUES
			('correction-1','network-rge','stop','S1','position',1,'source-1',
			'{"lat":49,"lon":6.702}','{"lat":49,"lon":6.704}','admin-1')`,
		`INSERT INTO network_feed_source_reviews (network_id,feed_version_id,status,reviewed_by,reason) VALUES
			('network-rge','source-1','approved','admin-1','Verified source'),
			('network-rge','source-test','test','admin-1','Synthetic feed')`,
	}
	activation := len(forActivation) == 1 && forActivation[0]
	for _, statement := range fixtures {
		if beforeReview != nil && strings.Contains(statement, "INSERT INTO network_feed_source_reviews") {
			beforeReview()
		}
		if activation {
			statement = strings.ReplaceAll(statement, "'R1'", "'rge:1001'")
			statement = strings.ReplaceAll(statement, "'old-route'", "'1001'")
		}
		exec(t, statement)
	}
	if activation {
		exec(t, "ALTER TABLE networks ADD COLUMN enabled boolean NOT NULL DEFAULT true, ADD COLUMN timezone varchar(64) NOT NULL DEFAULT 'Europe/Paris'")
		exec(t, "CREATE UNIQUE INDEX ux_activation_active ON feed_versions(network_id) WHERE network_id IS NOT NULL AND active")
		// The emergency snapshot must actually be usable. Copy the original
		// source, not the corrected effective version or the current draft.
		if err := copyOfficialData(tx, "source-1", "legacy"); err != nil {
			t.Fatal(err)
		}
		exec(t, "UPDATE routes SET route_id='1001' WHERE feed_version_id='legacy' AND route_id='rge:1001'")
		exec(t, "UPDATE trips SET route_id='1001' WHERE feed_version_id='legacy' AND route_id='rge:1001'")
		exec(t, "UPDATE calendars SET start_date='20000101',end_date='20991231' WHERE feed_version_id='legacy'")
		exec(t, `INSERT INTO stop_fracs(id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name)
			SELECT replace(gen_random_uuid()::text,'-',''),'legacy',trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name
			FROM stop_fracs WHERE feed_version_id='source-1'`)
		if err := models.MigrateFeedPublicationActivations(tx); err != nil {
			t.Fatal(err)
		}
		if err := models.MigrateLegacyPublicationRecovery(tx); err != nil {
			t.Fatal(err)
		}
	}

}
