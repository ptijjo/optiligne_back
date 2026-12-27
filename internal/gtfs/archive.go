package gtfs

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrInvalidArchive  = errors.New("invalid_gtfs_archive")
	ErrArchiveTooLarge = errors.New("gtfs_archive_too_large")
)

type archiveLimits struct {
	compressed int64
	perFile    int64
	total      int64
	entries    int
}

func defaultArchiveLimits() archiveLimits {
	return archiveLimits{
		compressed: 512 * 1024 * 1024,
		perFile:    1024 * 1024 * 1024,
		total:      2 * 1024 * 1024 * 1024,
		entries:    256,
	}
}

// ExtractArchive extrait les fichiers GTFS nécessaires dans un nouveau
// dossier privé. Le dossier parent doit être fourni par le serveur.
//
// Le dossier retourné appartient à l'appelant, qui assure son nettoyage.
func ExtractArchive(
	ctx context.Context,
	archivePath string,
	parentDir string,
) (string, error) {
	return extractArchive(
		ctx,
		archivePath,
		parentDir,
		defaultArchiveLimits(),
	)
}

func extractArchive(
	ctx context.Context,
	archivePath string,
	parentDir string,
	limits archiveLimits,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	archive, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer archive.Close()

	info, err := archive.Stat()
	if err != nil {
		return "", err
	}

	if !info.Mode().IsRegular() {
		return "", ErrInvalidArchive
	}

	if info.Size() > limits.compressed {
		return "", ErrArchiveTooLarge
	}

	reader, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}

	if len(reader.File) > limits.entries {
		return "", ErrArchiveTooLarge
	}

	files, err := validateArchiveEntries(reader.File, limits)
	if err != nil {
		return "", err
	}

	dir, err := os.MkdirTemp(parentDir, "gtfs-import-")
	if err != nil {
		return "", err
	}

	success := false

	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()

	var extracted int64

	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		remaining := limits.total - extracted
		limit := min(limits.perFile, remaining)

		written, err := extractArchiveFile(
			ctx,
			file,
			filepath.Join(dir, file.Name),
			limit,
		)
		if err != nil {
			return "", err
		}

		extracted += written
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	success = true

	return dir, nil
}

func validateArchiveEntries(
	entries []*zip.File,
	limits archiveLimits,
) ([]*zip.File, error) {
	allowed := make(map[string]bool)

	for _, name := range requiredFiles {
		allowed[name] = true
	}

	allowed[optionalCalendarDates] = true

	seen := make(map[string]bool)
	extracted := make(map[string]bool)

	files := make([]*zip.File, 0, len(allowed))

	var total uint64

	for _, entry := range entries {
		name := entry.Name

		if name == "" ||
			name == "." ||
			name == ".." ||
			strings.TrimSpace(name) != name ||
			strings.ContainsAny(name, "/\\:") ||
			strings.ContainsRune(name, 0) {
			return nil, fmt.Errorf(
				"%w: invalid entry name",
				ErrInvalidArchive,
			)
		}

		if !entry.Mode().IsRegular() {
			return nil, fmt.Errorf(
				"%w: unsupported entry type",
				ErrInvalidArchive,
			)
		}

		key := strings.ToLower(name)

		if seen[key] {
			return nil, fmt.Errorf(
				"%w: duplicate entry",
				ErrInvalidArchive,
			)
		}

		seen[key] = true

		size := entry.UncompressedSize64

		if size > uint64(limits.perFile) ||
			size > uint64(limits.total)-total {
			return nil, ErrArchiveTooLarge
		}

		total += size

		if allowed[name] {
			files = append(files, entry)
			extracted[name] = true
		}
	}

	for _, name := range requiredFiles {
		if !extracted[name] {
			return nil, fmt.Errorf(
				"%w: missing required file %s",
				ErrInvalidArchive,
				name,
			)
		}
	}

	return files, nil
}

func extractArchiveFile(
	ctx context.Context,
	entry *zip.File,
	destination string,
	limit int64,
) (int64, error) {
	in, err := entry.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	defer in.Close()

	out, err := os.OpenFile(
		destination,
		os.O_WRONLY|os.O_CREATE|os.O_EXCL,
		0600,
	)
	if err != nil {
		return 0, err
	}

	source := &io.LimitedReader{
		R: archiveContextReader{
			ctx:    ctx,
			reader: in,
		},
		N: limit + 1,
	}

	written, copyErr := io.Copy(out, source)
	closeErr := out.Close()

	if copyErr != nil {
		return 0, copyErr
	}

	if closeErr != nil {
		return 0, closeErr
	}

	if written > limit {
		return 0, ErrArchiveTooLarge
	}

	if uint64(written) != entry.UncompressedSize64 {
		return 0, ErrInvalidArchive
	}

	return written, nil
}

type archiveContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r archiveContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	return r.reader.Read(p)
}
