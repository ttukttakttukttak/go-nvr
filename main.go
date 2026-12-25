package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"go-nvr/internal/auth"
	"go-nvr/internal/config"
	"go-nvr/internal/detect"
	"go-nvr/internal/notify"
	"go-nvr/internal/onvif"
	"go-nvr/internal/presence"
	"go-nvr/internal/recorder"
	"go-nvr/internal/state"
	"go-nvr/internal/stream"
	"go-nvr/web"
)

type cameraUnit struct {
	cfg        config.CameraConfig
	ptz        *onvif.Client
	rec        *recorder.Recorder
	det        *detect.Detector
	subHub     *stream.Hub
	mainHub    *stream.Hub
	recEnabled bool
	liveAudio  bool
	ptzEnabled bool
}

type nvrApp struct {
	cfg           *config.Config
	store         *state.Store
	authMgr       *auth.Manager
	discord       *notify.DiscordNotifier
	pres          *presence.Watcher
	cameras       []*cameraUnit
	byID          map[string]*cameraUnit
	eventAwayMu   sync.RWMutex
	eventAwayOnly bool
}

func (a *nvrApp) isEventAwayOnly() bool {
	a.eventAwayMu.RLock()
	defer a.eventAwayMu.RUnlock()
	return a.eventAwayOnly
}

func (a *nvrApp) shouldRecordEvent() bool {
	return !a.isEventAwayOnly() || a.discord.IsAway()
}

func (a *nvrApp) setEventAwayOnly(v bool) error {
	a.eventAwayMu.Lock()
	a.eventAwayOnly = v
	a.eventAwayMu.Unlock()

	if err := a.store.SetEventAwayOnly(v); err != nil {
		return err
	}
	if v && !a.discord.IsAway() {
		for _, u := range a.cameras {
			u.rec.StopEvent()
		}
	}
	log.Printf("[recorder] event_away_only -> %v", v)
	return nil
}

func (a *nvrApp) setAway(away bool) {
	a.discord.SetAway(away)
	if !away && a.isEventAwayOnly() {
		for _, u := range a.cameras {
			u.rec.StopEvent()
		}
	}
}

