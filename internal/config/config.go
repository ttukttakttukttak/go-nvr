package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Server   ServerConfig   `json:"server"`
	Auth     AuthConfig     `json:"auth"`
	Camera   *CameraConfig  `json:"camera,omitempty"`
	Cameras  []CameraConfig `json:"cameras,omitempty"`
	Record   RecordConfig   `json:"record"`
	Detect   DetectConfig   `json:"detect"`
	Notify   NotifyConfig   `json:"notify"`
	Presence PresenceConfig `json:"presence"`
	LiveView LiveViewConfig `json:"live_view"`
}

type ServerConfig struct {
	ListenAddr string `json:"listen_addr"`
}

type AuthConfig struct {
	Enabled      bool   `json:"enabled"`
	Username     string `json:"username"`
	Password     string `json:"password"` // plaintext or "pbkdf2$<iter>$<salt>$<hash>"
	SessionHours int    `json:"session_hours"`
	CookieSecure bool   `json:"cookie_secure"`
}

type CameraConfig struct {
	ID            string  `json:"id,omitempty"`
	Name          string  `json:"name"`
	Enabled       *bool   `json:"enabled,omitempty"`
	Host          string  `json:"host"`
	RTSPPort      int     `json:"rtsp_port"`
	ONVIFPort     int     `json:"onvif_port"`
	User          string  `json:"user"`
	Password      string  `json:"password"`
	MainPath      string  `json:"main_path"`
	SubPath       string  `json:"sub_path"`
	MainRTSPURL   string  `json:"main_rtsp_url,omitempty"`
	SubRTSPURL    string  `json:"sub_rtsp_url,omitempty"`
	ProfileToken  string  `json:"profile_token,omitempty"`
	PTZEnabled    *bool   `json:"ptz_enabled,omitempty"`
	PTZInvertX    bool    `json:"ptz_invert_x,omitempty"`
	PTZInvertY    bool    `json:"ptz_invert_y,omitempty"`
	RecordEnabled *bool   `json:"record_enabled,omitempty"`
	RecordMode    string  `json:"record_mode,omitempty"`
	RecordDir     string  `json:"record_dir,omitempty"`
	AudioMode     string  `json:"audio_mode,omitempty"`
	ONVIFEvents   *bool   `json:"onvif_events,omitempty"`
	PixelMotion   *bool   `json:"pixel_motion,omitempty"`
	PersonOnly    *bool   `json:"person_only,omitempty"`
	Sensitivity   float64 `json:"sensitivity,omitempty"`
	PostRecordSec int     `json:"post_record_sec,omitempty"`
	LiveAudio     *bool   `json:"live_audio,omitempty"`
}

type RecordConfig struct {
	Enabled        bool   `json:"enabled"`
	Mode           string `json:"mode"`            // "continuous" or "event"
	EventAwayOnly  bool   `json:"event_away_only"` // Only record motion/person events when away mode is ON
	Dir            string `json:"dir"`
	SegmentSeconds int    `json:"segment_seconds"`
	RetentionDays  int    `json:"retention_days"`
	AudioMode      string `json:"audio_mode"` // "aac", "copy", "none"
}

type DetectConfig struct {
	ONVIFEvents   bool    `json:"onvif_events"`    // Tapo camera built-in AI motion & person detection (0% NAS CPU)
	PixelMotion   bool    `json:"pixel_motion"`    // Ultra-lightweight 2fps 160x90 sub-stream motion diff (<0.5% CPU)
	PersonOnly    bool    `json:"person_only"`     // Only trigger recording on ONVIF person detection
	Sensitivity   float64 `json:"sensitivity"`     // Changed pixel ratio (0.01 ~ 0.20, default 0.03)
	PostRecordSec int     `json:"post_record_sec"` // Seconds to keep recording after last detection
}

type NotifyConfig struct {
	DiscordWebhookURL string `json:"discord_webhook_url"`
	AwayMode          bool   `json:"away_mode"`
	AwayToken         string `json:"away_token,omitempty"`
	PersonOnly        bool   `json:"person_only"`
	IncludeSnapshot   bool   `json:"include_snapshot"`
	CooldownSec       int    `json:"cooldown_sec"`
}

type PresenceConfig struct {
	Enabled          bool     `json:"enabled"`
	Phones           []string `json:"phones"`
	CheckIntervalSec int      `json:"check_interval_sec"`
	AwayAfterSec     int      `json:"away_after_sec"`
}

