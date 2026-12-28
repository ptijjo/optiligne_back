// Outil hors ligne : prévisualise une correction et produit une nouvelle copie de shapes.txt.
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	stopID := flag.String("stop", "", "stop_id GTFS")
	lat := flag.Float64("lat", math.NaN(), "nouvelle latitude")
	lon := flag.Float64("lon", math.NaN(), "nouvelle longitude")
	dir := flag.String("dir", "GTFS", "dossier GTFS source (lecture seule)")
	output := flag.String("output", "", "nouveau fichier shapes.txt (sans remplacement)")
	flag.Parse()

	if flag.NArg() != 0 || strings.TrimSpace(*stopID) == "" || !validCoords(*lat, *lon) {
		log.Fatal("usage: shapefix -stop 1034178 -lat 49.201344 -lon 6.928857 [-dir GTFS] [-output nouveau-shapes.txt]")
	}

	shapeIDs, err := shapeIDsForStop(filepath.Join(*dir, "trips.txt"), filepath.Join(*dir, "stop_times.txt"), *stopID)
	if err != nil {
		log.Fatal(err)
	}
	if len(shapeIDs) == 0 {
		log.Fatalf("aucun shape pour stop %s", *stopID)
	}
	log.Printf("%d shape(s) à corriger pour stop %s", len(shapeIDs), *stopID)

	shapesPath := filepath.Join(*dir, "shapes.txt")
	best, err := findClosestPoints(shapesPath, shapeIDs, *lat, *lon)
	if err != nil {
		log.Fatal(err)
	}
	for id, pt := range best {
		log.Printf("  %s → seq %d (%.6f, %.6f) → (%.6f, %.6f)", id, pt.seq, pt.lat, pt.lon, *lat, *lon)
	}

	if len(best) != len(shapeIDs) {
		log.Fatal("tracés manquants : aucune sortie créée")
	}
	if *output == "" {
		log.Print("DRY-RUN : aucun fichier modifié. Utiliser -output pour créer une copie.")
		return
	}
	n, err := patchShapes(shapesPath, *output, best, *lat, *lon)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("copie créée : %s (%d lignes modifiées). Source inchangée.", *output, n)
}

type patchPoint struct {
	seq int
	lat float64
	lon float64
}

func shapeIDsForStop(tripsPath, stopTimesPath, stopID string) (map[string]struct{}, error) {
	tripShapes, err := loadTripShapes(tripsPath)
	if err != nil {
		return nil, err
	}
	out := map[string]struct{}{}
	err = eachCSV(stopTimesPath, func(h, row []string) error {
		if col(h, row, "stop_id") != stopID {
			return nil
		}
		tripID := col(h, row, "trip_id")
		if shapeID := tripShapes[tripID]; shapeID != "" {
			out[shapeID] = struct{}{}
		}
		return nil
	})
	return out, err
}

func loadTripShapes(path string) (map[string]string, error) {
	out := map[string]string{}
	err := eachCSV(path, func(h, row []string) error {
		tripID := col(h, row, "trip_id")
		shapeID := col(h, row, "shape_id")
		if tripID != "" && shapeID != "" {
			out[tripID] = shapeID
		}
		return nil
	})
	return out, err
}

func findClosestPoints(path string, shapeIDs map[string]struct{}, lat, lon float64) (map[string]patchPoint, error) {
	best := map[string]patchPoint{}
	bestDist := map[string]float64{}

	err := eachCSV(path, func(h, row []string) error {
		id := col(h, row, "shape_id")
		if _, ok := shapeIDs[id]; !ok {
			return nil
		}
		ptLat, latErr := strconv.ParseFloat(col(h, row, "shape_pt_lat"), 64)
		ptLon, lonErr := strconv.ParseFloat(col(h, row, "shape_pt_lon"), 64)
		seq, seqErr := strconv.Atoi(col(h, row, "shape_pt_sequence"))
		if latErr != nil || lonErr != nil || seqErr != nil || seq < 0 || !validCoords(ptLat, ptLon) {
			return fmt.Errorf("coordonnées ou séquence invalides pour le shape %s", id)
		}
		d := distM(ptLat, ptLon, lat, lon)
		if prev, ok := bestDist[id]; !ok || d < prev {
			bestDist[id] = d
			best[id] = patchPoint{seq: seq, lat: ptLat, lon: ptLon}
		}
		return nil
	})
	return best, err
}

func patchShapes(path, output string, best map[string]patchPoint, lat, lon float64) (int, error) {
	// shape_id → seq à remplacer
	targetSeq := map[string]int{}
	for id, pt := range best {
		targetSeq[id] = pt.seq
	}

	in, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	// O_EXCL interdit également les alias (lien symbolique ou lien dur
	// existant) de la source. Il n'y a aucune écriture sur le fichier source.
	tmp, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	success := false
	defer func() {
		_ = tmp.Close()
		if !success {
			_ = os.Remove(output)
		}
	}()

	r := csv.NewReader(in)
	r.LazyQuotes = true
	r.FieldsPerRecord = -1
	w := csv.NewWriter(tmp)

	header, err := r.Read()
	if err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := w.Write(header); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	idx := indexHeader(header)
	for _, name := range []string{"shape_id", "shape_pt_lat", "shape_pt_lon", "shape_pt_sequence"} {
		if _, ok := idx[name]; !ok {
			return 0, fmt.Errorf("colonne manquante : %s", name)
		}
	}

	changed := 0
	seen := make(map[string]bool)
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = tmp.Close()
			return 0, err
		}
		id := rowAt(row, idx, "shape_id")
		seq, seqErr := strconv.Atoi(rowAt(row, idx, "shape_pt_sequence"))
		if want, ok := targetSeq[id]; ok && seqErr == nil && seq == want {
			if seen[id] || idx["shape_pt_lat"] >= len(row) || idx["shape_pt_lon"] >= len(row) {
				return 0, fmt.Errorf("point cible invalide ou dupliqué : %s", id)
			}
			seen[id] = true
			setCol(row, idx, "shape_pt_lat", formatCoord(lat))
			setCol(row, idx, "shape_pt_lon", formatCoord(lon))
			changed++
		}
		if err := w.Write(row); err != nil {
			_ = tmp.Close()
			return 0, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if changed != len(targetSeq) {
		return 0, fmt.Errorf("points cibles manquants : %d/%d", changed, len(targetSeq))
	}
	success = true
	return changed, nil
}

func validCoords(lat, lon float64) bool {
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

func formatCoord(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func distM(lat1, lon1, lat2, lon2 float64) float64 {
	const earthR = 6371000.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLon := (lon2 - lon1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthR * math.Asin(math.Sqrt(a))
}

func indexHeader(header []string) map[string]int {
	m := make(map[string]int, len(header))
	for i, h := range header {
		m[strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))] = i
	}
	return m
}

func rowAt(row []string, idx map[string]int, name string) string {
	i, ok := idx[name]
	if !ok || i >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[i])
}

func setCol(row []string, idx map[string]int, name, value string) {
	if i, ok := idx[name]; ok && i < len(row) {
		row[i] = value
	}
}

func col(header, row []string, name string) string {
	for i, h := range header {
		if h == name && i < len(row) {
			return strings.TrimSpace(row[i])
		}
	}
	return ""
}

func eachCSV(path string, fn func(header, row []string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.LazyQuotes = true
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return err
	}
	for i := range header {
		header[i] = strings.TrimSpace(strings.TrimPrefix(header[i], "\ufeff"))
	}
	for {
		row, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(header, row); err != nil {
			return err
		}
	}
}
