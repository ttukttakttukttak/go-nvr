package recorder

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Options struct {
	CameraID       string
	CameraName     string
	RTSPURL        string
	Dir            string
	LegacyDir      string // Optional legacy root containing YYYY-MM-DD/*.mp4 clips (read/delete/cleanup only)
	Mode           string // "continuous" or "event"
	SegmentSeconds int
	RetentionDays  int
	AudioMode      string // "aac", "copy", "none"
	PostRecordSec  int
}

type Status struct {
	CameraID     string    `json:"camera_id,omitempty"`
	Enabled      bool      `json:"enabled"`
	Mode         string    `json:"mode"`
	Running      bool      `json:"running"`
	RestartCount int       `json:"restart_count"`
	LastError    string    `json:"last_error,omitempty"`
	StartedAt    time.Time `json:"started_at,omitempty"`
	ClipCount    int       `json:"clip_count"`
	TotalBytes   int64     `json:"total_bytes"`
}

type Clip struct {
	CameraID    string    `json:"camera_id,omitempty"`
	Date        string    `json:"date"`
	Name        string    `json:"name"`
	RelPath     string    `json:"rel_path"`
	Kind        string    `json:"kind"` // "continuous", "motion", "person"
	StartSec    int       `json:"start_sec"`
	EndSec      int       `json:"end_sec"`
	DurationSec int       `json:"duration_sec"`
	SizeBytes   int64     `json:"size_bytes"`
	ModTime     time.Time `json:"mod_time"`
}

type Recorder struct {
	opts Options

	rootCtx context.Context

	mu           sync.RWMutex
	mode         string
	running      bool
	restartCount int
	lastError    string
	startedAt    time.Time

	modeCancel context.CancelFunc

	// Event-mode recording state
	evMu        sync.Mutex
	evRecording bool
	evStopTimer *time.Timer
	evStdin     io.WriteCloser
	evCancel    context.CancelFunc
}

func New(opts Options) *Recorder {
	if opts.Mode != "event" {
		opts.Mode = "continuous"
	}
	if opts.PostRecordSec < 5 {
		opts.PostRecordSec = 20
	}
	return &Recorder{
		opts: opts,
		mode: opts.Mode,
	}
}

func (r *Recorder) logTag() string {
	if r.opts.CameraID != "" {
		return "[recorder:" + r.opts.CameraID + "]"
	}
	return "[recorder]"
}

func (r *Recorder) hasLegacyDir() bool {
	if r.opts.LegacyDir == "" {
		return false
	}
	return filepath.Clean(r.opts.LegacyDir) != filepath.Clean(r.opts.Dir)
}

func (r *Recorder) Start(ctx context.Context) {
	r.rootCtx = ctx
	if err := os.MkdirAll(r.opts.Dir, 0o755); err != nil {
		r.setError(fmt.Errorf("create recordings dir: %w", err))
		return
	}
	r.ensureUpcomingDateDirs()

	go r.maintenanceLoop(ctx)
	r.startActiveMode()
}

// SetMode switches between "continuous" and "event" recording at runtime.
func (r *Recorder) SetMode(mode string) error {
	if mode != "continuous" && mode != "event" {
		return fmt.Errorf("invalid mode %q (expected continuous or event)", mode)
	}
	r.mu.Lock()
	if r.mode == mode {
		r.mu.Unlock()
		return nil
	}
	r.mode = mode
	if r.modeCancel != nil {
		r.modeCancel()
		r.modeCancel = nil
	}
	r.mu.Unlock()

	r.stopEventRecording()
	log.Printf("%s switched recording mode -> %s", r.logTag(), mode)
	if r.rootCtx != nil && r.rootCtx.Err() == nil {
		r.startActiveMode()
	}
	return nil
}

func (r *Recorder) Mode() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.mode
}

func (r *Recorder) startActiveMode() {
	r.mu.Lock()
	mode := r.mode
	if r.modeCancel != nil {
		r.modeCancel()
	}
	mCtx, cancel := context.WithCancel(r.rootCtx)
	r.modeCancel = cancel
	r.mu.Unlock()

	if mode == "continuous" {
		go r.continuousLoop(mCtx)
	} else {
		log.Printf("%s event mode armed (waiting for motion/person detection, idle CPU 0%%)", r.logTag())
	}
}

