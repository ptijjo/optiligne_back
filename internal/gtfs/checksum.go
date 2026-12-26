package gtfs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

const optionalCalendarDates = "calendar_dates.txt"

// ChecksumDir calcule une empreinte SHA-256 déterministe
// des fichiers GTFS utilisés par l'importer.
func ChecksumDir(dir string) (string, error) {
	files := append([]string(nil), requiredFiles...)
	files = append(files, optionalCalendarDates)

	sort.Strings(files)

	checksum := sha256.New()

	for _, name := range files {
		path := filepath.Join(dir, name)

		file, err := os.Open(path)
		if err != nil {
			if name == optionalCalendarDates &&
				errors.Is(err, os.ErrNotExist) {
				continue
			}

			return "", fmt.Errorf(
				"gtfs checksum %s: %w",
				name,
				err,
			)
		}

		fileHash := sha256.New()

		_, readErr := io.Copy(fileHash, file)
		closeErr := file.Close()

		if readErr != nil {
			return "", fmt.Errorf(
				"gtfs checksum %s: %w",
				name,
				readErr,
			)
		}

		if closeErr != nil {
			return "", fmt.Errorf(
				"gtfs checksum %s: %w",
				name,
				closeErr,
			)
		}

		fmt.Fprintf(
			checksum,
			"%s:%x\n",
			name,
			fileHash.Sum(nil),
		)
	}

	return hex.EncodeToString(checksum.Sum(nil)), nil
}
