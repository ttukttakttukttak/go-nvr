package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"go-nvr/internal/state"
)

type DiscordOptions struct {
	WebhookURL      string
	AwayMode        bool
	StateStore      *state.Store
	PersonOnly      bool
	IncludeSnapshot bool
	CooldownSec     int
}

type camNotifyState struct {
	lastSentAt   time.Time
	lastSentKind string
	sending      bool
}

type DiscordNotifier struct {
	opts       DiscordOptions
	httpClient *http.Client

	mu     sync.Mutex
	away   bool
	perCam map[string]*camNotifyState
}

func NewDiscord(opts DiscordOptions) *DiscordNotifier {
	if opts.CooldownSec < 5 {
		opts.CooldownSec = 30
	}
	away := opts.AwayMode
	if opts.StateStore != nil {
		away = opts.StateStore.AwayMode(opts.AwayMode)
	}
	return &DiscordNotifier{
		opts:   opts,
		away:   away,
		perCam: make(map[string]*camNotifyState),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (d *DiscordNotifier) Enabled() bool {
	return strings.TrimSpace(d.opts.WebhookURL) != ""
}

func (d *DiscordNotifier) IsAway() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.away
}

func (d *DiscordNotifier) SetAway(away bool) {
	d.mu.Lock()
	d.away = away
	d.mu.Unlock()
	if d.opts.StateStore != nil {
		_ = d.opts.StateStore.SetAwayMode(away)
	}
	log.Printf("[notify:discord] away_mode -> %v", away)
}

// Notify asynchronously sends a Discord webhook alert (with optional snapshot) only when away mode is ON.
// Cooldown and in-flight state are tracked independently per cameraID.
func (d *DiscordNotifier) Notify(cameraID, cameraName, snapshotRTSPURL, kind string) {
	if !d.Enabled() {
		return
	}
	if d.opts.PersonOnly && kind != "person" {
		return
	}
	if cameraID == "" {
		cameraID = "default"
	}

	now := time.Now()
	cooldown := time.Duration(d.opts.CooldownSec) * time.Second

	d.mu.Lock()
	if !d.away {
		d.mu.Unlock()
		return
	}
	cs, ok := d.perCam[cameraID]
	if !ok {
		cs = &camNotifyState{}
		d.perCam[cameraID] = cs
	}
	if cs.sending {
		d.mu.Unlock()
		return
	}
	withinCooldown := !cs.lastSentAt.IsZero() && now.Sub(cs.lastSentAt) < cooldown
	// Allow a "person" alert to bypass cooldown if the previous alert was only "motion".
	if withinCooldown && !(kind == "person" && cs.lastSentKind != "person") {
		d.mu.Unlock()
		return
	}
	cs.sending = true
	cs.lastSentAt = now
	cs.lastSentKind = kind
	d.mu.Unlock()

	go func() {
		defer func() {
			d.mu.Lock()
			if c, ok := d.perCam[cameraID]; ok {
				c.sending = false
			}
			d.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := d.send(ctx, cameraName, snapshotRTSPURL, kind, false); err != nil {
			log.Printf("[notify:discord:%s] send failed: %v", cameraID, err)
		} else {
			log.Printf("[notify:discord:%s] sent %s alert", cameraID, kind)
		}
	}()
}

// SendTest sends an immediate test notification (bypasses cooldown and away mode).
func (d *DiscordNotifier) SendTest(ctx context.Context, cameraName, snapshotRTSPURL string) error {
	if !d.Enabled() {
		return fmt.Errorf("discord_webhook_url is not configured in config.json")
	}
	return d.send(ctx, cameraName, snapshotRTSPURL, "test", true)
}

func (d *DiscordNotifier) send(ctx context.Context, cameraName, snapshotRTSPURL, kind string, isTest bool) error {
	if strings.TrimSpace(cameraName) == "" {
		cameraName = "CCTV"
	}

	var snap []byte
	if d.opts.IncludeSnapshot && snapshotRTSPURL != "" {
		if img, err := captureSnapshot(ctx, snapshotRTSPURL); err == nil && len(img) > 0 {
			snap = img
		} else if err != nil {
			log.Printf("[notify:discord] snapshot capture skipped (%s): %v", cameraName, err)
		}
	}

	title := fmt.Sprintf("🟠 움직임 감지 — %s", cameraName)
	color := 0xF59E0B
	desc := "카메라에서 움직임이 감지되었습니다."
	if kind == "person" {
		title = fmt.Sprintf("🚶 사람 감지 — %s", cameraName)
		color = 0xEF4444
		desc = "카메라에서 사람이 감지되었습니다."
	} else if isTest {
		title = fmt.Sprintf("✅ 알림 테스트 — %s", cameraName)
		color = 0x22C55E
		desc = "Go-NVR 디스코드 웹훅 연동이 정상적으로 작동합니다."
	}

	now := time.Now()
	embed := map[string]any{
		"title":       title,
		"description": desc,
		"color":       color,
		"timestamp":   now.UTC().Format(time.RFC3339),
		"fields": []map[string]any{
			{
				"name":   "감지 시각",
				"value":  now.Format("2006-01-02 15:04:05"),
				"inline": true,
			},
			{
				"name":   "카메라",
				"value":  cameraName,
				"inline": true,
			},
		},
	}
	if len(snap) > 0 {
		embed["image"] = map[string]string{"url": "attachment://snapshot.jpg"}
	}

	payload := map[string]any{
		"username": "Go-NVR CCTV",
		"embeds":   []any{embed},
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	var req *http.Request
	if len(snap) > 0 {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)

		if err := mw.WriteField("payload_json", string(payloadBytes)); err != nil {
			return err
		}
		fw, err := mw.CreateFormFile("files[0]", "snapshot.jpg")
		if err != nil {
			return err
		}
		if _, err := fw.Write(snap); err != nil {
			return err
		}
		if err := mw.Close(); err != nil {
			return err
		}

		req, err = http.NewRequestWithContext(ctx, http.MethodPost, d.opts.WebhookURL, &body)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, d.opts.WebhookURL, bytes.NewReader(payloadBytes))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("discord HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func captureSnapshot(ctx context.Context, rtspURL string) ([]byte, error) {
	snapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-rtsp_transport", "tcp",
		"-timeout", "4000000",
		"-i", rtspURL,
		"-frames:v", "1",
		"-q:v", "5",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	}
	cmd := exec.CommandContext(snapCtx, "ffmpeg", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return out, nil
}