func newNVRApp(ctx context.Context, cfg *config.Config, store *state.Store, startBackground bool) (*nvrApp, error) {
	activeCams := cfg.ActiveCameras()
	if len(activeCams) == 0 {
		return nil, fmt.Errorf("no enabled cameras found in config")
	}

	authMgr, err := auth.NewManager(
		cfg.Auth.Enabled,
		cfg.Auth.Username,
		cfg.Auth.Password,
		cfg.Auth.SessionHours,
		cfg.Auth.CookieSecure,
	)
	if err != nil {
		return nil, fmt.Errorf("auth init failed: %w", err)
	}

	if store == nil {
		store = state.NewStore("")
	}

	// Discord webhook notifier (with away mode, state persistence, per-camera snapshot + cooldown).
	discord := notify.NewDiscord(notify.DiscordOptions{
		WebhookURL:      cfg.Notify.DiscordWebhookURL,
		AwayMode:        cfg.Notify.AwayMode,
		StateStore:      store,
		PersonOnly:      cfg.Notify.PersonOnly,
		IncludeSnapshot: cfg.Notify.IncludeSnapshot,
		CooldownSec:     cfg.Notify.CooldownSec,
	})

	app := &nvrApp{
		cfg:           cfg,
		store:         store,
		authMgr:       authMgr,
		discord:       discord,
		cameras:       make([]*cameraUnit, 0, len(activeCams)),
		byID:          make(map[string]*cameraUnit, len(activeCams)),
		eventAwayOnly: store.EventAwayOnly(cfg.Record.EventAwayOnly),
	}

	// Auto away-mode presence watcher (checks home Wi-Fi phone IP/MAC).
	app.pres = presence.New(presence.Options{
		Enabled:          cfg.Presence.Enabled,
		Targets:          cfg.Presence.Phones,
		CheckIntervalSec: cfg.Presence.CheckIntervalSec,
		AwayAfterSec:     cfg.Presence.AwayAfterSec,
	}, discord.IsAway, app.setAway)

	idleStop := time.Duration(cfg.LiveView.IdleStopSec) * time.Second

	for i, cam := range activeCams {
		camCopy := cam
		ptz := onvif.NewClient(
			camCopy.ONVIFEndpoint(),
			camCopy.User,
			camCopy.Password,
			camCopy.ProfileToken,
			camCopy.PTZInvertX,
			camCopy.PTZInvertY,
		).WithName(camCopy.ID)

		recDir := strings.TrimSpace(camCopy.RecordDir)
		if recDir == "" {
			recDir = filepath.Join(cfg.Record.Dir, camCopy.ID)
		}
		legacyDir := ""
		if i == 0 && filepath.Clean(recDir) != filepath.Clean(cfg.Record.Dir) {
			legacyDir = cfg.Record.Dir
		}

		defaultMode := camCopy.EffectiveRecordMode(cfg.Record)
		initialMode := store.RecordMode(camCopy.ID, defaultMode)
		recEnabled := camCopy.EffectiveRecordEnabled(cfg.Record)
		liveAudio := camCopy.EffectiveLiveAudio(cfg.LiveView)
		ptzEnabled := camCopy.IsPTZEnabled()
		postRecordSec := camCopy.EffectivePostRecordSec(cfg.Detect)
		audioMode := camCopy.EffectiveAudioMode(cfg.Record)
		onvifEvents := camCopy.EffectiveONVIFEvents(cfg.Detect)
		pixelMotion := camCopy.EffectivePixelMotion(cfg.Detect)
		personOnly := camCopy.EffectivePersonOnly(cfg.Detect)
		sensitivity := camCopy.EffectiveSensitivity(cfg.Detect)

		rec := recorder.New(recorder.Options{
			CameraID:       camCopy.ID,
			CameraName:     camCopy.Name,
			RTSPURL:        camCopy.GetMainRTSPURL(),
			Dir:            recDir,
			LegacyDir:      legacyDir,
			Mode:           initialMode,
			SegmentSeconds: cfg.Record.SegmentSeconds,
			RetentionDays:  cfg.Record.RetentionDays,
			AudioMode:      audioMode,
			PostRecordSec:  postRecordSec,
		})

		camID := camCopy.ID
		camName := camCopy.Name
		subRTSP := camCopy.GetSubRTSPURL()
		det := detect.New(detect.Options{
			CameraID:    camID,
			SubRTSPURL:  subRTSP,
			ONVIFClient: ptz,
			ONVIFEvents: onvifEvents,
			PixelMotion: pixelMotion,
			PersonOnly:  personOnly,
			Sensitivity: sensitivity,
		}, func(kind string) {
			if app.shouldRecordEvent() {
				rec.TriggerEvent(kind)
			}
			discord.Notify(camID, camName, subRTSP, kind)
		})

		subHub := stream.NewHub(camID+":sub", subRTSP, liveAudio, idleStop)
		mainHub := stream.NewHub(camID+":main", camCopy.GetMainRTSPURL(), liveAudio, idleStop)

		unit := &cameraUnit{
			cfg:        camCopy,
			ptz:        ptz,
			rec:        rec,
			det:        det,
			subHub:     subHub,
			mainHub:    mainHub,
			recEnabled: recEnabled,
			liveAudio:  liveAudio,
			ptzEnabled: ptzEnabled,
		}
		app.cameras = append(app.cameras, unit)
		app.byID[camID] = unit

		if startBackground {
			go func(u *cameraUnit) {
				initCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				defer cancel()
				if err := u.ptz.Init(initCtx); err != nil {
					log.Printf("[onvif:%s] initial discovery warning (will retry on command): %v", u.cfg.ID, err)
				} else {
					log.Printf("[onvif:%s] ready (profile=%s)", u.cfg.ID, u.ptz.ProfileToken())
				}
			}(unit)

			if unit.recEnabled {
				unit.rec.Start(ctx)
			} else {
				log.Printf("[recorder:%s] disabled by config", unit.cfg.ID)
			}

			if onvifEvents || pixelMotion {
				unit.det.Start(ctx)
			}
		}
	}

	if startBackground {
		app.pres.Start(ctx)
	}
	return app, nil
}