type LiveViewConfig struct {
	DefaultQuality string `json:"default_quality"` // "sub" or "main"
	IdleStopSec    int    `json:"idle_stop_sec"`
	AudioEnabled   bool   `json:"audio_enabled"`
}

func defaultCamera() CameraConfig {
	return CameraConfig{
		Name:      "tapo_cam",
		Host:      "192.168.1.100",
		RTSPPort:  554,
		ONVIFPort: 2020,
		User:      "cam_user",
		Password:  "",
		MainPath:  "/stream1",
		SubPath:   "/stream2",
	}
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			ListenAddr: ":5000",
		},
		Auth: AuthConfig{
			Enabled:      true,
			Username:     "admin",
			Password:     "",
			SessionHours: 24,
			CookieSecure: false,
		},
		Camera:  nil,
		Cameras: nil,
		Record: RecordConfig{
			Enabled:        true,
			Mode:           "continuous",
			Dir:            "/recordings",
			SegmentSeconds: 600,
			RetentionDays:  3,
			AudioMode:      "aac",
		},
		Detect: DetectConfig{
			ONVIFEvents:   true,
			PixelMotion:   true,
			PersonOnly:    false,
			Sensitivity:   0.03,
			PostRecordSec: 20,
		},
		Notify: NotifyConfig{
			DiscordWebhookURL: "",
			AwayMode:          false,
			AwayToken:         "",
			PersonOnly:        false,
			IncludeSnapshot:   true,
			CooldownSec:       30,
		},
		Presence: PresenceConfig{
			Enabled:          false,
			Phones:           []string{},
			CheckIntervalSec: 30,
			AwayAfterSec:     180,
		},
		LiveView: LiveViewConfig{
			DefaultQuality: "sub",
			IdleStopSec:    5,
			AudioEnabled:   true,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				return nil, fmt.Errorf("read config %s: %w", path, err)
			}
		} else {
			if err := json.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("parse config %s: %w", path, err)
			}
		}
	}

	if len(cfg.Cameras) == 0 {
		if cfg.Camera != nil {
			cfg.Cameras = []CameraConfig{*cfg.Camera}
		} else {
			cfg.Cameras = []CameraConfig{defaultCamera()}
		}
	}

	applyEnvOverrides(cfg)
	applyDefaults(cfg)
	return cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if len(cfg.Cameras) == 0 {
		cfg.Cameras = []CameraConfig{defaultCamera()}
	}
	primary := &cfg.Cameras[0]

	if v := os.Getenv("NVR_LISTEN_ADDR"); v != "" {
		cfg.Server.ListenAddr = v
	}
	if v := os.Getenv("AUTH_ENABLED"); v != "" {
		cfg.Auth.Enabled = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("AUTH_USERNAME"); v != "" {
		cfg.Auth.Username = v
	}
	if v := os.Getenv("AUTH_PASSWORD"); v != "" {
		cfg.Auth.Password = v
	}
	if v := os.Getenv("AUTH_SESSION_HOURS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Auth.SessionHours = n
		}
	}
	if v := os.Getenv("AUTH_COOKIE_SECURE"); v != "" {
		cfg.Auth.CookieSecure = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("CAM_NAME"); v != "" {
		primary.Name = v
	}
	if v := os.Getenv("CAM_HOST"); v != "" {
		primary.Host = v
	}
	if v := os.Getenv("CAM_RTSP_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			primary.RTSPPort = n
		}
	}
	if v := os.Getenv("CAM_ONVIF_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			primary.ONVIFPort = n
		}
	}
	if v := os.Getenv("CAM_USER"); v != "" {
		primary.User = v
	}
	if v := os.Getenv("CAM_PASSWORD"); v != "" {
		primary.Password = v
	}
	if v := os.Getenv("CAM_MAIN_PATH"); v != "" {
		primary.MainPath = v
	}
	if v := os.Getenv("CAM_SUB_PATH"); v != "" {
		primary.SubPath = v
	}
	if v := os.Getenv("CAM_MAIN_RTSP_URL"); v != "" {
		primary.MainRTSPURL = v
	}
	if v := os.Getenv("CAM_SUB_RTSP_URL"); v != "" {
		primary.SubRTSPURL = v
	}
	if v := os.Getenv("RECORD_DIR"); v != "" {
		cfg.Record.Dir = v
	}
	if v := os.Getenv("RECORD_ENABLED"); v != "" {
		cfg.Record.Enabled = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("RECORD_MODE"); v != "" {
		cfg.Record.Mode = strings.ToLower(v)
	}
	if v := os.Getenv("RECORD_EVENT_AWAY_ONLY"); v != "" {
		cfg.Record.EventAwayOnly = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("RECORD_RETENTION_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.Record.RetentionDays = n
		}
	}
	if v := os.Getenv("RECORD_SEGMENT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 10 {
			cfg.Record.SegmentSeconds = n
		}
	}
	if v := os.Getenv("RECORD_AUDIO_MODE"); v != "" {
		cfg.Record.AudioMode = strings.ToLower(v)
	}
	if v := os.Getenv("DETECT_PERSON_ONLY"); v != "" {
		cfg.Detect.PersonOnly = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("DISCORD_WEBHOOK_URL"); v != "" {
		cfg.Notify.DiscordWebhookURL = v
	}
	if v := os.Getenv("DISCORD_PERSON_ONLY"); v != "" {
		cfg.Notify.PersonOnly = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("DISCORD_COOLDOWN_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 5 {
			cfg.Notify.CooldownSec = n
		}
	}
	if v := os.Getenv("LIVE_AUDIO_ENABLED"); v != "" {
		cfg.LiveView.AudioEnabled = strings.EqualFold(v, "true") || v == "1"
	}
}

