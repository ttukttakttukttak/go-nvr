package detect

import (
	"context"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"

	"go-nvr/internal/onvif"
)

type Options struct {
	CameraID    string
	SubRTSPURL  string
	ONVIFClient *onvif.Client
	ONVIFEvents bool
	PixelMotion bool
	PersonOnly  bool
	Sensitivity float64 // fraction of pixels changed (e.g. 0.03 = 3%)
}

type Status struct {
	ONVIFConnected bool      `json:"onvif_connected"`
	PixelRunning   bool      `json:"pixel_running"`
	PersonOnly     bool      `json:"person_only"`
	Active         bool      `json:"active"`
	ActiveKind     string    `json:"active_kind,omitempty"` // "person" or "motion"
	LastEventAt    time.Time `json:"last_event_at,omitempty"`
	LastKind       string    `json:"last_kind,omitempty"`
}

type Detector struct {
	opts      Options
	onTrigger func(kind string)

	mu             sync.RWMutex
	onvifConnected bool
	pixelRunning   bool
	activeKind     string
	activeUntil    time.Time
	lastEventAt    time.Time
	lastKind       string
}

func New(opts Options, onTrigger func(kind string)) *Detector {
	if opts.Sensitivity <= 0 || opts.Sensitivity > 0.5 {
		opts.Sensitivity = 0.03
	}
	return &Detector{
		opts:      opts,
		onTrigger: onTrigger,
	}
}

func (d *Detector) Start(ctx context.Context) {
	if d.opts.ONVIFEvents && d.opts.ONVIFClient != nil {
		go d.opts.ONVIFClient.WatchEvents(
			ctx,
			func(connected bool) {
				d.mu.Lock()
				d.onvifConnected = connected
				d.mu.Unlock()
			},
			func(ev onvif.EventNotification) {
				if !ev.Active {
					return
				}
				if d.opts.PersonOnly && ev.Kind != "person" {
					return
				}
				d.trigger(ev.Kind)
			},
		)
	}

	if d.opts.PixelMotion && !d.opts.PersonOnly && d.opts.SubRTSPURL != "" {
		go d.pixelMotionLoop(ctx)
	}
}

func (d *Detector) trigger(kind string) {
	now := time.Now()
	d.mu.Lock()
	// Prioritize "person" over "motion" while active.
	if kind == "person" || now.After(d.activeUntil) || d.activeKind == "" {
		d.activeKind = kind
	}
	d.activeUntil = now.Add(6 * time.Second)
	d.lastEventAt = now
	d.lastKind = kind
	d.mu.Unlock()

	if d.onTrigger != nil {
		d.onTrigger(kind)
	}
}

func (d *Detector) Status() Status {
	d.mu.RLock()
	defer d.mu.RUnlock()
	active := time.Now().Before(d.activeUntil)
	ak := ""
	if active {
		ak = d.activeKind
	}
	return Status{
		ONVIFConnected: d.onvifConnected,
		PixelRunning:   d.pixelRunning,
		PersonOnly:     d.opts.PersonOnly,
		Active:         active,
		ActiveKind:     ak,
		LastEventAt:    d.lastEventAt,
		LastKind:       d.lastKind,
	}
}

func (d *Detector) logTag() string {
	if d.opts.CameraID != "" {
		return "[detect:pixel:" + d.opts.CameraID + "]"
	}
	return "[detect:pixel]"
}

// pixelMotionLoop decodes sub-stream at 2fps 160x90 grayscale (~14KB/frame) and compares consecutive frames.
func (d *Detector) pixelMotionLoop(ctx context.Context) {
	const (
		width        = 160
		height       = 90
		frameSize    = width * height
		pixelDiffMin = 26 // brightness delta out of 255
	)

	for ctx.Err() == nil {
		args := []string{
			"-hide_banner",
			"-loglevel", "error",
			"-rtsp_transport", "tcp",
			"-timeout", "10000000",
			"-i", d.opts.SubRTSPURL,
			"-an",
			"-vf", "fps=2,scale=160:90,format=gray",
			"-f", "rawvideo",
			"pipe:1",
		}

		cmd := exec.CommandContext(ctx, "ffmpeg", args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		if err := cmd.Start(); err != nil {
			log.Printf("%s start error: %v", d.logTag(), err)
			time.Sleep(5 * time.Second)
			continue
		}

		d.mu.Lock()
		d.pixelRunning = true
		d.mu.Unlock()
		log.Printf("%s ultra-lightweight motion detector started (2fps 160x90 gray)", d.logTag())

		prev := make([]byte, frameSize)
		curr := make([]byte, frameSize)
		hasPrev := false
		minChanged := int(float64(frameSize) * d.opts.Sensitivity)

		for {
			if _, err := io.ReadFull(stdout, curr); err != nil {
				break
			}
			if hasPrev {
				changed := 0
				for i := 0; i < frameSize; i++ {
					diff := int(curr[i]) - int(prev[i])
					if diff < 0 {
						diff = -diff
					}
					if diff >= pixelDiffMin {
						changed++
					}
				}
				if changed >= minChanged {
					d.trigger("motion")
				}
			}
			copy(prev, curr)
			hasPrev = true
		}

		_ = cmd.Wait()
		d.mu.Lock()
		d.pixelRunning = false
		d.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
