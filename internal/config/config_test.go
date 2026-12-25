package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadLegacySingleCamera(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := `{
		"camera": {
			"name": "tapo_cam",
			"host": "192.168.0.10",
			"user": "u",
			"password": "p"
		},
		"record": {"mode": "event", "dir": "/recordings"}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CAM_HOST", "192.168.0.99")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.Cameras) != 1 {
		t.Fatalf("expected 1 camera, got %d", len(cfg.Cameras))
	}
	cam := cfg.Cameras[0]
	if cam.ID != "tapo_cam" {
		t.Fatalf("expected ID tapo_cam, got %q", cam.ID)
	}
	if cam.Host != "192.168.0.99" {
		t.Fatalf("expected env override host 192.168.0.99, got %q", cam.Host)
	}
	if cfg.Camera == nil || cfg.Camera.ID != "tapo_cam" {
		t.Fatalf("expected legacy cfg.Camera synced")
	}
}

func TestLoadMultiCameraNoGhostAndOverrides(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := `{
		"cameras": [
			{
				"id": "living_room",
				"name": "거실",
				"host": "192.168.1.10"
			},
			{
				"name": "현관 카메라",
				"host": "192.168.1.11",
				"ptz_enabled": false,
				"record_mode": "event",
				"live_audio": false
			},
			{
				"name": "현관 카메라",
				"host": "192.168.1.12",
				"enabled": false
			},
			{
				"id": "_legacy",
				"name": "All",
				"host": "192.168.1.13"
			}
		],
		"record": {"enabled": true, "mode": "continuous", "audio_mode": "aac"},
		"live_view": {"audio_enabled": true}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.Cameras) != 4 {
		t.Fatalf("expected exactly 4 cameras (no ghost default), got %d", len(cfg.Cameras))
	}
	if cfg.Cameras[0].ID != "living_room" {
		t.Fatalf("expected living_room, got %q", cfg.Cameras[0].ID)
	}
	// Korean name slugifies to empty -> cam2
	if cfg.Cameras[1].ID != "cam2" {
		t.Fatalf("expected cam2, got %q", cfg.Cameras[1].ID)
	}
	if cfg.Cameras[1].IsPTZEnabled() {
		t.Fatalf("expected cam2 ptz disabled")
	}
	if cfg.Cameras[1].EffectiveRecordMode(cfg.Record) != "event" {
		t.Fatalf("expected cam2 effective record mode event")
	}
	if cfg.Cameras[1].EffectiveLiveAudio(cfg.LiveView) {
		t.Fatalf("expected cam2 effective live audio false")
	}
	if cfg.Cameras[0].EffectiveRecordMode(cfg.Record) != "continuous" {
		t.Fatalf("expected cam1 inherits continuous")
	}
	if !cfg.Cameras[0].EffectiveLiveAudio(cfg.LiveView) {
		t.Fatalf("expected cam1 inherits live audio true")
	}
	// Reserved ID "_legacy" should be replaced with safe fallback cam4
	if cfg.Cameras[3].ID == "_legacy" || cfg.Cameras[3].ID == "all" || cfg.Cameras[3].ID == "" {
		t.Fatalf("expected reserved ID sanitized, got %q", cfg.Cameras[3].ID)
	}

	active := cfg.ActiveCameras()
	if len(active) != 3 {
		t.Fatalf("expected 3 active cameras (1 disabled), got %d", len(active))
	}
}

func TestDuplicateIDsSanitized(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := `{
		"cameras": [
			{"name": "Front Door", "host": "10.0.0.1"},
			{"name": "Front Door", "host": "10.0.0.2"},
			{"id": "front_door", "name": "Other", "host": "10.0.0.3"}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	want := []string{"front_door", "front_door_2", "front_door_3"}
	for i, w := range want {
		if cfg.Cameras[i].ID != w {
			t.Fatalf("cam[%d] ID = %q, want %q", i, cfg.Cameras[i].ID, w)
		}
	}
}

func TestExistingUserConfigLoadsBackwardsCompatible(t *testing.T) {
	path := filepath.Join("..", "..", "config", "config.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skip("no local config/config.json")
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("failed to load existing config/config.json: %v", err)
	}
	if len(cfg.Cameras) != 1 || cfg.Cameras[0].ID != "tapo_cam" {
		t.Fatalf("unexpected cameras from existing config: count=%d firstID=%q", len(cfg.Cameras), cfg.Cameras[0].ID)
	}
}

func TestRecordEventAwayOnlyConfigAndEnv(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := `{
		"camera": {"name": "cam1", "host": "192.168.1.10"},
		"record": {"mode": "event", "event_away_only": true}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !cfg.Record.EventAwayOnly {
		t.Fatalf("expected record.event_away_only=true from JSON")
	}

	t.Setenv("RECORD_EVENT_AWAY_ONLY", "false")
	cfg2, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load with env failed: %v", err)
	}
	if cfg2.Record.EventAwayOnly {
		t.Fatalf("expected RECORD_EVENT_AWAY_ONLY=false override")
	}
}