func applyDefaults(cfg *Config) {
	if cfg.Server.ListenAddr == "" {
		cfg.Server.ListenAddr = ":5000"
	}
	if cfg.Auth.Username == "" {
		cfg.Auth.Username = "admin"
	}
	if cfg.Auth.SessionHours <= 0 {
		cfg.Auth.SessionHours = 24
	}
	if cfg.Record.Mode != "event" {
		cfg.Record.Mode = "continuous"
	}
	if cfg.Record.Dir == "" {
		cfg.Record.Dir = "/recordings"
	}
	if cfg.Record.SegmentSeconds < 10 {
		cfg.Record.SegmentSeconds = 600
	}
	if cfg.Record.AudioMode == "" {
		cfg.Record.AudioMode = "aac"
	}
	if cfg.Detect.Sensitivity <= 0 || cfg.Detect.Sensitivity > 0.5 {
		cfg.Detect.Sensitivity = 0.03
	}
	if cfg.Detect.PostRecordSec < 5 {
		cfg.Detect.PostRecordSec = 20
	}
	if cfg.Notify.CooldownSec < 5 {
		cfg.Notify.CooldownSec = 30
	}
	if cfg.LiveView.DefaultQuality != "main" {
		cfg.LiveView.DefaultQuality = "sub"
	}
	if cfg.LiveView.IdleStopSec <= 0 {
		cfg.LiveView.IdleStopSec = 5
	}

	if len(cfg.Cameras) == 0 {
		if cfg.Camera != nil {
			cfg.Cameras = []CameraConfig{*cfg.Camera}
		} else {
			cfg.Cameras = []CameraConfig{defaultCamera()}
		}
	}

	usedIDs := make(map[string]bool, len(cfg.Cameras))
	for i := range cfg.Cameras {
		cam := &cfg.Cameras[i]
		if strings.TrimSpace(cam.Name) == "" {
			cam.Name = fmt.Sprintf("cam%d", i+1)
		}
		cam.ID = sanitizeCameraID(cam.ID, cam.Name, i+1, usedIDs)
		if cam.RTSPPort == 0 {
			cam.RTSPPort = 554
		}
		if cam.ONVIFPort == 0 {
			cam.ONVIFPort = 2020
		}
		if cam.MainPath == "" {
			cam.MainPath = "/stream1"
		}
		if cam.SubPath == "" {
			cam.SubPath = "/stream2"
		}
		rm := strings.ToLower(strings.TrimSpace(cam.RecordMode))
		if rm == "continuous" || rm == "event" {
			cam.RecordMode = rm
		} else {
			cam.RecordMode = ""
		}
		if cam.AudioMode != "" {
			cam.AudioMode = strings.ToLower(strings.TrimSpace(cam.AudioMode))
		}
	}
	cfg.Camera = &cfg.Cameras[0]
}

