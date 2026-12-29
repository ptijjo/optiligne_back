package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/scope"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestOperationalCatalogIsolation(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	if database != "optiligne_test" {
		t.Fatalf("refusing database %q", database)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if err := tx.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	schema := fmt.Sprintf("test_catalog_scope_%d", time.Now().UnixNano())
	exec(t, "CREATE SCHEMA "+schema)
	exec(t, "SET LOCAL search_path TO "+schema+", public")

	base, err := os.ReadFile("../../migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(base), ";") {
		if strings.TrimSpace(statement) != "" {
			exec(t, statement)
		}
	}

	// Simulate the future active states inside an isolated rollback-only
	// fixture. We deliberately do not remove or bypass activation guards in
	// the application schema. Publication constraints are tested separately.
	exec(t, `
		ALTER TABLE feed_versions
		ADD COLUMN network_id varchar(32),
		ADD COLUMN source_version_id varchar(32),
		ADD COLUMN sealed_at timestamptz,
		ADD COLUMN kind varchar(16) GENERATED ALWAYS AS (
			CASE
				WHEN network_id IS NULL THEN 'legacy'
				WHEN source_version_id IS NULL THEN 'official'
				ELSE 'effective'
			END
		) STORED
	`)

	exec(t, `CREATE TABLE networks (id varchar(32) PRIMARY KEY, code varchar(64) NOT NULL UNIQUE)`)
	exec(t, `INSERT INTO networks VALUES ('network-casas','casas'), ('network-rge','rge'),
        ('network-other','other'), ('network-private','private')`)
	exec(t, `
		INSERT INTO feed_versions (id,network_id,source_version_id,checksum,active,sealed_at)
		VALUES
		('legacy',NULL,NULL,'checksum-legacy',true,NULL),
		('effective-rge','network-rge','official-rge','checksum-rge',true,now()),
		('effective-casas','network-casas','official-casas','checksum-casas',true,now()),
		('inactive','network-rge','official-rge','checksum-inactive',false,now()),
		('official-rge','network-rge',NULL,'checksum-official',true,now()),
		('unsealed','network-other','official-other','checksum-unsealed',true,NULL)
	`)
	exec(t, `INSERT INTO operators (id,code,name) VALUES
		('op1','operator','Operator One'), ('op2','other','Operator Two')`)
	exec(t, `INSERT INTO depots (id,code,operator_id,name) VALUES
		('d1','one','op1','Depot One'),
		('d2','two','op1','Depot Two'),
		('other-d1','one','op2','Other depot with same code')`)

	type fixture struct {
		feed, route, trip, name, operator, depot string
		departure                                int
	}
	rows := []fixture{
		{"legacy", "L1", "same-trip", "Legacy", "op1", "d1", 28800},
		{"effective-rge", "rge:R1", "rge:T1", "RGE", "op1", "d1", 30000},
		{"effective-casas", "casas:R1", "casas:T1", "CASAS", "op1", "d1", 31000},
		{"effective-rge", "rge:private", "same-trip", "Private", "op2", "other-d1", 40000},
		{"inactive", "rge:R1", "rge:T1", "Inactive", "op1", "d1", 41000},
		{"official-rge", "official:R1", "official:T1", "Official", "op1", "d1", 42000},
		{"unsealed", "unsealed:R1", "unsealed:T1", "Unsealed", "op1", "d1", 43000},
		{"effective-rge", "rge:mismatch", "bad:T1", "Mismatched depot", "op1", "other-d1", 44000},
	}
	for i, row := range rows {
		prefix := fmt.Sprintf("row-%d-", i)
		stopID := prefix + "S"
		exec(t, `INSERT INTO routes (id,feed_version_id,route_id,short_name,long_name,route_type)
			VALUES (?,?,?,?,?,3)`, prefix+"route", row.feed, row.route, row.name, row.name)
		exec(t, `INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id)
			VALUES (?,?,?,?,'WK','SH',?,0)`, prefix+"trip", row.feed, row.trip, row.route, row.name)
		exec(t, `INSERT INTO stops (id,feed_version_id,stop_id,name,lat,lon)
			VALUES (?,?,?,?,49,6.7)`, prefix+"stop", row.feed, stopID, row.name+" stop")
		exec(t, `INSERT INTO stop_times (id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec)
			VALUES (?,?,?,?,1,?,?)`, prefix+"time", row.feed, row.trip, stopID, row.departure, row.departure)
		exec(t, `INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id)
			VALUES (?,?,?,?,?)`, prefix+"assignment", row.feed, row.operator, row.depot, row.route)
	}
	exec(t, `INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id)
		VALUES ('legacy-second-depot','legacy','op1','d2','L1')`)
	for i, feed := range []string{"legacy", "effective-rge", "effective-casas", "inactive", "official-rge", "unsealed"} {
		exec(t, `INSERT INTO calendars (id,feed_version_id,service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date)
			VALUES (?,?,'WK',true,true,true,true,true,true,true,'20261201','20271231')`, fmt.Sprintf("calendar-%d", i), feed)
	}

	ctx := context.Background()
	repo := NewRepository(tx)
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	depots := []string{"one", "two"}

	caseNumber := 0
	run := func(name string, fn func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			caseNumber++
			savepoint := fmt.Sprintf("catalog_case_%d", caseNumber)
			if err := tx.SavePoint(savepoint).Error; err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tx.RollbackTo(savepoint).Error; err != nil {
					t.Error(err)
				}
			}()
			fn(t)
		})
	}

	run("list_legacy_and_active_effective_networks", func(t *testing.T) {
		lines, err := repo.SchoolRoutes(ctx, "operator", depots)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"L1": true, "rge:R1": true, "casas:R1": true}
		if len(lines) != len(want) {
			t.Fatalf("unexpected routes: %+v", lines)
		}
		for _, line := range lines {
			if !want[line.ID] {
				t.Fatalf("unexpected or duplicated route: %s", line.ID)
			}
			delete(want, line.ID)
		}
	})

	run("legacy_trip_stops_do_not_leak_other_active_feed", func(t *testing.T) {
		stops, err := repo.TripStops(ctx, "operator", depots, "same-trip")
		if err != nil {
			t.Fatal(err)
		}
		if len(stops) != 1 || stops[0].Name != "Legacy stop" || stops[0].DepartureSec != 28800 {
			t.Fatalf("legacy stops leaked or mixed: %+v", stops)
		}
	})

	run("same_trip_id_resolves_independently_for_other_operator", func(t *testing.T) {
		stops, err := repo.TripStops(ctx, "other", []string{"one"}, "same-trip")
		if err != nil {
			t.Fatal(err)
		}
		if len(stops) != 1 || stops[0].Name != "Private stop" || stops[0].DepartureSec != 40000 {
			t.Fatalf("incorrect private trip: %+v", stops)
		}
	})

	run("effective_trips_and_departures_are_version_scoped", func(t *testing.T) {
		trips, err := repo.TripsOnDate(ctx, "operator", depots, "rge:R1", day)
		if err != nil {
			t.Fatal(err)
		}
		if len(trips) != 1 || trips[0].ID != "rge:T1" || trips[0].DepartureSec != 30000 {
			t.Fatalf("unexpected trips: %+v", trips)
		}
		stops, err := repo.TripStops(ctx, "operator", depots, "rge:T1")
		if err != nil {
			t.Fatal(err)
		}
		if len(stops) != 1 || stops[0].Name != "RGE stop" || stops[0].DepartureSec != 30000 {
			t.Fatalf("unexpected RGE stops: %+v", stops)
		}
	})

	run("official_unsealed_and_mismatched_depot_are_not_operational", func(t *testing.T) {
		for _, routeID := range []string{"official:R1", "unsealed:R1", "rge:private", "rge:mismatch"} {
			if _, err := repo.TripsOnDate(ctx, "operator", depots, routeID, day); !errors.Is(err, ErrRouteNotFound) {
				t.Fatalf("route %s: expected not found, got %v", routeID, err)
			}
		}
		for _, tripID := range []string{"official:T1", "unsealed:T1", "bad:T1"} {
			if _, err := repo.TripStops(ctx, "operator", depots, tripID); !errors.Is(err, ErrTripNotFound) {
				t.Fatalf("trip %s: expected not found, got %v", tripID, err)
			}
		}
	})

	run("empty_scope_is_rejected_or_empty", func(t *testing.T) {
		lines, err := repo.SchoolRoutes(ctx, "operator", nil)
		if err != nil || len(lines) != 0 {
			t.Fatalf("unexpected results: %+v, %v", lines, err)
		}
		if _, err := repo.TripsOnDate(ctx, "operator", nil, "L1", day); !errors.Is(err, ErrRouteNotFound) {
			t.Fatalf("expected route not found: %v", err)
		}
		if _, err := repo.TripStops(ctx, "operator", nil, "same-trip"); !errors.Is(err, ErrTripNotFound) {
			t.Fatalf("expected trip not found: %v", err)
		}
	})

	run("ambiguous_route_id_is_not_arbitrarily_selected", func(t *testing.T) {
		exec(t, `INSERT INTO routes (id,feed_version_id,route_id,short_name,long_name,route_type)
			VALUES ('collision-route','effective-casas','L1','Collision','Collision',3)`)
		exec(t, `INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id)
			VALUES ('collision-assignment','effective-casas','op1','d1','L1')`)
		if _, err := repo.SchoolRoutes(ctx, "operator", depots); !errors.Is(err, scope.ErrActiveEntityAmbiguous) {
			t.Fatalf("expected ambiguous catalogue, got %v", err)
		}
		if _, err := repo.TripsOnDate(ctx, "operator", depots, "L1", day); !errors.Is(err, ErrRouteNotFound) {
			t.Fatalf("expected ambiguous route to fail closed, got %v", err)
		}
	})

	run("ambiguous_trip_id_is_not_returned_or_resolved", func(t *testing.T) {
		exec(t, `INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id)
			VALUES ('collision-trip','effective-casas','same-trip','casas:R1','WK','SH')`)
		if _, err := repo.TripStops(ctx, "operator", depots, "same-trip"); !errors.Is(err, ErrTripNotFound) {
			t.Fatalf("expected ambiguous trip to fail closed, got %v", err)
		}
		if _, err := repo.TripsOnDate(ctx, "operator", depots, "L1", day); !errors.Is(err, ErrTripNotFound) {
			t.Fatalf("ambiguous trip must not appear in list: %v", err)
		}
	})

	run("calendar_read_error_is_not_swallowed", func(t *testing.T) {
		exec(t, "ALTER TABLE calendars RENAME COLUMN feed_version_id TO unavailable_feed_version_id")
		if _, err := repo.TripsOnDate(ctx, "operator", depots, "L1", day); err == nil {
			t.Fatal("calendar error swallowed")
		}
	})

	run("published_network_shadows_legacy_even_without_matching_assignment", func(t *testing.T) {
		exec(t, `INSERT INTO routes (id,feed_version_id,route_id,short_name,long_name,route_type) VALUES
            ('old-casas-route','legacy','casas:R1','Old CASAS','Old CASAS',3),
            ('removed-casas-route','legacy','casas:removed','Removed','Removed',3),
            ('numeric-rge-route','legacy','1001','Old numeric RGE','Old numeric RGE',3)`)
		exec(t, `INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id) VALUES
            ('old-casas-assignment','legacy','op1','d1','casas:R1'),
            ('removed-casas-assignment','legacy','op1','d1','casas:removed'),
            ('numeric-rge-assignment','legacy','op1','d1','1001')`)
		exec(t, `INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id) VALUES
            ('old-casas-trip','legacy','casas:T1','casas:R1','WK','SH'),
            ('removed-casas-trip','legacy','casas:removed-trip','casas:removed','WK','SH')`)
		route, err := scope.ResolveActiveRoute(ctx, tx, "operator", depots, "casas:R1")
		if err != nil || route.FeedVersionID != "effective-casas" {
			t.Fatalf("expected effective route, got %+v, %v", route, err)
		}
		trip, err := scope.ResolveActiveTrip(ctx, tx, "operator", depots, "casas:T1")
		if err != nil || trip.FeedVersionID != "effective-casas" {
			t.Fatalf("expected effective trip, got %+v, %v", trip, err)
		}
		if _, err := scope.ResolveActiveRoute(ctx, tx, "operator", depots, "casas:removed"); !errors.Is(err, scope.ErrActiveEntityNotFound) {
			t.Fatalf("removed route resurfaced: %v", err)
		}
		if _, err := scope.ResolveActiveTrip(ctx, tx, "operator", depots, "casas:removed-trip"); !errors.Is(err, scope.ErrActiveEntityNotFound) {
			t.Fatalf("removed trip resurfaced: %v", err)
		}
		if _, err := scope.ResolveActiveRoute(ctx, tx, "operator", depots, "L1"); err != nil {
			t.Fatalf("unmigrated legacy route lost: %v", err)
		}
		if _, err := scope.ResolveActiveRoute(ctx, tx, "operator", depots, "1001"); !errors.Is(err, scope.ErrActiveEntityNotFound) {
			t.Fatalf("numeric legacy RGE route resurfaced: %v", err)
		}
		if _, err := scope.ResolveActiveRoute(ctx, tx, "operator", []string{"two"}, "casas:R1"); !errors.Is(err, scope.ErrActiveEntityNotFound) {
			t.Fatalf("unexpected access from another depot: %v", err)
		}
	})

	run("shared_resolver_returns_exact_feed", func(t *testing.T) {
		trip, err := scope.ResolveActiveTrip(ctx, tx, "operator", depots, "casas:T1")
		if err != nil {
			t.Fatal(err)
		}
		if trip.FeedVersionID != "effective-casas" || trip.RouteID != "casas:R1" {
			t.Fatalf("unexpected scope: %+v", trip)
		}
	})
}
