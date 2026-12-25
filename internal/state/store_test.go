package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorePersistenceAndNonClobber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	s := NewStore(path)
	if got := s.AwayMode(false); got {
		t.Fatalf("expected default away=false, got true")
	}
	if got := s.RecordMode("cam1", "continuous"); got != "continuous" {
		t.Fatalf("expected default record mode continuous, got %q", got)
	}

	if err := s.SetRecordMode("cam1", "event"); err != nil {
		t.Fatalf("SetRecordMode failed: %v", err)
	}
	if err := s.SetAwayMode(true); err != nil {
		t.Fatalf("SetAwayMode failed: %v", err)
	}

	// Reload from disk (simulates container restart / rebuild).
	reloaded := NewStore(path)
	if !reloaded.AwayMode(false) {
		t.Fatalf("expected away_mode=true after reload")
	}
	if got := reloaded.RecordMode("cam1", "continuous"); got != "event" {
		t.Fatalf("expected cam1 record mode=event after reload, got %q", got)
	}
	if got := reloaded.RecordMode("cam2", "continuous"); got != "continuous" {
		t.Fatalf("expected cam2 record mode=continuous after reload, got %q", got)
	}

	// Changing away_mode again must not clobber record_modes.
	if err := reloaded.SetAwayMode(false); err != nil {
		t.Fatalf("SetAwayMode(false) failed: %v", err)
	}
	reloaded2 := NewStore(path)
	if reloaded2.AwayMode(true) {
		t.Fatalf("expected away_mode=false after second reload")
	}
	if got := reloaded2.RecordMode("cam1", "continuous"); got != "event" {
		t.Fatalf("expected cam1 record mode=event preserved, got %q", got)
	}
}

func TestStoreLegacyUpgrade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"away_mode": true}`), 0o600); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	s := NewStore(path)
	if !s.AwayMode(false) {
		t.Fatalf("expected legacy away_mode=true")
	}
	if got := s.RecordMode("cam1", "continuous"); got != "continuous" {
		t.Fatalf("expected default record mode continuous on legacy state, got %q", got)
	}
	if err := s.SetRecordMode("cam1", "event"); err != nil {
		t.Fatalf("SetRecordMode on legacy state failed: %v", err)
	}

	reloaded := NewStore(path)
	if !reloaded.AwayMode(false) {
		t.Fatalf("expected legacy away_mode=true preserved after adding record_mode")
	}
	if got := reloaded.RecordMode("cam1", "continuous"); got != "event" {
		t.Fatalf("expected cam1=event after reload, got %q", got)
	}
}

func TestStoreSetAllAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := NewStore(path)

	if err := s.SetRecordMode("cam1", "invalid"); err == nil {
		t.Fatalf("expected error for invalid mode")
	}
	if err := s.SetAllRecordModes([]string{"cam1", "cam2"}, "bogus"); err == nil {
		t.Fatalf("expected error for invalid mode in SetAllRecordModes")
	}
	if err := s.SetAllRecordModes([]string{"cam1", "cam2"}, "event"); err != nil {
		t.Fatalf("SetAllRecordModes failed: %v", err)
	}

	reloaded := NewStore(path)
	for _, id := range []string{"cam1", "cam2", "new_cam3"} {
		if got := reloaded.RecordMode(id, "continuous"); got != "event" {
			t.Fatalf("expected %s=event after SetAllRecordModes, got %q", id, got)
		}
	}
}

func TestStoreEventAwayOnlyPersistenceAndNonClobber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := NewStore(path)

	if s.EventAwayOnly(false) {
		t.Fatalf("expected default event_away_only=false")
	}
	if err := s.SetRecordMode("cam1", "event"); err != nil {
		t.Fatalf("SetRecordMode failed: %v", err)
	}
	if err := s.SetAwayMode(true); err != nil {
		t.Fatalf("SetAwayMode failed: %v", err)
	}
	if err := s.SetEventAwayOnly(true); err != nil {
		t.Fatalf("SetEventAwayOnly failed: %v", err)
	}

	reloaded := NewStore(path)
	if !reloaded.EventAwayOnly(false) {
		t.Fatalf("expected event_away_only=true after reload")
	}
	if !reloaded.AwayMode(false) {
		t.Fatalf("expected away_mode=true preserved")
	}
	if got := reloaded.RecordMode("cam1", "continuous"); got != "event" {
		t.Fatalf("expected record_mode=event preserved, got %q", got)
	}

	// Updating away_mode must not clobber event_away_only.
	if err := reloaded.SetAwayMode(false); err != nil {
		t.Fatalf("SetAwayMode(false) failed: %v", err)
	}
	reloaded2 := NewStore(path)
	if !reloaded2.EventAwayOnly(false) {
		t.Fatalf("expected event_away_only=true preserved after SetAwayMode")
	}
}