func sanitizeCameraID(rawID, name string, index int, used map[string]bool) string {
	src := strings.TrimSpace(rawID)
	if src == "" {
		src = strings.TrimSpace(name)
	}
	base := slugifyCameraID(src)
	if base == "" || base == "_legacy" || base == "all" {
		base = fmt.Sprintf("cam%d", index)
	}
	id := base
	for n := 2; used[id]; n++ {
		id = fmt.Sprintf("%s_%d", base, n)
	}
	used[id] = true
	return id
}

func slugifyCameraID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	prevSep := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevSep = false
		case r == '-' || r == '_':
			if !prevSep && b.Len() > 0 {
				b.WriteRune(r)
				prevSep = true
			}
		case r == ' ' || r == '.' || r == '/' || r == '\\':
			if !prevSep && b.Len() > 0 {
				b.WriteByte('_')
				prevSep = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func (cfg *Config) ActiveCameras() []CameraConfig {
	out := make([]CameraConfig, 0, len(cfg.Cameras))
	for _, c := range cfg.Cameras {
		if c.IsEnabled() {
			out = append(out, c)
		}
	}
	return out
}

func (c *CameraConfig) IsEnabled() bool {
	if c.Enabled != nil {
		return *c.Enabled
	}
	return true
}

func (c *CameraConfig) IsPTZEnabled() bool {
	if c.PTZEnabled != nil {
		return *c.PTZEnabled
	}
	return true
}

func (c *CameraConfig) EffectiveRecordEnabled(global RecordConfig) bool {
	if c.RecordEnabled != nil {
		return *c.RecordEnabled
	}
	return global.Enabled
}

func (c *CameraConfig) EffectiveRecordMode(global RecordConfig) string {
	if c.RecordMode == "continuous" || c.RecordMode == "event" {
		return c.RecordMode
	}
	if global.Mode == "event" {
		return "event"
	}
	return "continuous"
}

func (c *CameraConfig) EffectiveAudioMode(global RecordConfig) string {
	if c.AudioMode != "" {
		return c.AudioMode
	}
	return global.AudioMode
}

func (c *CameraConfig) EffectiveONVIFEvents(global DetectConfig) bool {
	if c.ONVIFEvents != nil {
		return *c.ONVIFEvents
	}
	return global.ONVIFEvents
}

func (c *CameraConfig) EffectivePixelMotion(global DetectConfig) bool {
	if c.PixelMotion != nil {
		return *c.PixelMotion
	}
	return global.PixelMotion
}

func (c *CameraConfig) EffectivePersonOnly(global DetectConfig) bool {
	if c.PersonOnly != nil {
		return *c.PersonOnly
	}
	return global.PersonOnly
}

func (c *CameraConfig) EffectiveSensitivity(global DetectConfig) float64 {
	if c.Sensitivity > 0 && c.Sensitivity <= 0.5 {
		return c.Sensitivity
	}
	return global.Sensitivity
}

func (c *CameraConfig) EffectivePostRecordSec(global DetectConfig) int {
	if c.PostRecordSec >= 5 {
		return c.PostRecordSec
	}
	return global.PostRecordSec
}

func (c *CameraConfig) EffectiveLiveAudio(global LiveViewConfig) bool {
	if c.LiveAudio != nil {
		return *c.LiveAudio
	}
	return global.AudioEnabled
}

func (c *CameraConfig) buildRTSPURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := &url.URL{
		Scheme: "rtsp",
		Host:   fmt.Sprintf("%s:%d", c.Host, c.RTSPPort),
		Path:   path,
	}
	if c.User != "" {
		u.User = url.UserPassword(c.User, c.Password)
	}
	return u.String()
}

func (c *CameraConfig) GetMainRTSPURL() string {
	if c.MainRTSPURL != "" {
		return c.MainRTSPURL
	}
	return c.buildRTSPURL(c.MainPath)
}

func (c *CameraConfig) GetSubRTSPURL() string {
	if c.SubRTSPURL != "" {
		return c.SubRTSPURL
	}
	return c.buildRTSPURL(c.SubPath)
}

func (c *CameraConfig) ONVIFEndpoint() string {
	return fmt.Sprintf("http://%s:%d/onvif/service", c.Host, c.ONVIFPort)
}