// TriggerEvent starts or extends an event recording clip when in "event" mode.
func (r *Recorder) TriggerEvent(kind string) {
	if r.Mode() != "event" || r.rootCtx == nil || r.rootCtx.Err() != nil {
		return
	}
	if kind != "person" {
		kind = "motion"
	}

	r.evMu.Lock()
	defer r.evMu.Unlock()

	postDur := time.Duration(r.opts.PostRecordSec) * time.Second
	if r.evRecording {
		if r.evStopTimer != nil {
			r.evStopTimer.Reset(postDur)
		}
		return
	}

	r.evRecording = true
	evCtx, cancel := context.WithCancel(r.rootCtx)
	r.evCancel = cancel
	r.evStopTimer = time.AfterFunc(postDur, func() {
		r.stopEventRecording()
	})

	go r.runEventClip(evCtx, kind)
}

// StopEvent gracefully stops any in-progress event recording clip.
func (r *Recorder) StopEvent() {
	r.stopEventRecording()
}

func (r *Recorder) stopEventRecording() {
	r.evMu.Lock()
	if r.evStopTimer != nil {
		r.evStopTimer.Stop()
		r.evStopTimer = nil
	}
	stdin := r.evStdin
	cancel := r.evCancel
	r.evStdin = nil
	r.evCancel = nil
	r.evRecording = false
	r.evMu.Unlock()

	if stdin != nil {
		// Graceful FFmpeg stop so MP4 trailer flushes cleanly.
		_, _ = io.WriteString(stdin, "q\n")
		_ = stdin.Close()
		time.AfterFunc(3*time.Second, func() {
			if cancel != nil {
				cancel()
			}
		})
	} else if cancel != nil {
		cancel()
	}
}

func (r *Recorder) runEventClip(ctx context.Context, kind string) {
	r.ensureUpcomingDateDirs()
	now := time.Now()
	outPath := filepath.Join(
		r.opts.Dir,
		now.Format("2006-01-02"),
		fmt.Sprintf("%s_%s.mp4", now.Format("15-04-05"), kind),
	)

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-rtsp_transport", "tcp",
		"-timeout", "10000000",
		"-use_wallclock_as_timestamps", "1",
		"-i", r.opts.RTSPURL,
		"-t", fmt.Sprintf("%d", r.opts.SegmentSeconds),
		"-c:v", "copy",
	}
	args = append(args, r.audioArgs()...)
	args = append(args,
		"-f", "mp4",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof",
		outPath,
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	stdin, err := cmd.StdinPipe()
	if err == nil {
		r.evMu.Lock()
		r.evStdin = stdin
		r.evMu.Unlock()
	}

	var errBuf limitedBuffer
	cmd.Stderr = &errBuf

	log.Printf("%s event %s detected -> recording %s", r.logTag(), kind, outPath)
	r.mu.Lock()
	r.running = true
	r.startedAt = now
	r.lastError = ""
	r.mu.Unlock()

	runErr := cmd.Run()

	r.evMu.Lock()
	if r.evStopTimer != nil {
		r.evStopTimer.Stop()
		r.evStopTimer = nil
	}
	r.evStdin = nil
	r.evCancel = nil
	r.evRecording = false
	r.evMu.Unlock()

	r.mu.Lock()
	r.running = false
	if runErr != nil && ctx.Err() == nil {
		if msg := strings.TrimSpace(errBuf.String()); msg != "" {
			r.lastError = msg
		}
	}
	r.mu.Unlock()
	log.Printf("%s event finished clip %s", r.logTag(), filepath.Base(outPath))
}

func (r *Recorder) ensureUpcomingDateDirs() {
	now := time.Now()
	for i := 0; i <= 2; i++ {
		dayDir := filepath.Join(r.opts.Dir, now.AddDate(0, 0, i).Format("2006-01-02"))
		if err := os.MkdirAll(dayDir, 0o755); err != nil {
			log.Printf("%s failed to create date dir %s: %v", r.logTag(), dayDir, err)
		}
	}
}

func (r *Recorder) maintenanceLoop(ctx context.Context) {
	r.cleanupOldFiles()
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ensureUpcomingDateDirs()
			r.cleanupOldFiles()
		}
	}
}

