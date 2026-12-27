package gtfs

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type archiveEntry struct {
	name    string
	content string
	mode    os.FileMode
}

func validArchiveEntries() []archiveEntry {
	entries := make([]archiveEntry, 0, len(requiredFiles))

	for _, name := range requiredFiles {
		entries = append(entries, archiveEntry{
			name:    name,
			content: "test GTFS content",
		})
	}

	return entries
}

func createTestArchive(
	t *testing.T,
	entries []archiveEntry,
) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "feed.zip")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	writer := zip.NewWriter(file)

	for _, entry := range entries {
		header := &zip.FileHeader{
			Name:   entry.name,
			Method: zip.Deflate,
		}

		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}

		out, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := out.Write([]byte(entry.content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestExtractArchive_ValidFeed(t *testing.T) {
	entries := validArchiveEntries()

	entries = append(entries,
		archiveEntry{
			name:    "calendar_dates.txt",
			content: "optional calendar",
		},
		archiveEntry{
			name:    "README.txt",
			content: "ignored file",
		},
	)

	archive := createTestArchive(t, entries)

	dir, err := ExtractArchive(
		context.Background(),
		archive,
		t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range requiredFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		if string(data) != "test GTFS content" {
			t.Errorf("unexpected content for %s", name)
		}
	}

	if _, err := ChecksumDir(dir); err != nil {
		t.Fatalf("extracted feed cannot be checksummed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "calendar_dates.txt")); err != nil {
		t.Fatal("optional calendar must be extracted")
	}

	if _, err := os.Stat(filepath.Join(dir, "README.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unrelated file must not be extracted")
	}
}

func TestExtractArchive_RejectsInvalidEntries(t *testing.T) {
	cases := []struct {
		name  string
		entry archiveEntry
	}{
		{
			name:  "parent_traversal",
			entry: archiveEntry{name: "../escape.txt"},
		},
		{
			name:  "absolute_path",
			entry: archiveEntry{name: "/escape.txt"},
		},
		{
			name:  "windows_traversal",
			entry: archiveEntry{name: `..\escape.txt`},
		},
		{
			name:  "windows_absolute_path",
			entry: archiveEntry{name: `C:\escape.txt`},
		},
		{
			name:  "nested_directory",
			entry: archiveEntry{name: "folder/stops.txt"},
		},
		{
			name:  "duplicate_file",
			entry: archiveEntry{name: requiredFiles[0]},
		},
		{
			name: "symbolic_link",
			entry: archiveEntry{
				name:    "link.txt",
				content: "../target",
				mode:    os.ModeSymlink | 0777,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := append(validArchiveEntries(), tc.entry)

			archive := createTestArchive(t, entries)

			parent := t.TempDir()

			dir, err := ExtractArchive(
				context.Background(),
				archive,
				parent,
			)

			if !errors.Is(err, ErrInvalidArchive) {
				t.Fatalf("expected invalid archive, got %v", err)
			}

			if dir != "" {
				t.Error("must not return a partial directory")
			}

			files, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}

			if len(files) != 0 {
				t.Error("partial extraction must be removed")
			}
		})
	}
}

func TestExtractArchive_MissingRequiredFile(t *testing.T) {
	entries := validArchiveEntries()
	entries = entries[1:]

	archive := createTestArchive(t, entries)

	_, err := ExtractArchive(
		context.Background(),
		archive,
		t.TempDir(),
	)

	if !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("expected invalid archive, got %v", err)
	}
}

func TestExtractArchive_SizeLimits(t *testing.T) {
	archive := createTestArchive(t, validArchiveEntries())

	cases := []struct {
		name   string
		change func(*archiveLimits)
	}{
		{
			name: "compressed_size",
			change: func(l *archiveLimits) {
				l.compressed = 1
			},
		},
		{
			name: "file_size",
			change: func(l *archiveLimits) {
				l.perFile = 1
			},
		},
		{
			name: "total_size",
			change: func(l *archiveLimits) {
				l.total = 1
			},
		},
		{
			name: "entry_count",
			change: func(l *archiveLimits) {
				l.entries = 1
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limits := defaultArchiveLimits()
			tc.change(&limits)

			_, err := extractArchive(
				context.Background(),
				archive,
				t.TempDir(),
				limits,
			)

			if !errors.Is(err, ErrArchiveTooLarge) {
				t.Fatalf("expected size limit error, got %v", err)
			}
		})
	}
}

func TestExtractArchive_CanceledContext(t *testing.T) {
	archive := createTestArchive(t, validArchiveEntries())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := ExtractArchive(ctx, archive, t.TempDir())

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled context, got %v", err)
	}
}