func (a *nvrApp) resolveCamera(id string) (*cameraUnit, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		if len(a.cameras) == 0 {
			return nil, false
		}
		return a.cameras[0], true
	}
	cam, ok := a.byID[id]
	return cam, ok
}

func (a *nvrApp) handler() http.Handler {
	mux := http.NewServeMux()

	staticSub, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		log.Fatalf("embed static fs: %v", err)
	}
	mux.Handle("/", http.FileServer(http.FS(staticSub)))

	// Auth endpoints (public).
	mux.HandleFunc("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		user, ok := a.authMgr.AuthenticatedUser(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"auth_enabled":  a.authMgr.Enabled(),
			"authenticated": ok,
			"username":      user,
		})
	})

	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "잘못된 요청입니다."})
			return
		}
		code, msg := a.authMgr.Login(w, r, strings.TrimSpace(req.Username), req.Password)
		if code != http.StatusOK {
			writeJSON(w, code, map[string]any{"ok": false, "error": msg})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		a.authMgr.Logout(w, r)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// Protected API endpoints.
	mux.HandleFunc("/api/status", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		selected, ok := a.resolveCamera(r.URL.Query().Get("camera"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}

		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)

		camStatuses := make([]map[string]any, 0, len(a.cameras))
		var totalBytes int64
		var totalClips int
		var selectedRec recorder.Status
		var selectedDet detect.Status
		var selectedViewers map[string]int

		for _, u := range a.cameras {
			rs := u.rec.Status(u.recEnabled)
			ds := u.det.Status()
			lv := map[string]int{
				"sub":  u.subHub.ViewerCount(),
				"main": u.mainHub.ViewerCount(),
			}
			totalBytes += rs.TotalBytes
			totalClips += rs.ClipCount

			if u.cfg.ID == selected.cfg.ID {
				selectedRec = rs
				selectedDet = ds
				selectedViewers = lv
			}

			camStatuses = append(camStatuses, map[string]any{
				"id":           u.cfg.ID,
				"name":         u.cfg.Name,
				"host":         u.cfg.Host,
				"ptz_enabled":  u.ptzEnabled,
				"live_audio":   u.liveAudio,
				"recorder":     rs,
				"detector":     ds,
				"live_viewers": lv,
			})
		}

		writeJSON(w, http.StatusOK, map[string]any{
			// Global fields
			"default_camera_id": a.cameras[0].cfg.ID,
			"camera_count":      len(a.cameras),
			"default_quality":   a.cfg.LiveView.DefaultQuality,
			"live_audio":        selected.liveAudio,
			"retention_days":    a.cfg.Record.RetentionDays,
			"segment_seconds":   a.cfg.Record.SegmentSeconds,
			"discord_enabled":   a.discord.Enabled(),
			"away_mode":         a.discord.IsAway(),
			"event_away_only":   a.isEventAwayOnly(),
			"presence":          a.pres.Status(),
			"total_bytes":       totalBytes,
			"total_clips":       totalClips,
			"cameras":           camStatuses,
			// Backwards-compatible top-level aliases for selected/default camera
			"camera_id":       selected.cfg.ID,
			"camera_name":     selected.cfg.Name,
			"recorder":        selectedRec,
			"detector":        selectedDet,
			"live_viewers":    selectedViewers,
			"go_mem_alloc_mb": float64(ms.Alloc) / (1024 * 1024),
			"go_mem_sys_mb":   float64(ms.Sys) / (1024 * 1024),
			"goroutines":      runtime.NumGoroutine(),
		})
	}))

	// Switch recording mode at runtime ("continuous" or "event") and persist to state.json.
	mux.HandleFunc("/api/recorder/mode", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			CameraID string `json:"camera_id"`
			Mode     string `json:"mode"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode != "continuous" && mode != "event" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("invalid mode %q (expected continuous or event)", mode)})
			return
		}

		targetID := strings.TrimSpace(req.CameraID)
		if targetID == "" {
			targetID = strings.TrimSpace(r.URL.Query().Get("camera"))
		}

		if strings.EqualFold(targetID, "all") {
			ids := make([]string, 0, len(a.cameras))
			for _, u := range a.cameras {
				if err := u.rec.SetMode(mode); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				ids = append(ids, u.cfg.ID)
			}
			if err := a.store.SetAllRecordModes(ids, mode); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": fmt.Sprintf("failed to persist state: %v", err)})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": "all", "mode": mode})
			return
		}

		cam, ok := a.resolveCamera(targetID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}
		if err := cam.rec.SetMode(mode); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := a.store.SetRecordMode(cam.cfg.ID, mode); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": fmt.Sprintf("failed to persist state: %v", err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID, "mode": cam.rec.Mode()})
	}))

	// Toggle whether event/motion recording is paused while at home (away_mode == false).
	mux.HandleFunc("/api/recorder/away-only", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event_away_only": a.isEventAwayOnly()})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			EventAwayOnly bool `json:"event_away_only"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := a.setEventAwayOnly(req.EventAwayOnly); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": fmt.Sprintf("failed to persist state: %v", err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event_away_only": a.isEventAwayOnly()})
	}))

	// Send a test Discord webhook notification.
	mux.HandleFunc("/api/notify/test", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			CameraID string `json:"camera_id"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
		}
		camID := strings.TrimSpace(req.CameraID)
		if camID == "" {
			camID = strings.TrimSpace(r.URL.Query().Get("camera"))
		}
		cam, ok := a.resolveCamera(camID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}
		if err := a.discord.SendTest(r.Context(), cam.cfg.Name, cam.cfg.GetSubRTSPURL()); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID})
	}))

	// Toggle Away Mode (authenticated via web session OR optional away_token for phone shortcuts/routines).
	mux.HandleFunc("/api/notify/away", func(w http.ResponseWriter, r *http.Request) {
		_, authed := a.authMgr.AuthenticatedUser(r)
		if !authed && a.cfg.Notify.AwayToken != "" {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if tok == "" {
				tok = r.Header.Get("X-Away-Token")
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(a.cfg.Notify.AwayToken)) == 1 {
				authed = true
			}
		}
		if !authed {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "away": a.discord.IsAway()})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Away bool `json:"away"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		a.setAway(req.Away)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "away": a.discord.IsAway()})
	})

	// Live fMP4 stream over HTTP chunked transfer (MSE in browser).
	mux.HandleFunc("/api/live/stream", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		cam, ok := a.resolveCamera(r.URL.Query().Get("camera"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}

		hub := cam.subHub
		if r.URL.Query().Get("quality") == "main" {
			hub = cam.mainHub
		}

		initSeg, codec, ch, unsub, err := hub.Subscribe(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer unsub()

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Video-Codec", codec)
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		if _, err := w.Write(initSeg); err != nil {
			return
		}
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case frag, open := <-ch:
				if !open {
					return
				}
				if _, err := w.Write(frag); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}))

	// PTZ controls.
	mux.HandleFunc("/api/ptz/move", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			CameraID   string  `json:"camera_id"`
			X          float64 `json:"x"`
			Y          float64 `json:"y"`
			Zoom       float64 `json:"zoom"`
			DurationMS int     `json:"duration_ms"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		cam, ok := a.resolvePTZCamera(w, r, req.CameraID)
		if !ok {
			return
		}

		var err error
		if req.DurationMS > 0 {
			err = cam.ptz.StepMove(r.Context(), req.X, req.Y, req.Zoom, time.Duration(req.DurationMS)*time.Millisecond)
		} else {
			err = cam.ptz.ContinuousMove(r.Context(), req.X, req.Y, req.Zoom)
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID})
	}))

	mux.HandleFunc("/api/ptz/stop", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			CameraID string `json:"camera_id"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
		}
		cam, ok := a.resolvePTZCamera(w, r, req.CameraID)
		if !ok {
			return
		}
		if err := cam.ptz.Stop(r.Context()); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID})
	}))

	mux.HandleFunc("/api/ptz/presets", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		cam, ok := a.resolvePTZCamera(w, r, "")
		if !ok {
			return
		}
		presets, err := cam.ptz.GetPresets(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID, "presets": presets})
	}))

	mux.HandleFunc("/api/ptz/preset/goto", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			CameraID string `json:"camera_id"`
			Token    string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Token == "" {
			http.Error(w, "invalid token", http.StatusBadRequest)
			return
		}
		cam, ok := a.resolvePTZCamera(w, r, req.CameraID)
		if !ok {
			return
		}
		if err := cam.ptz.GotoPreset(r.Context(), req.Token); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "camera_id": cam.cfg.ID})
	}))

	// Recordings list, playback/download, and delete.
	mux.HandleFunc("/api/recordings", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		cam, ok := a.resolveCamera(r.URL.Query().Get("camera"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}
		date := r.URL.Query().Get("date")
		clips, err := cam.rec.ListClips(date)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"camera_id": cam.cfg.ID, "clips": clips})
	}))

	mux.HandleFunc("/api/recordings/file/", a.authMgr.Require(func(w http.ResponseWriter, r *http.Request) {
		cam, ok := a.resolveCamera(r.URL.Query().Get("camera"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/api/recordings/file/")
		if rel == "" {
			http.Error(w, "missing path", http.StatusBadRequest)
			return
		}

		switch r.Method {
		case http.MethodGet, http.MethodHead:
			fullPath, err := cam.rec.ResolveClipPath(rel)
			if err != nil {
				http.Error(w, "invalid path", http.StatusBadRequest)
				return
			}
			if r.URL.Query().Get("download") == "1" {
				w.Header().Set("Content-Disposition", "attachment")
			}
			http.ServeFile(w, r, fullPath)
		case http.MethodDelete:
			if err := cam.rec.DeleteClip(rel); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))

	return auth.SecurityHeaders(mux)
}

func (a *nvrApp) resolvePTZCamera(w http.ResponseWriter, r *http.Request, bodyCamID string) (*cameraUnit, bool) {
	id := strings.TrimSpace(bodyCamID)
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("camera"))
	}
	cam, ok := a.resolveCamera(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "camera not found"})
		return nil, false
	}
	if !cam.ptzEnabled {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "PTZ is disabled for this camera"})
		return nil, false
	}
	return cam, true
}

