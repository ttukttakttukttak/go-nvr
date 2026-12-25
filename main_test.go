package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go-nvr/internal/config"
	"go-nvr/internal/state"
)

func startMockONVIF(t *testing.T, profileToken string) (*httptest.Server, *[]string, *sync.Mutex, int) {
	t.Helper()
	var mu sync.Mutex
	var calls []string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		body := string(bodyBytes)
		mu.Lock()
		calls = append(calls, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
		switch {
		case strings.Contains(body, "GetSystemDateAndTime"):
			now := time.Now().UTC()
			_, _ = w.Write([]byte(
				`<s:Envelope><s:Body><GetSystemDateAndTimeResponse><SystemDateAndTime><UTCDateTime>` +
					`<Year>` + strconv.Itoa(now.Year()) + `</Year><Month>` + strconv.Itoa(int(now.Month())) + `</Month><Day>` + strconv.Itoa(now.Day()) + `</Day>` +
					`<Hour>` + strconv.Itoa(now.Hour()) + `</Hour><Minute>` + strconv.Itoa(now.Minute()) + `</Minute><Second>` + strconv.Itoa(now.Second()) + `</Second>` +
					`</UTCDateTime></SystemDateAndTime></GetSystemDateAndTimeResponse></s:Body></s:Envelope>`,
			))
		case strings.Contains(body, "GetCapabilities"):
			u := srv.URL + "/onvif/service"
			_, _ = w.Write([]byte(
				`<s:Envelope><s:Body><GetCapabilitiesResponse><Capabilities>` +
					`<Media><XAddr>` + u + `</XAddr></Media>` +
					`<PTZ><XAddr>` + u + `</XAddr></PTZ>` +
					`<Events><XAddr>` + u + `</XAddr></Events>` +
					`</Capabilities></GetCapabilitiesResponse></s:Body></s:Envelope>`,
			))
		case strings.Contains(body, "GetProfiles"):
			_, _ = w.Write([]byte(
				`<s:Envelope><s:Body><GetProfilesResponse><Profiles token="` + profileToken + `"/></GetProfilesResponse></s:Body></s:Envelope>`,
			))
		case strings.Contains(body, "GetPresets"):
			_, _ = w.Write([]byte(
				`<s:Envelope><s:Body><GetPresetsResponse><Preset token="p1"><Name>Home_` + profileToken + `</Name></Preset></GetPresetsResponse></s:Body></s:Envelope>`,
			))
		default:
			_, _ = w.Write([]byte(`<s:Envelope><s:Body/></s:Envelope>`))
		}
	}))
	t.Cleanup(srv.Close)

	_, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return srv, &calls, &mu, port
}

func boolPtr(b bool) *bool { return &b }

