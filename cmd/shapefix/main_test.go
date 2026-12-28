package main

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run the actual CLI in a child test process, including its flag handling
// and exit status. This also compiles against the pre-change main for RED.
func TestShapefixHelperProcess(t *testing.T) {
	if os.Getenv("OPTILIGNE_SHAPEFIX_TEST_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			// The testing package has consumed its own flags. Reset FlagSet
			// in the child so main can process only the requested CLI flags.
			flag.CommandLine = flag.NewFlagSet("shapefix", flag.ExitOnError)
			os.Args = append([]string{"shapefix"}, os.Args[i+1:]...)
			main()
			return
		}
	}
	os.Exit(2)
}

func runShapefix(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestShapefixHelperProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "OPTILIGNE_SHAPEFIX_TEST_PROCESS=1")
	return cmd.CombinedOutput()
}

func TestShapefixOffline(t *testing.T) {
	makeFixture := func(t *testing.T) (string, string, []byte) {
		t.Helper()
		dir := t.TempDir()
		original := []byte("shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nSH,49,6.7,1\nSH,49.1,6.8,2\n")
		for name, content := range map[string][]byte{
			"trips.txt":      []byte("trip_id,shape_id\nT,SH\n"),
			"stop_times.txt": []byte("trip_id,stop_id\nT,S\n"),
			"shapes.txt":     original,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir, filepath.Join(dir, "shapes.txt"), original
	}
	checkSource := func(t *testing.T, path string, want []byte) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, want) {
			t.Fatalf("source changed: %q %v", b, err)
		}
	}
	t.Run("dry_run_never_changes_source", func(t *testing.T) {
		dir, source, original := makeFixture(t)
		out, err := runShapefix(t, "-dir", dir, "-stop", "S", "-lat", "49.01", "-lon", "6.71")
		if err != nil || !strings.Contains(string(out), "DRY-RUN") {
			t.Errorf("expected dry run: %s %v", out, err)
		}
		checkSource(t, source, original)
	})
	t.Run("creates_separate_copy", func(t *testing.T) {
		dir, source, original := makeFixture(t)
		target := filepath.Join(t.TempDir(), "shapes.txt")
		out, err := runShapefix(t, "-dir", dir, "-stop", "S", "-lat", "49.01", "-lon", "6.71", "-output", target)
		if err != nil {
			t.Fatalf("copy failed: %s %v", out, err)
		}
		checkSource(t, source, original)
		b, err := os.ReadFile(target)
		if err != nil || !bytes.Contains(b, []byte("SH,49.01,6.71,1")) || !bytes.Contains(b, []byte("SH,49.1,6.8,2")) {
			t.Fatalf("unexpected copy: %q %v", b, err)
		}
	})
	t.Run("refuses_source_and_existing_destination", func(t *testing.T) {
		dir, source, original := makeFixture(t)
		target := filepath.Join(t.TempDir(), "existing.txt")
		if err := os.WriteFile(target, []byte("keep me"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{source, target} {
			if out, err := runShapefix(t, "-dir", dir, "-stop", "S", "-lat", "49.01", "-lon", "6.71", "-output", path); err == nil {
				t.Errorf("overwriting accepted: %s", out)
			}
		}
		checkSource(t, source, original)
		checkSource(t, target, []byte("keep me"))
	})
	t.Run("invalid_coordinates_rejected", func(t *testing.T) {
		dir, source, original := makeFixture(t)
		if out, err := runShapefix(t, "-dir", dir, "-stop", "S", "-lat", "NaN", "-lon", "6.71"); err == nil {
			t.Errorf("NaN accepted: %s", out)
		}
		checkSource(t, source, original)
	})
}
