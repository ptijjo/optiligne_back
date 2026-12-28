package importer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/database"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/scope"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

const defaultOperatorCode = "transavold"

var (
	ErrAmbiguousLegacyFeed    = errors.New("ambiguous active legacy feed")
	ErrInactiveLegacyChecksum = errors.New("legacy checksum belongs to an inactive feed")
)

// Run charge la config, connecte la DB et importe GTFS + périmètres.
func Run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	db, err := database.Connect(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if err := models.AutoMigrate(db); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	n, err := Import(context.Background(), db, cfg.GTFSDataDir, cfg.PerimetresDir)
	if err != nil {
		return err
	}
	log.Printf("import GTFS terminé (%d routes)", n)
	return nil
}

// shouldSkipMissingGTFS : pas de fichiers dans l'image, mais un feed déjà en base (prod).
func shouldSkipMissingGTFS(gtfsDir string, hasActiveFeed bool) (bool, error) {
	if gtfs.HasImportableGTFS(gtfsDir) {
		return false, nil
	}
	if hasActiveFeed {
		return true, nil
	}
	return false, fmt.Errorf("gtfs: dossier incomplet (%s) et aucun feed actif en base — définir GTFS_DATA_DIR (volume)", gtfsDir)
}

type parsedSource struct {
	src  gtfs.Source
	feed *gtfs.Feed
}

