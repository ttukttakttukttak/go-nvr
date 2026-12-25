package stream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"
)

// Hub manages an on-demand low-latency FFmpeg fMP4 stream that starts when the first viewer connects
// and stops automatically after idleStop once all viewers disconnect (0% CPU when idle).
type Hub struct {
	name         string
	rtspURL      string
	audioEnabled bool
	idleStop     time.Duration

	mu          sync.Mutex
	clients     map[chan []byte]struct{}
	initSegment []byte
	codecString string
	initReady   chan struct{}
	cancel      context.CancelFunc
	stopTimer   *time.Timer
	running     bool
}

func NewHub(name, rtspURL string, audioEnabled bool, idleStop time.Duration) *Hub {
	if idleStop <= 0 {
		idleStop = 5 * time.Second
	}
	return &Hub{
		name:         name,
		rtspURL:      rtspURL,
		audioEnabled: audioEnabled,
		idleStop:     idleStop,
		clients:      make(map[chan []byte]struct{}),
	}
}

func (h *Hub) ViewerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// Subscribe registers a viewer, starts the FFmpeg relay if needed, and returns the init segment,
// detected MIME codec string, fragment channel, and an unsubscribe cleanup function.
func (h *Hub) Subscribe(ctx context.Context) (initSeg []byte, codec string, ch <-chan []byte, unsub func(), err error) {
	c := make(chan []byte, 128)

	h.mu.Lock()
	if h.stopTimer != nil {
		h.stopTimer.Stop()
		h.stopTimer = nil
	}
	h.clients[c] = struct{}{}
	if !h.running {
		h.startLocked()
	}
	readyCh := h.initReady
	initCopy := append([]byte(nil), h.initSegment...)
	codecStr := h.codecString
	h.mu.Unlock()

	cleanup := func() {
		h.mu.Lock()
		if _, ok := h.clients[c]; ok {
			delete(h.clients, c)
			close(c)
		}
		if len(h.clients) == 0 && h.running && h.stopTimer == nil {
			h.stopTimer = time.AfterFunc(h.idleStop, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.clients) == 0 && h.running {
					log.Printf("[live:%s] no viewers, stopping ffmpeg to save CPU/RAM", h.name)
					if h.cancel != nil {
						h.cancel()
					}
					h.running = false
					h.initSegment = nil
					h.codecString = ""
				}
				h.stopTimer = nil
			})
		}
		h.mu.Unlock()
	}

	if len(initCopy) == 0 {
		select {
		case <-readyCh:
			h.mu.Lock()
			initCopy = append([]byte(nil), h.initSegment...)
			codecStr = h.codecString
			h.mu.Unlock()
		case <-ctx.Done():
			cleanup()
			return nil, "", nil, nil, ctx.Err()
		case <-time.After(10 * time.Second):
			cleanup()
			return nil, "", nil, nil, fmt.Errorf("timed out waiting for camera stream")
		}
	}

	if len(initCopy) == 0 {
		cleanup()
		return nil, "", nil, nil, fmt.Errorf("camera stream failed to initialize")
	}
	if codecStr == "" {
		codecStr = "avc1.42E01E"
	}

	return initCopy, codecStr, c, cleanup, nil
}

func (h *Hub) startLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.running = true
	h.initSegment = nil
	h.codecString = ""
	h.initReady = make(chan struct{})
	readyCh := h.initReady

	go h.runLoop(ctx, readyCh)
}