func (r *Recorder) continuousLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		r.ensureUpcomingDateDirs()

		args := r.buildContinuousFFmpegArgs()
		cmd := exec.CommandContext(ctx, "ffmpeg", args...)

		var errBuf limitedBuffer
		cmd.Stderr = &errBuf

		log.Printf("%s starting continuous segment recording (%ds) -> %s", r.logTag(), r.opts.SegmentSeconds, r.opts.Dir)
		r.mu.Lock()
		r.running = true
		r.startedAt = time.Now()
		r.lastError = ""
		r.mu.Unlock()

		err := cmd.Run()

		r.mu.Lock()
		r.running = false
		if ctx.Err() == nil {
			r.restartCount++
			msg := strings.TrimSpace(errBuf.String())
			if msg != "" {
				r.lastError = msg
			} else if err != nil {
				r.lastError = err.Error()
			}
			log.Printf("%s ffmpeg exited (%v), restarting in 5s... %s", r.logTag(), err, r.lastError)
		}
		r.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *Recorder) audioArgs() []string {
	switch strings.ToLower(r.opts.AudioMode) {
	case "none", "off":
		return []string{"-an"}
	case "copy":
		return []string{"-c:a", "copy"}
	default:
		return []string{"-c:a", "aac", "-b:a", "64k", "-ar", "16000", "-ac", "1"}
	}
}

func (r *Recorder) buildContinuousFFmpegArgs() []string {
	outPattern := filepath.Join(r.opts.Dir, "%Y-%m-%d", "%H-%M-%S.mp4")

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-rtsp_transport", "tcp",
		"-timeout", "10000000",
		"-use_wallclock_as_timestamps", "1",
		"-i", r.opts.RTSPURL,
		"-c:v", "copy",
	}
	args = append(args, r.audioArgs()...)
	args = append(args,
		"-f", "segment",
		"-segment_time", fmt.Sprintf("%d", r.opts.SegmentSeconds),
		"-segment_atclocktime", "1",
		"-reset_timestamps", "1",
		"-strftime", "1",
		"-segment_format", "mp4",
		"-segment_format_options", "movflags=+frag_keyframe+empty_moov+default_base_moof",
		outPattern,
	)
	return args
}

var dateFolderRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
var clipNameRe = regexp.MustCompile(`^(\d{2})-(\d{2})-(\d{2})(?:_(motion|person))?\.mp4$`)

const legacyRelPrefix = "_legacy/"

func (r *Recorder) cleanupOldFiles() {
	if r.opts.RetentionDays <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -r.opts.RetentionDays)
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	dayAfter := time.Now().AddDate(0, 0, 2).Format("2006-01-02")

	removed := r.cleanupDir(r.opts.Dir, cutoff, today, tomorrow, dayAfter)
	if r.hasLegacyDir() {
		removed += r.cleanupDir(r.opts.LegacyDir, cutoff, today, tomorrow, dayAfter)
	}

	if removed > 0 {
		log.Printf("%s cleaned up %d expired recording(s) older than %d day(s)", r.logTag(), removed, r.opts.RetentionDays)
	}
}

func (r *Recorder) cleanupDir(root string, cutoff time.Time, today, tomorrow, dayAfter string) int {
	removed := 0
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		// Only ever touch YYYY-MM-DD date folders so sibling camera directories are never affected.
		if !e.IsDir() || !dateFolderRe.MatchString(e.Name()) {
			continue
		}
		dayDir := filepath.Join(root, e.Name())
		files, err := os.ReadDir(dayDir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(strings.ToLower(f.Name()), ".mp4") {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			if info.ModTime().Before(cutoff) {
				if err := os.Remove(filepath.Join(dayDir, f.Name())); err == nil {
					removed++
				}
			}
		}

		name := e.Name()
		if name != today && name != tomorrow && name != dayAfter {
			rem, err := os.ReadDir(dayDir)
			if err == nil && len(rem) == 0 {
				_ = os.Remove(dayDir)
			}
		}
	}
	return removed
}

// ListClips returns go-nvr MP4 clips (YYYY-MM-DD/HH-MM-SS[_motion|_person].mp4) sorted newest-first.
// When LegacyDir is configured, date-named folders directly under LegacyDir are also included
// with the "_legacy/" relative path prefix (sibling camera directories are ignored).
func (r *Recorder) ListClips(dateFilter string) ([]Clip, error) {
	clips, err := r.listClipsInDir(r.opts.Dir, "", dateFilter)
	if err != nil {
		return nil, err
	}
	if r.hasLegacyDir() {
		legacyClips, lerr := r.listClipsInDir(r.opts.LegacyDir, legacyRelPrefix, dateFilter)
		if lerr != nil {
			return nil, lerr
		}
		clips = append(clips, legacyClips...)
	}

	sort.Slice(clips, func(i, j int) bool {
		if clips[i].Date != clips[j].Date {
			return clips[i].Date > clips[j].Date
		}
		if clips[i].StartSec != clips[j].StartSec {
			return clips[i].StartSec > clips[j].StartSec
		}
		return clips[i].RelPath < clips[j].RelPath
	})
	return clips, nil
}