func TestMultiCameraIntegrationAndModePersistence(t *testing.T) {
	_, onvifCalls1, mu1, port1 := startMockONVIF(t, "prof_lr")
	_, onvifCalls2, mu2, port2 := startMockONVIF(t, "prof_fd")

	var discordMu sync.Mutex
	var discordPayloads []string
	discordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		discordMu.Lock()
		discordPayloads = append(discordPayloads, string(b))
		discordMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer discordSrv.Close()

	recRoot := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "state.json")

	// Seed clips: legacy clip under root, living_room clip, and front_door clip.
	today := time.Now().Format("2006-01-02")
	for rel, content := range map[string]string{
		filepath.Join(today, "08-00-00.mp4"):                          "legacy-data",
		filepath.Join("living_room", today, "09-00-00.mp4"):           "living-room-data",
		filepath.Join("front_door", today, "10-00-00_person.mp4"):     "front-door-data",
	} {
		p := filepath.Join(recRoot, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	makeCfg := func() *config.Config {
		return &config.Config{
			Server: config.ServerConfig{ListenAddr: ":0"},
			Auth:   config.AuthConfig{Enabled: false, Username: "admin", SessionHours: 24},
			Cameras: []config.CameraConfig{
				{
					ID:         "living_room",
					Name:       "거실",
					Host:       "127.0.0.1",
					RTSPPort:   554,
					ONVIFPort:  port1,
					User:       "u1",
					Password:   "p1",
					MainPath:   "/stream1",
					SubPath:    "/stream2",
					PTZEnabled: boolPtr(true),
				},
				{
					ID:         "front_door",
					Name:       "현관",
					Host:       "127.0.0.1",
					RTSPPort:   554,
					ONVIFPort:  port2,
					User:       "u2",
					Password:   "p2",
					MainPath:   "/stream1",
					SubPath:    "/stream2",
					PTZEnabled: boolPtr(false),
				},
			},
			Record: config.RecordConfig{
				Enabled:        true,
				Mode:           "continuous", // Deliberately continuous in config to test state.json override!
				Dir:            recRoot,
				SegmentSeconds: 600,
				RetentionDays:  3,
				AudioMode:      "aac",
			},
			Detect: config.DetectConfig{PostRecordSec: 20, Sensitivity: 0.03},
			Notify: config.NotifyConfig{
				DiscordWebhookURL: discordSrv.URL,
				AwayMode:          false,
				IncludeSnapshot:   false, // Skip ffmpeg in test
				CooldownSec:       30,
			},
			LiveView: config.LiveViewConfig{DefaultQuality: "sub", IdleStopSec: 5, AudioEnabled: true},
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := state.NewStore(stateFile)
	app, err := newNVRApp(ctx, makeCfg(), store, false)
	if err != nil {
		t.Fatalf("newNVRApp failed: %v", err)
	}
	httpSrv := httptest.NewServer(app.handler())
	defer httpSrv.Close()

	// 1. Check /api/status returns both cameras and legacy top-level fields.
	resp, err := http.Get(httpSrv.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		CameraCount     int              `json:"camera_count"`
		DefaultCameraID string           `json:"default_camera_id"`
		CameraName      string           `json:"camera_name"`
		TotalClips      int              `json:"total_clips"`
		EventAwayOnly   bool             `json:"event_away_only"`
		Cameras         []map[string]any `json:"cameras"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || st.CameraCount != 2 || len(st.Cameras) != 2 {
		t.Fatalf("unexpected status: code=%d %+v", resp.StatusCode, st)
	}
	if st.EventAwayOnly {
		t.Fatalf("expected default event_away_only=false in /api/status")
	}
	if st.DefaultCameraID != "living_room" || st.CameraName != "거실" {
		t.Fatalf("unexpected default aliases: %+v", st)
	}
	if st.TotalClips != 3 {
		t.Fatalf("expected 3 total clips (living_room + legacy + front_door), got %d", st.TotalClips)
	}

	// 2. Switch front_door to event mode and enable away mode.
	postJSON := func(url string, payload any) *http.Response {
		b, _ := json.Marshal(payload)
		r, err := http.Post(url, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatalf("POST %s failed: %v", url, err)
		}
		return r
	}
	r := postJSON(httpSrv.URL+"/api/recorder/mode", map[string]string{"camera_id": "front_door", "mode": "event"})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("set front_door mode failed: %d", r.StatusCode)
	}
	r = postJSON(httpSrv.URL+"/api/notify/away", map[string]bool{"away": true})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("set away_mode failed: %d", r.StatusCode)
	}

	// 3. Simulate container restart/rebuild (config.Record.Mode is STILL "continuous").
	restartedStore := state.NewStore(stateFile)
	restartedApp, err := newNVRApp(ctx, makeCfg(), restartedStore, false)
	if err != nil {
		t.Fatalf("restarted newNVRApp failed: %v", err)
	}
	if got := restartedApp.byID["front_door"].rec.Mode(); got != "event" {
		t.Fatalf("expected front_door persisted mode=event after restart, got %q", got)
	}
	if got := restartedApp.byID["living_room"].rec.Mode(); got != "continuous" {
		t.Fatalf("expected living_room mode=continuous after restart, got %q", got)
	}
	if !restartedApp.discord.IsAway() {
		t.Fatalf("expected away_mode=true persisted after restart")
	}

	// 4. Bulk mode switch ("all") -> event, then verify restart persistence.
	restartedSrv := httptest.NewServer(restartedApp.handler())
	defer restartedSrv.Close()
	r = postJSON(restartedSrv.URL+"/api/recorder/mode", map[string]string{"camera_id": "all", "mode": "event"})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("set all mode failed: %d", r.StatusCode)
	}
	restartedAgain, err := newNVRApp(ctx, makeCfg(), state.NewStore(stateFile), false)
	if err != nil {
		t.Fatal(err)
	}
	if restartedAgain.byID["living_room"].rec.Mode() != "event" || restartedAgain.byID["front_door"].rec.Mode() != "event" {
		t.Fatalf("expected both cameras event after bulk switch + restart")
	}

	// 5. PTZ routes to living_room ONVIF server and rejects front_door (ptz_enabled: false).
	r = postJSON(httpSrv.URL+"/api/ptz/move", map[string]any{"camera_id": "living_room", "x": 0.5, "y": 0})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("living_room ptz move failed: %d", r.StatusCode)
	}
	mu1.Lock()
	foundMove := false
	for _, c := range *onvifCalls1 {
		if strings.Contains(c, "ContinuousMove") && strings.Contains(c, "prof_lr") {
			foundMove = true
		}
	}
	mu1.Unlock()
	if !foundMove {
		t.Fatalf("expected ContinuousMove sent to living_room ONVIF server")
	}

	r = postJSON(httpSrv.URL+"/api/ptz/move", map[string]any{"camera_id": "front_door", "x": 0.5, "y": 0})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for PTZ-disabled camera, got %d", r.StatusCode)
	}
	mu2.Lock()
	if len(*onvifCalls2) != 0 {
		t.Fatalf("expected 0 ONVIF calls to front_door, got %d", len(*onvifCalls2))
	}
	mu2.Unlock()

	// 6. Discord test notification includes selected camera name.
	r = postJSON(httpSrv.URL+"/api/notify/test?camera=front_door", map[string]string{})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("discord test failed: %d", r.StatusCode)
	}
	discordMu.Lock()
	if len(discordPayloads) == 0 || !strings.Contains(discordPayloads[0], "현관") {
		t.Fatalf("expected Discord payload to mention 현관, got: %v", discordPayloads)
	}
	discordMu.Unlock()

	// 7. Recordings isolation & legacy clip download + delete.
	recResp, err := http.Get(httpSrv.URL + "/api/recordings?camera=front_door")
	if err != nil {
		t.Fatal(err)
	}
	var recData struct {
		CameraID string           `json:"camera_id"`
		Clips    []map[string]any `json:"clips"`
	}
	_ = json.NewDecoder(recResp.Body).Decode(&recData)
	recResp.Body.Close()
	if recData.CameraID != "front_door" || len(recData.Clips) != 1 {
		t.Fatalf("expected 1 clip for front_door, got %+v", recData)
	}

	dlResp, err := http.Get(httpSrv.URL + "/api/recordings/file/_legacy/" + today + "/08-00-00.mp4?camera=living_room&download=1")
	if err != nil {
		t.Fatal(err)
	}
	dlBody, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || string(dlBody) != "legacy-data" || dlResp.Header.Get("Content-Disposition") != "attachment" {
		t.Fatalf("unexpected legacy download: code=%d body=%q disp=%q", dlResp.StatusCode, string(dlBody), dlResp.Header.Get("Content-Disposition"))
	}

	delReq, _ := http.NewRequest(http.MethodDelete, httpSrv.URL+"/api/recordings/file/_legacy/"+today+"/08-00-00.mp4?camera=living_room", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected legacy delete 200, got %d", delResp.StatusCode)
	}

	// 8. Unknown camera returns 404.
	for _, path := range []string{
		"/api/status?camera=nope",
		"/api/recordings?camera=nope",
		"/api/live/stream?camera=nope",
		"/api/ptz/presets?camera=nope",
	} {
		ur, err := http.Get(httpSrv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		ur.Body.Close()
		if ur.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", path, ur.StatusCode)
		}
	}

	// 9. event_away_only toggle, gating logic, and restart persistence.
	r = postJSON(httpSrv.URL+"/api/recorder/away-only", map[string]bool{"event_away_only": true})
	var aoResp struct {
		OK            bool `json:"ok"`
		EventAwayOnly bool `json:"event_away_only"`
	}
	_ = json.NewDecoder(r.Body).Decode(&aoResp)
	r.Body.Close()
	if r.StatusCode != http.StatusOK || !aoResp.OK || !aoResp.EventAwayOnly {
		t.Fatalf("unexpected away-only POST response: code=%d %+v", r.StatusCode, aoResp)
	}

	getAO, err := http.Get(httpSrv.URL + "/api/recorder/away-only")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(getAO.Body).Decode(&aoResp)
	getAO.Body.Close()
	if getAO.StatusCode != http.StatusOK || !aoResp.EventAwayOnly {
		t.Fatalf("unexpected away-only GET response: code=%d %+v", getAO.StatusCode, aoResp)
	}

	// Simulate restart: event_away_only must remain true even when config defaults to false.
	restartedAO, err := newNVRApp(ctx, makeCfg(), state.NewStore(stateFile), false)
	if err != nil {
		t.Fatal(err)
	}
	if !restartedAO.isEventAwayOnly() {
		t.Fatalf("expected event_away_only=true persisted after restart")
	}

	// Gating check:
	// - event_away_only=true, away=false -> do NOT record
	restartedAO.setAway(false)
	if restartedAO.shouldRecordEvent() {
		t.Fatalf("expected shouldRecordEvent=false when event_away_only=true and away=false")
	}
	// - event_away_only=true, away=true -> DO record
	restartedAO.setAway(true)
	if !restartedAO.shouldRecordEvent() {
		t.Fatalf("expected shouldRecordEvent=true when event_away_only=true and away=true")
	}
	// - event_away_only=false, away=false -> DO record
	if err := restartedAO.setEventAwayOnly(false); err != nil {
		t.Fatal(err)
	}
	restartedAO.setAway(false)
	if !restartedAO.shouldRecordEvent() {
		t.Fatalf("expected shouldRecordEvent=true when event_away_only=false and away=false")
	}
}