func main() {
	cfgPath := flag.String("config", envOrDefault("NVR_CONFIG", "/config/config.json"), "path to config.json")
	hashPass := flag.String("hash-password", "", "generate a PBKDF2 password hash for config.json and exit")
	flag.Parse()

	if *hashPass != "" {
		hashed, err := auth.HashPassword(*hashPass)
		if err != nil {
			log.Fatalf("hash password: %v", err)
		}
		fmt.Println(hashed)
		return
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stateFile := filepath.Join(filepath.Dir(*cfgPath), "state.json")
	store := state.NewStore(stateFile)

	app, err := newNVRApp(ctx, cfg, store, true)
	if err != nil {
		log.Fatalf("init failed: %v", err)
	}

	srv := &http.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           app.handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	camSummary := make([]string, 0, len(app.cameras))
	for _, u := range app.cameras {
		camSummary = append(camSummary, fmt.Sprintf("%s(id=%s,mode=%s)", u.cfg.Name, u.cfg.ID, u.rec.Mode()))
	}

	go func() {
		log.Printf("[go-nvr] listening on %s (cameras=%d [%s], auth=%v, state=%s)",
			cfg.Server.ListenAddr, len(app.cameras), strings.Join(camSummary, ", "), app.authMgr.Enabled(), stateFile)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[go-nvr] shutting down...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func envOrDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
