package importjobs

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestArchiveStore_Save(t *testing.T) {
	store, err := NewArchiveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	content := "GTFS archive content"

	result, err := store.Save(
		context.Background(),
		strings.NewReader(content),
	)
	if err != nil {
		t.Fatal(err)
	}

	if result.JobID == "" {
		t.Fatal("expected job ID")
	}

	if result.Size != int64(len(content)) {
		t.Fatalf("unexpected size: %d", result.Size)
	}

	path, err := store.Path(result.JobID)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(saved) != content {
		t.Fatal("archive content was modified")
	}

	if err := store.Remove(result.JobID); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("archive should have been removed")
	}
}

func TestArchiveStore_RejectsInvalidUploads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		want    error
	}{
		{
			name:    "empty",
			content: "",
			want:    ErrEmptyArchive,
		},
		{
			name:    "too_large",
			content: "123456789",
			want:    ErrArchiveTooLarge,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()

			store, err := NewArchiveStore(root)
			if err != nil {
				t.Fatal(err)
			}

			store.maxBytes = 8

			_, err = store.Save(
				context.Background(),
				strings.NewReader(tc.content),
			)

			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}

			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}

			if len(entries) != 0 {
				t.Fatal("partial archive was not removed")
			}
		})
	}
}

func TestArchiveStore_RejectsInvalidPaths(t *testing.T) {
	store, err := NewArchiveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for _, jobID := range []string{
		"",
		"..",
		"../outside",
		`..\outside`,
		"/tmp/outside",
		`C:\outside`,
		"folder/job",
	} {
		t.Run(jobID, func(t *testing.T) {
			_, err := store.Path(jobID)

			if !errors.Is(err, ErrInvalidJobID) {
				t.Fatalf("expected invalid job ID, got %v", err)
			}

			err = store.Remove(jobID)

			if !errors.Is(err, ErrInvalidJobID) {
				t.Fatalf("expected invalid job ID, got %v", err)
			}
		})
	}
}

func TestArchiveStore_CanceledContext(t *testing.T) {
	root := t.TempDir()

	store, err := NewArchiveStore(root)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = store.Save(
		ctx,
		strings.NewReader("archive"),
	)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Fatal("canceled upload must not leave files")
	}
}