// Import parse le feed (plat ou multi-secteurs) et les affectations, persist en base.
func Import(ctx context.Context, db *gorm.DB, gtfsDir, perimDir string) (int, error) {
	var n int
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// In READ COMMITTED the versioned count below observes any network
		// import that committed while we waited for the table lock.
		var isolation string
		if err := tx.Raw("SHOW transaction_isolation").Scan(&isolation).Error; err != nil {
			return err
		}
		if isolation != "read committed" {
			return fmt.Errorf("legacy import requires read committed isolation")
		}
		// Conflicts with INSERT/UPDATE/DELETE on feed_versions, including
		// the first network import and the future publication cutover.
		if err := tx.Exec("LOCK TABLE feed_versions IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		var err error
		n, err = importLegacyLocked(ctx, tx, gtfsDir, perimDir)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func importLegacyLocked(ctx context.Context, db *gorm.DB, gtfsDir, perimDir string) (int, error) {
	var versionedCount int64

	if err := db.WithContext(ctx).
		Model(&models.FeedVersion{}).
		Where("network_id IS NOT NULL").
		Count(&versionedCount).Error; err != nil {
		return 0, err
	}

	if versionedCount > 0 {
		var activeRouteCount int64

		err := db.WithContext(ctx).
			Table("routes AS r").
			Joins(`
			JOIN feed_versions AS fv
			ON fv.id = r.feed_version_id
		`).
			Where("fv.active = ?", true).
			Where("(fv.network_id IS NULL OR (fv.kind = 'effective' AND fv.sealed_at IS NOT NULL))").
			Count(&activeRouteCount).Error

		if err != nil {
			return 0, err
		}

		log.Print("legacy GTFS import disabled: network versioning enabled")

		return int(activeRouteCount), nil
	}
	// 0. Feed déjà en Postgres, fichiers absents → démarrer l'API.
	var activeVersions []models.FeedVersion
	// Serialize with the legacy admin editor before touching its data.
	if err := db.WithContext(ctx).Raw(`
		SELECT * FROM feed_versions
		WHERE network_id IS NULL AND active = true
		ORDER BY id LIMIT 2 FOR UPDATE
	`).Scan(&activeVersions).Error; err != nil {
		return 0, err
	}
	if len(activeVersions) > 1 {
		return 0, ErrAmbiguousLegacyFeed
	}
	var active models.FeedVersion
	if len(activeVersions) == 1 {
		active = activeVersions[0]
	}
	skip, err := shouldSkipMissingGTFS(gtfsDir, len(activeVersions) == 1)
	if err != nil {
		return 0, err
	}
	if skip {
		log.Printf("GTFS absent de l'image, conservation du feed %s déjà en base", active.FeedVersion)
		if err := attachUnlistedFromDB(ctx, db, active.ID, defaultOperatorCode, "fluo57"); err != nil {
			return 0, err
		}
		var n int64
		if err := db.WithContext(ctx).Model(&models.Route{}).Where("feed_version_id = ?", active.ID).Count(&n).Error; err != nil {
			return 0, err
		}
		return int(n), nil
	}

	sources, err := gtfs.DiscoverSources(gtfsDir)
	if err != nil {
		return 0, err
	}
	if len(sources) == 0 {
		return 0, fmt.Errorf("gtfs: aucun feed importable dans %s", gtfsDir)
	}

	// 1. Parser chaque source (sans shapes en mémoire) + préfixe secteur.
	parsed := make([]parsedSource, 0, len(sources))
	feeds := make([]*gtfs.Feed, 0, len(sources))
	var checksumParts []string
	for _, src := range sources {
		feed, err := gtfs.ParseDirWithoutShapes(src.Dir)
		if err != nil {
			return 0, fmt.Errorf("gtfs %s: %w", src.Sector, err)
		}
		if n := len(feed.Anomalies); n > 0 {
			shown := n
			if shown > 10 {
				shown = 10
			}
			log.Printf("%s: %d anomalie(s) GTFS: %v", labelSource(src), n, feed.Anomalies[:shown])
		}
		gtfs.PrefixFeed(src.Sector, feed)
		parsed = append(parsed, parsedSource{src: src, feed: feed})
		feeds = append(feeds, feed)
		checksumParts = append(checksumParts, src.Sector+"|"+feed.Version+"|"+feed.StartDate+"|"+feed.EndDate)
	}
	merged := gtfs.MergeFeeds(feeds)

	// 2. Périmètre : multi-secteurs = auto-affectation par dossier ; plat = CSV strict.
	var perim *scope.Perimeter
	multi := len(sources) > 1 || sources[0].Sector != ""
	if multi {
		perim, err = scope.LoadBase(perimDir)
		if err != nil {
			return 0, err
		}
		if err := scope.LoadAssignmentsSoft(perim, perimDir, merged.Routes); err != nil {
			return 0, err
		}
		for _, ps := range parsed {
			depot := scope.PrimaryDepot(ps.src.Sector)
			if depot == "" {
				depot = ps.src.Sector
			}
			scope.AssignUnlistedRoutes(perim, ps.feed.Routes, defaultOperatorCode, depot)
		}
	} else {
		perim, err = scope.Load(perimDir, merged.Routes)
		if err != nil {
			return 0, err
		}
		scope.AssignUnlistedRoutes(perim, merged.Routes, defaultOperatorCode, "fluo57")
	}

	// 3. Checksum de version : même ensemble = no-op (on rattache quand même).
	sum := sha256.Sum256([]byte(strings.Join(checksumParts, ";")))
	checksum := hex.EncodeToString(sum[:])

	var existing models.FeedVersion
	err = db.WithContext(ctx).Where("network_id IS NULL AND checksum = ?", checksum).First(&existing).Error
	if err == nil {
		if !existing.Active || existing.ID != active.ID {
			return 0, ErrInactiveLegacyChecksum
		}
		log.Printf("feed déjà importé, no-op (%s)", merged.Version)
		if err := attachMissingAssignments(ctx, db, existing.ID, perim); err != nil {
			return 0, err
		}
		if err := persistMissingShapesMulti(db, existing.ID, parsed, perim); err != nil {
			return 0, err
		}
		return len(merged.Routes), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}

	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 4. Désactiver l'ancien feed, créer la nouvelle version.
		if err := tx.Model(&models.FeedVersion{}).Where("network_id IS NULL AND active = ?", true).Update("active", false).Error; err != nil {
			return err
		}
		fv := models.FeedVersion{
			ID: id.New(), Checksum: checksum, Publisher: merged.Publisher,
			FeedVersion: trimVersion(merged.Version), StartDate: merged.StartDate, EndDate: merged.EndDate, Active: true,
		}
		if err := tx.Create(&fv).Error; err != nil {
			return err
		}
		// 5. Persister tables GTFS (hors shapes).
		if err := persistFeed(tx, fv.ID, merged); err != nil {
			return err
		}
		// 6. Streamer shapes.txt de chaque source (IDs préfixés).
		needed := assignedShapeIDs(merged.Trips, perim)
		for _, ps := range parsed {
			if err := persistShapesPrefixed(tx, fv.ID, ps.src.Sector, filepath.Join(ps.src.Dir, "shapes.txt"), needed); err != nil {
				return err
			}
		}
		// 7. Persister opérateurs / dépôts / affectations.
		if err := persistPerimeter(tx, fv.ID, perim); err != nil {
			return err
		}
		// 8. Précalculer les fractions d'arrêts sur le shape.
		return computeFracs(tx, fv.ID)
	})
	if err != nil {
		return 0, err
	}
	return len(merged.Routes), nil
}