func (h *Hub) runLoop(ctx context.Context, readyCh chan struct{}) {
	readyClosed := false
	closeReady := func() {
		if !readyClosed {
			readyClosed = true
			close(readyCh)
		}
	}
	defer closeReady()

	// Smooth low-latency flags:
	// - frag_duration=250000 (250ms) groups video+audio into 4 clean chunks/sec instead of 40 tiny boxes
	// - +genpts keeps A/V timestamps monotonic so browser MSE never stalls on Wi-Fi jitter
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-fflags", "+genpts+discardcorrupt",
		"-probesize", "131072",
		"-analyzeduration", "1000000",
		"-rtsp_transport", "tcp",
		"-timeout", "8000000",
		"-i", h.rtspURL,
		"-c:v", "copy",
	}

	if h.audioEnabled {
		// Tapo sends pcm_alaw mono; transcoding mono audio to 64k AAC uses <0.5% CPU and works in MSE.
		args = append(args, "-c:a", "aac", "-b:a", "64k", "-ar", "16000", "-ac", "1")
	} else {
		args = append(args, "-an")
	}

	args = append(args,
		"-flush_packets", "1",
		"-f", "mp4",
		"-movflags", "empty_moov+default_base_moof+omit_tfhd_offset",
		"-frag_duration", "250000",
		"pipe:1",
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("[live:%s] stdout pipe error: %v", h.name, err)
		h.markStopped()
		return
	}

	log.Printf("[live:%s] starting on-demand low-latency ffmpeg live stream (audio=%v)", h.name, h.audioEnabled)
	if err := cmd.Start(); err != nil {
		log.Printf("[live:%s] start ffmpeg error: %v", h.name, err)
		h.markStopped()
		return
	}

	reader := bufio.NewReaderSize(stdout, 64*1024)
	var initBuf bytes.Buffer
	var pendingMoof []byte

	for {
		boxType, boxData, err := readMP4Box(reader)
		if err != nil {
			if ctx.Err() == nil && err != io.EOF {
				log.Printf("[live:%s] stream read error: %v", h.name, err)
			}
			break
		}

		switch boxType {
		case "ftyp":
			initBuf.Reset()
			initBuf.Write(boxData)
		case "moov":
			initBuf.Write(boxData)
			seg := append([]byte(nil), initBuf.Bytes()...)
			codec := detectCodecs(boxData)

			h.mu.Lock()
			h.initSegment = seg
			h.codecString = codec
			h.mu.Unlock()
			closeReady()
		case "moof":
			pendingMoof = boxData
		case "mdat":
			if len(pendingMoof) > 0 {
				frag := make([]byte, len(pendingMoof)+len(boxData))
				copy(frag, pendingMoof)
				copy(frag[len(pendingMoof):], boxData)
				pendingMoof = nil
				h.broadcast(frag)
			}
		}
	}

	_ = cmd.Wait()
	h.markStopped()
}

func (h *Hub) markStopped() {
	h.mu.Lock()
	h.running = false
	h.initSegment = nil
	h.codecString = ""
	for ch := range h.clients {
		delete(h.clients, ch)
		close(ch)
	}
	h.mu.Unlock()
}

func (h *Hub) broadcast(frag []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- frag:
		default:
			// Drop frame for slow viewer to prevent memory buildup.
		}
	}
}

func readMP4Box(r io.Reader) (string, []byte, error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return "", nil, err
	}
	size := uint64(binary.BigEndian.Uint32(header[0:4]))
	boxType := string(header[4:8])

	var fullHeader []byte
	var payloadSize uint64

	if size == 1 {
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return "", nil, err
		}
		size = binary.BigEndian.Uint64(ext[:])
		if size < 16 {
			return "", nil, fmt.Errorf("invalid extended mp4 box size %d", size)
		}
		fullHeader = make([]byte, 16)
		copy(fullHeader[0:8], header[:])
		copy(fullHeader[8:16], ext[:])
		payloadSize = size - 16
	} else if size >= 8 {
		fullHeader = header[:]
		payloadSize = size - 8
	} else {
		return "", nil, fmt.Errorf("unsupported mp4 box size %d", size)
	}

	if payloadSize > 16<<20 {
		return "", nil, fmt.Errorf("mp4 box too large: %d", payloadSize)
	}

	buf := make([]byte, uint64(len(fullHeader))+payloadSize)
	copy(buf, fullHeader)
	if _, err := io.ReadFull(r, buf[len(fullHeader):]); err != nil {
		return "", nil, err
	}
	return boxType, buf, nil
}

// detectCodecs locates avcC (H.264) and mp4a (AAC) atoms inside moov to build an MSE codec string.
func detectCodecs(moov []byte) string {
	videoCodec := "avc1.42E01E"
	if idx := bytes.Index(moov, []byte("avcC")); idx >= 0 && idx+8 <= len(moov) {
		p := moov[idx+4:]
		if len(p) >= 4 {
			videoCodec = fmt.Sprintf("avc1.%02X%02X%02X", p[1], p[2], p[3])
		}
	}
	if bytes.Contains(moov, []byte("mp4a")) {
		return videoCodec + ", mp4a.40.2"
	}
	return videoCodec
}
