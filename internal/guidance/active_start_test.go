package guidance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/catalog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestOperationalGuidanceStart(t *testing.T) {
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
	schema := fmt.Sprintf("test_guidance_start_%d", time.Now().UnixNano())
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
	// Explicit synthetic release state in an isolated rollback-only schema.
	// Actual activation protections are never disabled.
	exec(t, `
		ALTER TABLE feed_versions
		ADD COLUMN network_id varchar(32),
		ADD COLUMN source_version_id varchar(32),
		ADD COLUMN sealed_at timestamptz,
		ADD COLUMN kind varchar(16) GENERATED ALWAYS AS (
			CASE WHEN network_id IS NULL THEN 'legacy'
				WHEN source_version_id IS NULL THEN 'official'
				ELSE 'effective' END
		) STORED
	`)
	exec(t, `CREATE TABLE networks (id varchar(32) PRIMARY KEY, code varchar(64) NOT NULL UNIQUE)`)
	exec(t, `INSERT INTO networks VALUES ('network-casas','casas'), ('network-rge','rge'),
        ('network-other','other'), ('network-private','private')`)
	exec(t, `
		INSERT INTO feed_versions (id,network_id,source_version_id,checksum,active,sealed_at)
		VALUES
		('legacy',NULL,NULL,'checksum-legacy',true,NULL),
		('effective-old','network-rge','official-rge','checksum-old',true,now()),
		('effective-new','network-rge','official-rge','checksum-new',false,now()),
		('effective-casas','network-casas','official-casas','checksum-casas',true,now()),
		('private','network-private','official-private','checksum-private',true,now()),
		('official-rge','network-rge',NULL,'checksum-official',true,now()),
		('unsealed','network-other','official-other','checksum-unsealed',true,NULL)
	`)
	exec(t, `INSERT INTO operators (id,code,name) VALUES
		('op1','operator','Operator One'), ('op2','other','Operator Two')`)
	exec(t, `INSERT INTO depots (id,code,operator_id,name) VALUES
		('d1','fluo57','op1','Depot One'),
		('other-d1','fluo57','op2','Other depot with same code')`)

	type fixture struct {
		feed, route, trip, name, operator, depot string
		baseLon                                  float64
		projections                              bool
	}
	rows := []fixture{
		{"legacy", "L1", "L-old", "Legacy", "op1", "d1", 6.65, false},
		{"effective-old", "rge:R1", "rge:T1", "Old", "op1", "d1", 6.7, true},
		{"effective-new", "rge:R1", "rge:T1", "New", "op1", "d1", 6.9, true},
		{"effective-casas", "casas:R1", "casas:T1", "CASAS", "op1", "d1", 6.5, true},
		{"private", "private:R1", "rge:T1", "Private", "op2", "other-d1", 6.8, true},
		{"official-rge", "official:R1", "official:T1", "Official", "op1", "d1", 6.6, true},
		{"unsealed", "unsealed:R1", "unsealed:T1", "Unsealed", "op1", "d1", 6.4, true},
	}
	for i, row := range rows {
		prefix := fmt.Sprintf("row-%d-", i)
		exec(t, `INSERT INTO routes (id,feed_version_id,route_id,short_name,long_name,route_type)
			VALUES (?,?,?,?,?,3)`, prefix+"route", row.feed, row.route, row.name, row.name)
		exec(t, `INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id)
			VALUES (?,?,?,?,'WK','SH',?,0)`, prefix+"trip", row.feed, row.trip, row.route, row.name)
		exec(t, `INSERT INTO shapes (id,feed_version_id,shape_id,geom)
			VALUES (?,?,'SH',ST_GeomFromText(?,4326))`, prefix+"shape", row.feed,
			fmt.Sprintf("LINESTRING(%.6f 49,%.6f 49)", row.baseLon, row.baseLon+0.01))
		exec(t, `INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id)
			VALUES (?,?,?,?,?)`, prefix+"assignment", row.feed, row.operator, row.depot, row.route)
		exec(t, `INSERT INTO calendars (id,feed_version_id,service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date)
			VALUES (?,?,'WK',true,true,true,true,true,true,true,'20261201','20271231')`, prefix+"calendar", row.feed)
		for j := 0; j < 2; j++ {
			sequence := j + 1
			suffix := fmt.Sprintf("%d", sequence)
			// Duplicate stop IDs and shape IDs across feed versions by design.
			stopID := "S" + suffix
			name := fmt.Sprintf("%s stop %d", row.name, sequence)
			frac := 0.2 + 0.6*float64(j)
			lon := row.baseLon + 0.01*frac
			arrival := 28800 + 60*j
			exec(t, `INSERT INTO stops (id,feed_version_id,stop_id,name,lat,lon)
				VALUES (?,?,?,?,49,?)`, prefix+"stop"+suffix, row.feed, stopID, name, lon)
			exec(t, `INSERT INTO stop_times (id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec)
				VALUES (?,?,?,?,?,?,?)`, prefix+"time"+suffix, row.feed, row.trip, stopID, sequence, arrival, arrival+10)
			if row.projections {
				exec(t, `INSERT INTO stop_fracs (id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name)
					VALUES (?,?,?,?,?,?,?,?)`, prefix+"frac"+suffix, row.feed, row.trip, stopID, sequence, frac, arrival, name)
			}
		}
	}

	ctx := context.Background()
	const serviceDate = "2026-12-28"
	caseNumber := 0

	run := func(name string, fn func(*testing.T, *Service)) {
		t.Run(name, func(t *testing.T) {
			caseNumber++
			savepoint := fmt.Sprintf("guidance_case_%d", caseNumber)
			if err := tx.SavePoint(savepoint).Error; err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tx.RollbackTo(savepoint).Error; err != nil {
					t.Error(err)
				}
			}()
			fn(t, NewService(tx, nil, 80, ""))
		})
	}
	assertNoSession := func(t *testing.T, s *Service) {
		t.Helper()
		s.mu.Lock()
		n := len(s.sessions)
		s.mu.Unlock()
		if n != 0 {
			t.Fatalf("unexpected sessions after rejected start: %d", n)
		}
	}
	assertRejected := func(t *testing.T, s *Service, expected error) {
		t.Helper()
		out, err := s.Start(ctx, "operator", "rge", "rge:T1", serviceDate)
		if !errors.Is(err, expected) || out != nil {
			t.Fatalf("expected %v, got %v / %v", expected, out, err)
		}
		assertNoSession(t, s)
	}

	run("legacy_fallback_preserved", func(t *testing.T, s *Service) {
		out, err := s.Start(ctx, "operator", "rge", "L-old", serviceDate)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Stops) != 2 || out.Stops[0].Name != "Legacy stop 1" ||
			out.Stops[0].Frac != 0 || out.Stops[1].Frac != 1 {
			t.Fatalf("legacy fallback changed: %+v", out.Stops)
		}
		if sess := s.sessions[out.SessionID]; sess == nil || sess.FeedVersionID != "legacy" {
			t.Fatalf("legacy session not pinned: %+v", sess)
		}
	})

	run("start_exact_authorized_effective_version", func(t *testing.T, s *Service) {
		out, err := s.Start(ctx, "operator", "rge", "rge:T1", serviceDate)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Stops) != 2 || out.Stops[0].Name != "Old stop 1" ||
			math.Abs(out.Stops[0].Frac-0.2) > 1e-8 ||
			math.Abs(out.Stops[1].Frac-0.8) > 1e-8 {
			t.Fatalf("wrong effective stops: %+v", out.Stops)
		}
		sess := s.sessions[out.SessionID]
		if sess == nil || sess.FeedVersionID != "effective-old" || sess.ShapeID != "SH" ||
			len(sess.Stops) != 2 || sess.ShapeLengthM <= 0 {
			t.Fatalf("invalid session: %+v", sess)
		}
	})

	run("same_trip_id_resolves_for_other_operator", func(t *testing.T, s *Service) {
		out, err := s.Start(ctx, "other", "rge", "rge:T1", serviceDate)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Stops) != 2 || out.Stops[0].Name != "Private stop 1" {
			t.Fatalf("wrong perimeter: %+v", out.Stops)
		}
		if sess := s.sessions[out.SessionID]; sess == nil || sess.FeedVersionID != "private" {
			t.Fatalf("wrong private version: %+v", sess)
		}
	})

	run("reject_official_and_unsealed_versions", func(t *testing.T, s *Service) {
		for _, tripID := range []string{"official:T1", "unsealed:T1"} {
			out, err := s.Start(ctx, "operator", "rge", tripID, serviceDate)
			if !errors.Is(err, catalog.ErrTripNotFound) || out != nil {
				t.Fatalf("expected rejection of %s, got %v / %v", tripID, out, err)
			}
		}
		assertNoSession(t, s)
	})

	run("reject_ambiguous_trip", func(t *testing.T, s *Service) {
		exec(t, `INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id)
			VALUES ('ambiguous-trip','effective-casas','rge:T1','casas:R1','WK','SH')`)
		assertRejected(t, s, catalog.ErrTripNotFound)
	})

	run("reject_missing_projection", func(t *testing.T, s *Service) {
		exec(t, "DELETE FROM stop_fracs WHERE feed_version_id='effective-old' AND stop_sequence=2")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_extra_projection", func(t *testing.T, s *Service) {
		exec(t, `INSERT INTO stop_fracs (id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name)
			VALUES ('extra-frac','effective-old','rge:T1','S2',3,1,28920,'Extra')`)
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_projection_stop_mismatch", func(t *testing.T, s *Service) {
		exec(t, "UPDATE stop_fracs SET stop_id='S2' WHERE feed_version_id='effective-old' AND stop_sequence=1")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_decreasing_projection", func(t *testing.T, s *Service) {
		exec(t, "UPDATE stop_fracs SET frac=0.9 WHERE feed_version_id='effective-old' AND stop_sequence=1")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_projection_time_mismatch", func(t *testing.T, s *Service) {
		exec(t, "UPDATE stop_fracs SET arrival_sec=999 WHERE feed_version_id='effective-old' AND stop_sequence=1")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_missing_shape", func(t *testing.T, s *Service) {
		exec(t, "DELETE FROM shapes WHERE feed_version_id='effective-old'")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_missing_stop", func(t *testing.T, s *Service) {
		exec(t, "DELETE FROM stops WHERE feed_version_id='effective-old' AND stop_id='S1'")
		assertRejected(t, s, ErrInvalidGuidanceData)
	})

	run("reject_non_operating_date", func(t *testing.T, s *Service) {
		out, err := s.Start(ctx, "operator", "rge", "rge:T1", "2028-01-01")
		if out != nil || !errors.Is(err, catalog.ErrTripNotFound) {
			t.Fatalf("expected service date rejection, got %v / %v", out, err)
		}
		assertNoSession(t, s)
	})

	run("reject_removed_service_date", func(t *testing.T, s *Service) {
		exec(t, `INSERT INTO calendar_dates (id,feed_version_id,service_id,date,exception_type)
			VALUES ('removed-date','effective-old','WK','20261228',2)`)
		assertRejected(t, s, catalog.ErrTripNotFound)
	})

	run("pinned_session_survives_simulated_activation", func(t *testing.T, s *Service) {
		old, err := s.Start(ctx, "operator", "rge", "rge:T1", serviceDate)
		if err != nil {
			t.Fatal(err)
		}
		// Simulated cutover in this isolated schema only.
		exec(t, "UPDATE feed_versions SET active=false WHERE id='effective-old'")
		exec(t, "UPDATE feed_versions SET active=true WHERE id='effective-new'")

		fresh, err := s.Start(ctx, "operator", "rge", "rge:T1", serviceDate)
		if err != nil {
			t.Fatal(err)
		}
		if len(old.Stops) != 2 || len(fresh.Stops) != 2 ||
			old.Stops[0].Name != "Old stop 1" || fresh.Stops[0].Name != "New stop 1" {
			t.Fatalf("wrong cutover stops: %+v / %+v", old.Stops, fresh.Stops)
		}
		if s.sessions[old.SessionID].FeedVersionID != "effective-old" ||
			s.sessions[fresh.SessionID].FeedVersionID != "effective-new" {
			t.Fatal("sessions not pinned to distinct versions")
		}

		// Coordinate lies exactly on the old geometry; the new geometry is
		// kilometers away. A snap against the active feed would be incorrect.
		position, err := s.Update(ctx, old.SessionID, 49, 6.705)
		if err != nil {
			t.Fatal(err)
		}
		if position == nil || position.OffsetM > 10 {
			t.Fatalf("old session snapped to wrong feed: %+v", position)
		}
	})

	run("reject_non_finite_gps_coordinate", func(t *testing.T, s *Service) {
		if _, err := s.Update(ctx, "unknown", math.NaN(), 6.7); !errors.Is(err, ErrInvalidPosition) {
			t.Fatalf("expected invalid position, got %v", err)
		}
	})
}