func (r *Recorder) listClipsInDir(dir, relPrefix, dateFilter string) ([]Clip, error) {
	clips := make([]Clip, 0)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return clips, nil
		}
		return nil, err
	}

	loc := time.Now().Location()
	for _, e := range entries {
		if !e.IsDir() || !dateFolderRe.MatchString(e.Name()) {
			continue
		}
		dateStr := e.Name()
		if dateFilter != "" && dateStr != dateFilter {
			continue
		}
		dayDir := filepath.Join(dir, dateStr)
		files, err := os.ReadDir(dayDir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			m := clipNameRe.FindStringSubmatch(f.Name())
			if m == nil {
				continue
			}
			info, err := f.Info()
			if err != nil || info.Size() == 0 {
				continue
			}

			hh, _ := strconv.Atoi(m[1])
			mm, _ := strconv.Atoi(m[2])
			ss, _ := strconv.Atoi(m[3])
			startSec := hh*3600 + mm*60 + ss
			kind := m[4]
			if kind == "" {
				kind = "continuous"
			}

			startTime, _ := time.ParseInLocation("2006-01-02 15-04-05", dateStr+" "+m[1]+"-"+m[2]+"-"+m[3], loc)
			durSec := int(info.ModTime().Sub(startTime).Seconds())
			if durSec < 5 {
				durSec = 10
			}
			maxDur := r.opts.SegmentSeconds + 60
			if durSec > maxDur {
				durSec = r.opts.SegmentSeconds
			}
			endSec := startSec + durSec
			if endSec > 86400 {
				endSec = 86400
			}

			clips = append(clips, Clip{
				CameraID:    r.opts.CameraID,
				Date:        dateStr,
				Name:        f.Name(),
				RelPath:     relPrefix + dateStr + "/" + f.Name(),
				Kind:        kind,
				StartSec:    startSec,
				EndSec:      endSec,
				DurationSec: endSec - startSec,
				SizeBytes:   info.Size(),
				ModTime:     info.ModTime(),
			})
		}
	}
	return clips, nil
}

func (r *Recorder) ResolveClipPath(relPath string) (string, error) {
	root := r.opts.Dir
	target := relPath

	normSlash := strings.ReplaceAll(relPath, "\\", "/")
	if strings.HasPrefix(normSlash, legacyRelPrefix) {
		if !r.hasLegacyDir() {
			return "", fmt.Errorf("invalid path")
		}
		root = r.opts.LegacyDir
		target = strings.TrimPrefix(normSlash, legacyRelPrefix)
	}

	clean := filepath.Clean(filepath.FromSlash(target))
	if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid path")
	}
	full := filepath.Join(root, clean)
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(absFull, absRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes recordings root")
	}
	if root == r.opts.LegacyDir && r.hasLegacyDir() {
		// Ensure legacy resolution only accesses YYYY-MM-DD/<file> and never sibling camera dirs.
		relCheck, err := filepath.Rel(absRoot, absFull)
		if err != nil {
			return "", fmt.Errorf("invalid path")
		}
		parts := strings.Split(relCheck, string(os.PathSeparator))
		if len(parts) != 2 || !dateFolderRe.MatchString(parts[0]) {
			return "", fmt.Errorf("invalid legacy path")
		}
	}
	return absFull, nil
}

func (r *Recorder) DeleteClip(relPath string) error {
	full, err := r.ResolveClipPath(relPath)
	if err != nil {
		return err
	}
	return os.Remove(full)
}

func (r *Recorder) Status(enabled bool) Status {
	r.mu.RLock()
	st := Status{
		CameraID:     r.opts.CameraID,
		Enabled:      enabled,
		Mode:         r.mode,
		Running:      r.running,
		RestartCount: r.restartCount,
		LastError:    r.lastError,
		StartedAt:    r.startedAt,
	}
	r.mu.RUnlock()

	if clips, err := r.ListClips(""); err == nil {
		st.ClipCount = len(clips)
		for _, c := range clips {
			st.TotalBytes += c.SizeBytes
		}
	}
	return st
}

func (r *Recorder) setError(err error) {
	r.mu.Lock()
	r.lastError = err.Error()
	r.mu.Unlock()
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	const maxLen = 1024
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxLen {
		b.buf = b.buf[len(b.buf)-maxLen:]
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
