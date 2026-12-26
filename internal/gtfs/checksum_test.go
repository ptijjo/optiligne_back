package gtfs

import (
	"os"
	"path/filepath"
	"testing"
)

func createChecksumFixture(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	for _, name := range requiredFiles {
		err := os.WriteFile(
			filepath.Join(dir, name),
			[]byte("content:"+name),
			0600,
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestChecksumDir_Deterministic(t *testing.T) {
	first := createChecksumFixture(t)
	second := createChecksumFixture(t)

	a, err := ChecksumDir(first)
	if err != nil {
		t.Fatal(err)
	}

	b, err := ChecksumDir(second)
	if err != nil {
		t.Fatal(err)
	}

	if len(a) != 64 {
		t.Fatalf("expected SHA-256 hex checksum, got %q", a)
	}

	if a != b {
		t.Fatal("identical feeds must have identical checksums")
	}
}

func TestChecksumDir_DetectsContentChanges(t *testing.T) {
	for _, name := range requiredFiles {
		t.Run(name, func(t *testing.T) {
			dir := createChecksumFixture(t)

			before, err := ChecksumDir(dir)
			if err != nil {
				t.Fatal(err)
			}

			err = os.WriteFile(
				filepath.Join(dir, name),
				[]byte("modified:"+name),
				0600,
			)
			if err != nil {
				t.Fatal(err)
			}

			after, err := ChecksumDir(dir)
			if err != nil {
				t.Fatal(err)
			}

			if before == after {
				t.Fatalf("change in %s was not detected", name)
			}
		})
	}
}

func TestChecksumDir_CalendarDates(t *testing.T) {
	dir := createChecksumFixture(t)

	before, err := ChecksumDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "calendar_dates.txt")

	if err := os.WriteFile(
		path,
		[]byte("service_id,date,exception_type\nS1,20261225,2\n"),
		0600,
	); err != nil {
		t.Fatal(err)
	}

	after, err := ChecksumDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if before == after {
		t.Fatal("calendar_dates.txt addition was not detected")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	restored, err := ChecksumDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if restored != before {
		t.Fatal("expected original checksum after removing optional file")
	}
}

func TestChecksumDir_IgnoresUnrelatedFiles(t *testing.T) {
	dir := createChecksumFixture(t)

	before, err := ChecksumDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(
		filepath.Join(dir, "README.txt"),
		[]byte("Documentation"),
		0600,
	)
	if err != nil {
		t.Fatal(err)
	}

	after, err := ChecksumDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if before != after {
		t.Fatal("unrelated file must not affect checksum")
	}
}

func TestChecksumDir_RejectsIncompleteFeed(t *testing.T) {
	dir := createChecksumFixture(t)

	if err := os.Remove(
		filepath.Join(dir, "stop_times.txt"),
	); err != nil {
		t.Fatal(err)
	}

	checksum, err := ChecksumDir(dir)

	if err == nil {
		t.Fatal("expected missing file error")
	}

	if checksum != "" {
		t.Fatal("expected empty checksum on error")
	}
}