func labelSource(src gtfs.Source) string {
	if src.Sector == "" {
		return "gtfs"
	}
	return src.Sector
}

func trimVersion(v string) string {
	if len(v) <= 64 {
		return v
	}
	return v[:64]
}

func persistShapesPrefixed(tx *gorm.DB, feedID, sector, shapesPath string, wantedPrefixed map[string]struct{}) error {
	wanted := stripWantedPrefix(sector, wantedPrefixed)
	if wantedPrefixed != nil && len(wanted) == 0 {
		return nil
	}
	return gtfs.StreamShapes(shapesPath, wanted, func(shapeID string, pts []gtfs.ShapePoint) error {
		idPref := gtfs.PrefixID(sector, shapeID)
		sh := models.Shape{ID: id.New(), FeedVersionID: feedID, ShapeID: idPref}
		if err := tx.Create(&sh).Error; err != nil {
			return err
		}
		wkt := gtfs.LineStringWKT(pts)
		return tx.Exec(`UPDATE shapes SET geom = ST_SetSRID(ST_GeomFromText(?), 4326) WHERE id = ?`, wkt, sh.ID).Error
	})
}

func persistMissingShapesMulti(db *gorm.DB, feedID string, parsed []parsedSource, perim *scope.Perimeter) error {
	var trips []gtfs.Trip
	for _, ps := range parsed {
		trips = append(trips, ps.feed.Trips...)
	}
	needed := assignedShapeIDs(trips, perim)
	for _, ps := range parsed {
		wanted := stripWantedPrefix(ps.src.Sector, needed)
		if len(wanted) == 0 {
			continue
		}
		err := gtfs.StreamShapes(filepath.Join(ps.src.Dir, "shapes.txt"), wanted, func(shapeID string, pts []gtfs.ShapePoint) error {
			idPref := gtfs.PrefixID(ps.src.Sector, shapeID)
			var n int64
			if err := db.Model(&models.Shape{}).Where("feed_version_id = ? AND shape_id = ?", feedID, idPref).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			sh := models.Shape{ID: id.New(), FeedVersionID: feedID, ShapeID: idPref}
			if err := db.Create(&sh).Error; err != nil {
				return err
			}
			wkt := gtfs.LineStringWKT(pts)
			return db.Exec(`UPDATE shapes SET geom = ST_SetSRID(ST_GeomFromText(?), 4326) WHERE id = ?`, wkt, sh.ID).Error
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func stripWantedPrefix(sector string, wantedPrefixed map[string]struct{}) map[string]struct{} {
	if wantedPrefixed == nil {
		return nil
	}
	if sector == "" {
		return wantedPrefixed
	}
	p := sector + ":"
	out := make(map[string]struct{})
	for id := range wantedPrefixed {
		if strings.HasPrefix(id, p) {
			out[strings.TrimPrefix(id, p)] = struct{}{}
		}
	}
	return out
}

func assignedShapeIDs(trips []gtfs.Trip, perim *scope.Perimeter) map[string]struct{} {
	routes := make(map[string]struct{}, len(perim.Assigns))
	for _, a := range perim.Assigns {
		routes[a.RouteID] = struct{}{}
	}
	out := map[string]struct{}{}
	for _, t := range trips {
		if t.ShapeID == "" {
			continue
		}
		if _, ok := routes[t.RouteID]; ok {
			out[t.ShapeID] = struct{}{}
		}
	}
	return out
}

func persistFeed(tx *gorm.DB, feedID string, feed *gtfs.Feed) error {
	agencies := make([]models.Agency, 0, len(feed.Agencies))
	for _, a := range feed.Agencies {
		agencies = append(agencies, models.Agency{ID: id.New(), FeedVersionID: feedID, AgencyID: a.AgencyID, Name: a.Name, Timezone: a.Timezone})
	}
	if err := createBatches(tx, agencies, 200); err != nil {
		return err
	}
	routes := make([]models.Route, 0, len(feed.Routes))
	for _, r := range feed.Routes {
		routes = append(routes, models.Route{ID: id.New(), FeedVersionID: feedID, RouteID: r.RouteID, AgencyID: r.AgencyID, ShortName: r.ShortName, LongName: r.LongName, RouteType: r.RouteType})
	}
	if err := createBatches(tx, routes, 200); err != nil {
		return err
	}
	trips := make([]models.Trip, 0, len(feed.Trips))
	for _, t := range feed.Trips {
		trips = append(trips, models.Trip{ID: id.New(), FeedVersionID: feedID, TripID: t.TripID, RouteID: t.RouteID, ServiceID: t.ServiceID, ShapeID: t.ShapeID, Headsign: t.Headsign, DirectionID: t.DirectionID})
	}
	if err := createBatches(tx, trips, 200); err != nil {
		return err
	}
	stops := modelStops(feedID, feed.Stops)
	if err := createBatches(tx, stops, 500); err != nil {
		return err
	}
	sts := make([]models.StopTime, 0, len(feed.StopTimes))
	for _, st := range feed.StopTimes {
		sts = append(sts, models.StopTime{ID: id.New(), FeedVersionID: feedID, TripID: st.TripID, StopID: st.StopID, StopSequence: st.StopSequence, ArrivalSec: st.ArrivalSec, DepartureSec: st.DepartureSec, ShapeDist: st.ShapeDist})
	}
	if err := createBatches(tx, sts, 500); err != nil {
		return err
	}
	cals := make([]models.Calendar, 0, len(feed.Calendars))
	for _, c := range feed.Calendars {
		cals = append(cals, models.Calendar{
			ID: id.New(), FeedVersionID: feedID, ServiceID: c.ServiceID,
			Monday: c.Monday, Tuesday: c.Tuesday, Wednesday: c.Wednesday, Thursday: c.Thursday,
			Friday: c.Friday, Saturday: c.Saturday, Sunday: c.Sunday,
			StartDate: c.StartDate, EndDate: c.EndDate,
		})
	}
	if err := createBatches(tx, cals, 200); err != nil {
		return err
	}
	dates := make([]models.CalendarDate, 0, len(feed.CalendarDates))
	for _, d := range feed.CalendarDates {
		dates = append(dates, models.CalendarDate{ID: id.New(), FeedVersionID: feedID, ServiceID: d.ServiceID, Date: d.Date, ExceptionType: d.ExceptionType})
	}
	return createBatches(tx, dates, 500)
}

// modelStops mappe les arrêts GTFS vers les modèles, en ignorant stop_id vide
// et en dédupliquant (ux_stop_feed) — flag au parse, défense ici.
func modelStops(feedID string, in []gtfs.Stop) []models.Stop {
	seen := make(map[string]struct{}, len(in))
	out := make([]models.Stop, 0, len(in))
	for _, s := range in {
		if s.StopID == "" {
			continue
		}
		if _, ok := seen[s.StopID]; ok {
			continue
		}
		seen[s.StopID] = struct{}{}
		out = append(out, models.Stop{
			ID:            id.New(),
			FeedVersionID: feedID,
			StopID:        s.StopID,
			Name:          s.Name,
			Lat:           s.Lat,
			Lon:           s.Lon,
		})
	}
	return out
}

func attachMissingAssignments(ctx context.Context, db *gorm.DB, feedID string, p *scope.Perimeter) error {
	opIDs, depIDs, err := resolveOpDepots(db, p)
	if err != nil {
		return err
	}
	for _, a := range p.Assigns {
		oid := opIDs[a.OperatorCode]
		did := depIDs[a.OperatorCode+"|"+a.DepotCode]
		if oid == "" || did == "" || a.RouteID == "" {
			continue
		}
		var n int64
		if err := db.WithContext(ctx).Model(&models.RouteAssignment{}).
			Where("feed_version_id = ? AND route_id = ? AND depot_id = ?", feedID, a.RouteID, did).
			Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		row := models.RouteAssignment{
			ID: id.New(), FeedVersionID: feedID,
			OperatorID: oid, DepotID: did, RouteID: a.RouteID,
		}
		if err := db.WithContext(ctx).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

func attachUnlistedFromDB(ctx context.Context, db *gorm.DB, feedID, operatorCode, depotCode string) error {
	var op models.Operator
	if err := db.WithContext(ctx).Where("code = ?", operatorCode).First(&op).Error; err != nil {
		return err
	}
	var dep models.Depot
	if err := db.WithContext(ctx).Where("code = ? AND operator_id = ?", depotCode, op.ID).First(&dep).Error; err != nil {
		return err
	}
	var ids []string
	if err := db.WithContext(ctx).Raw(`
		SELECT r.route_id
		FROM routes r
		WHERE r.feed_version_id = ?
		  AND NOT EXISTS (
		    SELECT 1 FROM route_assignments a
		    WHERE a.feed_version_id = r.feed_version_id AND a.route_id = r.route_id
		  )
	`, feedID).Scan(&ids).Error; err != nil {
		return err
	}
	for _, rid := range ids {
		row := models.RouteAssignment{
			ID: id.New(), FeedVersionID: feedID,
			OperatorID: op.ID, DepotID: dep.ID, RouteID: rid,
		}
		if err := db.WithContext(ctx).Create(&row).Error; err != nil {
			return err
		}
	}
	if n := len(ids); n > 0 {
		log.Printf("%d ligne(s) hors liste Transdev rattachées à %s", n, depotCode)
	}
	return nil
}

func resolveOpDepots(db *gorm.DB, p *scope.Perimeter) (map[string]string, map[string]string, error) {
	opIDs := map[string]string{}
	for _, o := range p.Operators {
		var existing models.Operator
		if err := db.Where("code = ?", o.Code).First(&existing).Error; err != nil {
			return nil, nil, err
		}
		opIDs[o.Code] = existing.ID
	}
	depIDs := map[string]string{}
	for _, d := range p.Depots {
		oid := opIDs[d.OperatorCode]
		var existing models.Depot
		if err := db.Where("code = ? AND operator_id = ?", d.Code, oid).First(&existing).Error; err != nil {
			return nil, nil, err
		}
		depIDs[d.OperatorCode+"|"+d.Code] = existing.ID
	}
	return opIDs, depIDs, nil
}

func persistPerimeter(tx *gorm.DB, feedID string, p *scope.Perimeter) error {
	opIDs := map[string]string{}
	for _, o := range p.Operators {
		var existing models.Operator
		err := tx.Where("code = ?", o.Code).First(&existing).Error
		if err == gorm.ErrRecordNotFound {
			existing = models.Operator{ID: id.New(), Code: o.Code, Name: o.Name}
			if err := tx.Create(&existing).Error; err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		opIDs[o.Code] = existing.ID
	}
	depIDs := map[string]string{}
	for _, d := range p.Depots {
		oid := opIDs[d.OperatorCode]
		var existing models.Depot
		err := tx.Where("code = ? AND operator_id = ?", d.Code, oid).First(&existing).Error
		if err == gorm.ErrRecordNotFound {
			existing = models.Depot{ID: id.New(), Code: d.Code, OperatorID: oid, Name: d.Name}
			if err := tx.Create(&existing).Error; err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		depIDs[d.OperatorCode+"|"+d.Code] = existing.ID
	}
	for _, a := range p.Assigns {
		row := models.RouteAssignment{
			ID: id.New(), FeedVersionID: feedID,
			OperatorID: opIDs[a.OperatorCode],
			DepotID:    depIDs[a.OperatorCode+"|"+a.DepotCode],
			RouteID:    a.RouteID,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

func computeFracs(tx *gorm.DB, feedID string) error {
	type row struct {
		TripID       string
		StopID       string
		StopSequence int
		Frac         float64
		ArrivalSec   int
		StopName     string
	}
	var rows []row
	if err := tx.Raw(`
		SELECT
			t.trip_id,
			st.stop_id,
			st.stop_sequence,
			COALESCE(ST_LineLocatePoint(sh.geom, ST_SetSRID(ST_MakePoint(s.lon, s.lat), 4326)), 0) AS frac,
			st.arrival_sec,
			s.name AS stop_name
		FROM stop_times st
		JOIN trips t ON t.trip_id = st.trip_id AND t.feed_version_id = st.feed_version_id
		JOIN stops s ON s.stop_id = st.stop_id AND s.feed_version_id = st.feed_version_id
		JOIN shapes sh ON sh.shape_id = t.shape_id AND sh.feed_version_id = t.feed_version_id
		WHERE st.feed_version_id = ?
	`, feedID).Scan(&rows).Error; err != nil {
		return err
	}
	fracs := make([]models.StopFrac, 0, len(rows))
	for _, r := range rows {
		fracs = append(fracs, models.StopFrac{
			ID: id.New(), FeedVersionID: feedID, TripID: r.TripID, StopID: r.StopID,
			StopSequence: r.StopSequence, Frac: r.Frac, ArrivalSec: r.ArrivalSec, StopName: r.StopName,
		})
	}
	return createBatches(tx, fracs, 500)
}

func createBatches[T any](tx *gorm.DB, rows []T, size int) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.CreateInBatches(rows, size).Error
}
