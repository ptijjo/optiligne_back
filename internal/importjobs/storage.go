package importjobs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ptijjo/optiligne_back/pkg/id"
)

const MaxArchiveBytes int64 = 512 * 1024 * 1024

var (
	ErrArchiveTooLarge = errors.New("archive_too_large")
	ErrEmptyArchive    = errors.New("empty_archive")
	ErrInvalidJobID    = errors.New("invalid_job_id")
)

var validJobID = regexp.MustCompile(
	`^[a-z0-9][a-z0-9_-]{0,31}$`,
)

type StoredArchive struct {
	JobID string
	Size  int64
}

type ArchiveStore struct {
	root     string
	maxBytes int64
}

func NewArchiveStore(root string) (*ArchiveStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("import archive directory is required")
	}

	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(absolute, 0700); err != nil {
		return nil, err
	}

	return &ArchiveStore{
		root:     absolute,
		maxBytes: MaxArchiveBytes,
	}, nil
}

func (s *ArchiveStore) Save(
	ctx context.Context,
	source io.Reader,
) (StoredArchive, error) {
	var result StoredArchive

	if err := ctx.Err(); err != nil {
		return result, err
	}

	jobID := id.New()

	dir := filepath.Join(s.root, jobID)

	if err := os.Mkdir(dir, 0700); err != nil {
		return result, err
	}

	success := false

	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()

	archivePath := filepath.Join(dir, "source.zip")

	file, err := os.OpenFile(
		archivePath,
		os.O_CREATE|os.O_WRONLY|os.O_EXCL,
		0600,
	)
	if err != nil {
		return result, err
	}

	defer file.Close()

	reader := &io.LimitedReader{
		R: &archiveContextReader{
			ctx:    ctx,
			reader: source,
		},
		N: s.maxBytes + 1,
	}

	written, err := io.Copy(file, reader)

	if err != nil {
		return result, err
	}

	if written > s.maxBytes {
		return result, ErrArchiveTooLarge
	}

	if written == 0 {
		return result, ErrEmptyArchive
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	if err := file.Sync(); err != nil {
		return result, err
	}

	if err := file.Close(); err != nil {
		return result, err
	}

	success = true

	return StoredArchive{
		JobID: jobID,
		Size:  written,
	}, nil
}

func (s *ArchiveStore) Path(jobID string) (string, error) {
	if !validJobID.MatchString(jobID) {
		return "", ErrInvalidJobID
	}

	return filepath.Join(
		s.root,
		jobID,
		"source.zip",
	), nil
}

func (s *ArchiveStore) Remove(jobID string) error {
	if !validJobID.MatchString(jobID) {
		return ErrInvalidJobID
	}

	return os.RemoveAll(filepath.Join(s.root, jobID))
}

type archiveContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *archiveContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	return r.reader.Read(p)
}
