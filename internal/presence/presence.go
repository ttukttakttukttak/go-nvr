package presence

import (
	"bufio"
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Options struct {
	Enabled          bool
	Targets          []string // Phone LAN IPs (e.g. "192.168.1.50") and/or MACs (e.g. "aa:bb:cc:dd:ee:ff")
	CheckIntervalSec int
	AwayAfterSec     int
}

type Status struct {
	Enabled    bool      `json:"enabled"`
	Home       bool      `json:"home"`
	LastSeenAt time.Time `json:"last_seen_at,omitempty"`
	MatchedBy  string    `json:"matched_by,omitempty"`
}

type Watcher struct {
	opts      Options
	ips       []string
	macs      map[string]struct{}
	onChange  func(away bool)
	getAway   func() bool

	mu         sync.RWMutex
	home       bool
	lastSeenAt time.Time
	matchedBy  string
	hasState   bool
}

func New(opts Options, getAway func() bool, onChange func(away bool)) *Watcher {
	if opts.CheckIntervalSec < 10 {
		opts.CheckIntervalSec = 30
	}
	if opts.AwayAfterSec < 30 {
		opts.AwayAfterSec = 180
	}

	w := &Watcher{
		opts:     opts,
		macs:     make(map[string]struct{}),
		getAway:  getAway,
		onChange: onChange,
	}
	for _, raw := range opts.Targets {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if net.ParseIP(t) != nil {
			w.ips = append(w.ips, t)
		} else {
			norm := normalizeMAC(t)
			if len(norm) == 17 {
				w.macs[norm] = struct{}{}
			}
		}
	}
	return w
}

func (w *Watcher) Active() bool {
	return w.opts.Enabled && (len(w.ips) > 0 || len(w.macs) > 0)
}

func (w *Watcher) Start(ctx context.Context) {
	if !w.Active() {
		return
	}
	log.Printf("[presence] auto away-mode watcher started (ips=%v, macs=%d, interval=%ds, grace=%ds)",
		w.ips, len(w.macs), w.opts.CheckIntervalSec, w.opts.AwayAfterSec)

	go w.loop(ctx)
}

func (w *Watcher) Status() Status {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return Status{
		Enabled:    w.Active(),
		Home:       w.home,
		LastSeenAt: w.lastSeenAt,
		MatchedBy:  w.matchedBy,
	}
}

func (w *Watcher) loop(ctx context.Context) {
	w.checkOnce(ctx)
	ticker := time.NewTicker(time.Duration(w.opts.CheckIntervalSec) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.checkOnce(ctx)
		}
	}
}

func (w *Watcher) checkOnce(ctx context.Context) {
	matched := w.probeAny(ctx)
	now := time.Now()

	w.mu.Lock()
	wasHome := w.home
	hadState := w.hasState
	if matched != "" {
		w.home = true
		w.lastSeenAt = now
		w.matchedBy = matched
		w.hasState = true
		w.mu.Unlock()

		// Transitioned to home (arrived) -> turn off away mode.
		if !hadState || !wasHome {
			if w.getAway == nil || w.getAway() {
				log.Printf("[presence] device detected (%s) -> switching to HOME (away=false)", matched)
				if w.onChange != nil {
					w.onChange(false)
				}
			}
		}
		return
	}

	// No device responded right now. Apply grace period before declaring away.
	if w.lastSeenAt.IsZero() {
		w.lastSeenAt = now.Add(-time.Duration(w.opts.AwayAfterSec) * time.Second)
	}
	awayElapsed := now.Sub(w.lastSeenAt) >= time.Duration(w.opts.AwayAfterSec)*time.Second
	if awayElapsed {
		w.home = false
		w.matchedBy = ""
		w.hasState = true
		w.mu.Unlock()

		if !hadState || wasHome {
			if w.getAway == nil || !w.getAway() {
				log.Printf("[presence] no device seen for %ds -> switching to AWAY (away=true)", w.opts.AwayAfterSec)
				if w.onChange != nil {
					w.onChange(true)
				}
			}
		}
		return
	}
	w.mu.Unlock()
}

func (w *Watcher) probeAny(ctx context.Context) string {
	// 1. Probe each configured IP via ICMP ping + TCP RST check (works even in Docker bridge mode).
	for _, ip := range w.ips {
		if pingIP(ctx, ip) {
			return ip
		}
		if tcpReachable(ctx, ip) {
			return ip
		}
	}

	// 2. Check Linux ARP table (/proc/net/arp) for MAC or IP reachability (works in host network mode).
	if len(w.macs) > 0 || len(w.ips) > 0 {
		if hit := checkARPTable(w.ips, w.macs); hit != "" {
			return hit
		}
	}
	return ""
}

func pingIP(ctx context.Context, ip string) bool {
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pCtx, "ping", "-c", "1", "-W", "1", ip)
	return cmd.Run() == nil
}

// tcpReachable detects phones on LAN even when ICMP ping is dropped:
// either a successful connect OR an immediate ECONNREFUSED (TCP RST) proves the device is online.
func tcpReachable(ctx context.Context, ip string) bool {
	dialer := &net.Dialer{Timeout: 400 * time.Millisecond}
	for _, port := range []string{"62078", "5353", "80"} {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, port))
		if err == nil {
			_ = conn.Close()
			return true
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return true
		}
	}
	return false
}

func checkARPTable(ips []string, macs map[string]struct{}) string {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return ""
	}
	defer f.Close()

	ipSet := make(map[string]struct{}, len(ips))
	for _, ip := range ips {
		ipSet[ip] = struct{}{}
	}

	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		ip := fields[0]
		flags := fields[2]
		mac := normalizeMAC(fields[3])
		// flags "0x0" means incomplete/stale ARP entry.
		if flags == "0x0" || mac == "00:00:00:00:00:00" {
			continue
		}
		if _, ok := macs[mac]; ok {
			return mac
		}
		if _, ok := ipSet[ip]; ok {
			return ip
		}
	}
	if err := sc.Err(); err != nil {
		return ""
	}
	return ""
}

func normalizeMAC(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", ":")
	return s
}
