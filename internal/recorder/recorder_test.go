package recorder

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeClip(t *testing.T, path string, size int, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func TestRecorderMultiCamIsolationAndLegacyDir(t *testing.T) {
	root := t.TempDir()
	cam1Dir := filepath.Join(root, "cam1")
	cam2Dir := filepath.Join(root, "cam2")
	today := time.Now().Format("2006-01-02")
	oldDate := time.Now().AddDate(0, 0, -10).Format("2006-01-02")
	now := time.Now()
	old := now.AddDate(0, 0, -10)

	// Legacy clip directly under root/YYYY-MM-DD/
	writeClip(t, filepath.Join(root, today, "09-00-00.mp4"), 1024, now)
	writeClip(t, filepath.Join(root, oldDate, "08-00-00.mp4"), 512, old)

	// cam1 clip under root/cam1/YYYY-MM-DD/
	writeClip(t, filepath.Join(cam1Dir, today, "10-00-00_person.mp4"), 2048, now)
	writeClip(t, filepath.Join(cam1Dir, oldDate, "07-00-00.mp4"), 256, old)

	// cam2 clip under root/cam2/YYYY-MM-DD/ (must NOT be seen or deleted by cam1)
	writeClip(t, filepath.Join(cam2Dir, today, "11-00-00_motion.mp4"), 4096, now)
	writeClip(t, filepath.Join(cam2Dir, oldDate, "06-00-00.mp4"), 4096, old)

	rec1 := New(Options{
		CameraID:       "cam1",
		Dir:            cam1Dir,
		LegacyDir:      root,
		Mode:           "event",
		SegmentSeconds: 600,
		RetentionDays:  3,
	})
	rec2 := New(Options{
		CameraID:       "cam2",
		Dir:            cam2Dir,
		Mode:           "continuous",
		SegmentSeconds: 600,
		RetentionDays:  3,
	})

	clips1, err := rec1.ListClips(today)
	if err != nil {
		t.Fatalf("rec1.ListClips failed: %v", err)
	}
	if len(clips1) != 2 {
		t.Fatalf("expected 2 clips for cam1 (own + legacy), got %d: %+v", len(clips1), clips1)
	}
	if clips1[0].RelPath != today+"/10-00-00_person.mp4" || clips1[1].RelPath != "_legacy/"+today+"/09-00-00.mp4" {
		t.Fatalf("unexpected cam1 clip ordering/paths: %+v", clips1)
	}

	clips2, err := rec2.ListClips(today)
	if err != nil {
		t.Fatalf("rec2.ListClips failed: %v", err)
	}
	if len(clips2) != 1 || clips2[0].RelPath != today+"/11-00-00_motion.mp4" {
		t.Fatalf("unexpected cam2 clips: %+v", clips2)
	}

	// Path traversal checks
	for _, bad := range []string{
		"../cam2/" + today + "/11-00-00_motion.mp4",
		"_legacy/../cam2/" + today + "/11-00-00_motion.mp4",
		"_legacy/cam2/" + today + "/11-00-00_motion.mp4",
	} {
		if _, err := rec1.ResolveClipPath(bad); err == nil {
			t.Fatalf("expected error for traversal path %q", bad)
		}
	}

	// Legacy clip resolve & delete
	legacyPath, err := rec1.ResolveClipPath("_legacy/" + today + "/09-00-00.mp4")
	if err != nil {
		t.Fatalf("ResolveClipPath legacy failed: %v", err)
	}
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("resolved legacy path missing: %v", err)
	}

	// Cleanup on rec1 removes expired clips in cam1Dir and legacy root, NOT in cam2Dir.
	rec1.cleanupOldFiles()
	if _, err := os.Stat(filepath.Join(cam1Dir, oldDate, "07-00-00.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected cam1 expired clip deleted")
	}
	if _, err := os.Stat(filepath.Join(root, oldDate, "08-00-00.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected legacy expired clip deleted")
	}
	if _, err := os.Stat(filepath.Join(cam2Dir, oldDate, "06-00-00.mp4")); err != nil {
		t.Fatalf("expected cam2 expired clip untouched by rec1 cleanup: %v", err)
	}

	// Delete legacy clip via rec1
	if err := rec1.DeleteClip("_legacy/" + today + "/09-00-00.mp4"); err != nil {
		t.Fatalf("DeleteClip legacy failed: %v", err)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy clip deleted")
	}
}

func TestRecorderModeSwitching(t *testing.T) {
	rec := New(Options{Dir: t.TempDir(), Mode: "continuous"})
	if rec.Mode() != "continuous" {
		t.Fatalf("expected continuous, got %q", rec.Mode())
	}
	if err := rec.SetMode("event"); err != nil {
		t.Fatalf("SetMode(event) failed: %v", err)
	}
	if rec.Mode() != "event" {
		t.Fatalf("expected event, got %q", rec.Mode())
	}
	if err := rec.SetMode("weird"); err == nil {
		t.Fatalf("expected error for invalid mode")
	}
}
