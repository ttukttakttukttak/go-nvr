package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Client is a zero-dependency ONVIF PTZ & Event SOAP client with WS-Security PasswordDigest.
type Client struct {
	name       string
	baseURL    string
	user       string
	password   string
	invertX    bool
	invertY    bool
	httpClient *http.Client
	pullClient *http.Client

	mu           sync.Mutex
	initialized  bool
	mediaXAddr   string
	ptzXAddr     string
	eventsXAddr  string
	profileToken string
	clockOffset  time.Duration
}

type Preset struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

type EventNotification struct {
	Kind   string // "person" or "motion"
	Active bool
}

func NewClient(baseURL, user, password, profileToken string, invertX, invertY bool) *Client {
	return &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		user:         user,
		password:     password,
		invertX:      invertX,
		invertY:      invertY,
		profileToken: profileToken,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
		},
		pullClient: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

func (c *Client) WithName(name string) *Client {
	c.name = strings.TrimSpace(name)
	return c
}

func (c *Client) eventLogTag() string {
	if c.name != "" {
		return "[onvif-events:" + c.name + "]"
	}
	return "[onvif-events]"
}

// Init discovers Media/PTZ/Events endpoints, clock offset, and ProfileToken from the camera.
func (c *Client) Init(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initLocked(ctx)
}

func (c *Client) initLocked(ctx context.Context) error {
	if offset, err := c.fetchClockOffset(ctx); err == nil {
		c.clockOffset = offset
	}

	c.mediaXAddr = c.baseURL
	c.ptzXAddr = c.baseURL
	c.eventsXAddr = c.baseURL

	capBody := `<tds:GetCapabilities xmlns:tds="http://www.onvif.org/ver10/device/wsdl"><tds:Category>All</tds:Category></tds:GetCapabilities>`
	if resp, err := c.doSOAP(ctx, c.httpClient, c.baseURL, "", capBody, true); err == nil {
		if x := extractNestedTag(resp, "Media", "XAddr"); x != "" {
			c.mediaXAddr = x
		}
		if x := extractNestedTag(resp, "PTZ", "XAddr"); x != "" {
			c.ptzXAddr = x
		}
		if x := extractNestedTag(resp, "Events", "XAddr"); x != "" {
			c.eventsXAddr = x
		}
	}

	if c.profileToken == "" {
		profBody := `<trt:GetProfiles xmlns:trt="http://www.onvif.org/ver10/media/wsdl"/>`
		if resp, err := c.doSOAP(ctx, c.httpClient, c.mediaXAddr, "http://www.onvif.org/ver10/media/wsdl/GetProfiles", profBody, true); err == nil {
			if tok := extractFirstProfileToken(resp); tok != "" {
				c.profileToken = tok
			}
		}
		if c.profileToken == "" {
			c.profileToken = "profile_1"
		}
	}

	c.initialized = true
	return nil
}

func (c *Client) ensureInit(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.initialized {
		return nil
	}
	return c.initLocked(ctx)
}

func (c *Client) ContinuousMove(ctx context.Context, x, y, zoom float64) error {
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	if c.invertX {
		x = -x
	}
	if c.invertY {
		y = -y
	}
	x = clamp(x, -1, 1)
	y = clamp(y, -1, 1)
	zoom = clamp(zoom, -1, 1)

	c.mu.Lock()
	ptzURL := c.ptzXAddr
	token := c.profileToken
	c.mu.Unlock()

	var vel strings.Builder
	vel.WriteString(fmt.Sprintf(`<PanTilt x="%.3f" y="%.3f"/>`, x, y))
	if zoom != 0 {
		vel.WriteString(fmt.Sprintf(`<Zoom x="%.3f"/>`, zoom))
	}

	body := fmt.Sprintf(
		`<ContinuousMove xmlns="http://www.onvif.org/ver20/ptz/wsdl">`+
			`<ProfileToken>%s</ProfileToken>`+
			`<Velocity>%s</Velocity>`+
			`</ContinuousMove>`,
		xmlEscape(token), vel.String(),
	)

	_, err := c.doSOAP(ctx, c.httpClient, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/ContinuousMove", body, true)
	return err
}

func (c *Client) Stop(ctx context.Context) error {
	if err := c.ensureInit(ctx); err != nil {
		return err
	}

	c.mu.Lock()
	ptzURL := c.ptzXAddr
	token := c.profileToken
	c.mu.Unlock()

	body := fmt.Sprintf(
		`<Stop xmlns="http://www.onvif.org/ver20/ptz/wsdl">`+
			`<ProfileToken>%s</ProfileToken>`+
			`<PanTilt>true</PanTilt>`+
			`<Zoom>true</Zoom>`+
			`</Stop>`,
		xmlEscape(token),
	)

	_, err := c.doSOAP(ctx, c.httpClient, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/Stop", body, true)
	return err
}

func (c *Client) StepMove(ctx context.Context, x, y, zoom float64, dur time.Duration) error {
	if dur <= 0 {
		dur = 300 * time.Millisecond
	}
	if dur > 3*time.Second {
		dur = 3 * time.Second
	}
	if err := c.ContinuousMove(ctx, x, y, zoom); err != nil {
		return err
	}
	select {
	case <-time.After(dur):
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.Stop(stopCtx)
}

func (c *Client) GetPresets(ctx context.Context) ([]Preset, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	ptzURL := c.ptzXAddr
	token := c.profileToken
	c.mu.Unlock()

	body := fmt.Sprintf(
		`<GetPresets xmlns="http://www.onvif.org/ver20/ptz/wsdl">`+
			`<ProfileToken>%s</ProfileToken>`+
			`</GetPresets>`,
		xmlEscape(token),
	)

	resp, err := c.doSOAP(ctx, c.httpClient, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/GetPresets", body, true)
	if err != nil {
		return nil, err
	}
	return parsePresets(resp), nil
}

func (c *Client) GotoPreset(ctx context.Context, presetToken string) error {
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	ptzURL := c.ptzXAddr
	token := c.profileToken
	c.mu.Unlock()

	body := fmt.Sprintf(
		`<GotoPreset xmlns="http://www.onvif.org/ver20/ptz/wsdl">`+
			`<ProfileToken>%s</ProfileToken>`+
			`<PresetToken>%s</PresetToken>`+
			`</GotoPreset>`,
		xmlEscape(token), xmlEscape(presetToken),
	)

	_, err := c.doSOAP(ctx, c.httpClient, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/GotoPreset", body, true)
	return err
}

// WatchEvents subscribes to the camera's ONVIF PullPoint events (Motion & Person AI) until ctx is canceled.
func (c *Client) WatchEvents(ctx context.Context, onStatus func(connected bool), onEvent func(EventNotification)) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := c.ensureInit(ctx); err != nil {
			if onStatus != nil {
				onStatus(false)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
				continue
			}
		}

		c.mu.Lock()
		eventsURL := c.eventsXAddr
		c.mu.Unlock()

		subURL, err := c.createPullPointSubscription(ctx, eventsURL)
		if err != nil {
			if onStatus != nil {
				onStatus(false)
			}
			log.Printf("%s subscribe failed (will retry in 15s): %v", c.eventLogTag(), err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
				continue
			}
		}

		if onStatus != nil {
			onStatus(true)
		}
		log.Printf("%s PullPoint subscribed -> %s", c.eventLogTag(), subURL)

		for ctx.Err() == nil {
			events, err := c.pullMessages(ctx, subURL)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("%s pull ended (%v), re-subscribing...", c.eventLogTag(), err)
				}
				break
			}
			for _, ev := range events {
				if onEvent != nil {
					onEvent(ev)
				}
			}
		}
		if onStatus != nil {
			onStatus(false)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) createPullPointSubscription(ctx context.Context, eventsURL string) (string, error) {
	body := `<CreatePullPointSubscription xmlns="http://www.onvif.org/ver10/events/wsdl">` +
		`<InitialTerminationTime>PT60S</InitialTerminationTime>` +
		`</CreatePullPointSubscription>`
	resp, err := c.doSOAP(ctx, c.httpClient, eventsURL, "", body, true)
	if err != nil {
		return "", err
	}
	addr := extractNestedTag(resp, "SubscriptionReference", "Address")
	if addr == "" {
		addr = extractTag(resp, "Address")
	}
	if addr == "" {
		return "", fmt.Errorf("missing SubscriptionReference Address")
	}
	return addr, nil
}

func (c *Client) pullMessages(ctx context.Context, subURL string) ([]EventNotification, error) {
	body := `<PullMessages xmlns="http://www.onvif.org/ver10/events/wsdl">` +
		`<Timeout>PT10S</Timeout>` +
		`<MessageLimit>20</MessageLimit>` +
		`</PullMessages>`
	resp, err := c.doSOAP(ctx, c.pullClient, subURL, "", body, true)
	if err != nil {
		return nil, err
	}
	return c.parseONVIFEvents(resp), nil
}

func (c *Client) ProfileToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.profileToken
}

func (c *Client) buildSecurityHeader() string {
	if c.user == "" {
		return ""
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)

	created := time.Now().UTC().Add(c.clockOffset).Format("2006-01-02T15:04:05Z")

	var raw bytes.Buffer
	raw.Write(nonce)
	raw.WriteString(created)
	raw.WriteString(c.password)
	sum := sha1.Sum(raw.Bytes())

	digest := base64.StdEncoding.EncodeToString(sum[:])
	nonceB64 := base64.StdEncoding.EncodeToString(nonce)

	return fmt.Sprintf(
		`<s:Header>`+
			`<Security s:mustUnderstand="1" xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd">`+
			`<UsernameToken>`+
			`<Username>%s</Username>`+
			`<Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">%s</Password>`+
			`<Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</Nonce>`+
			`<Created xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">%s</Created>`+
			`</UsernameToken>`+
			`</Security>`+
			`</s:Header>`,
		xmlEscape(c.user), digest, nonceB64, created,
	)
}

func (c *Client) doSOAP(ctx context.Context, client *http.Client, endpoint, action, body string, withAuth bool) (string, error) {
	header := ""
	if withAuth {
		header = c.buildSecurityHeader()
	}
	envelope := fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8"?>`+
			`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:wsa="http://www.w3.org/2005/08/addressing">%s<s:Body>%s</s:Body></s:Envelope>`,
		header, body,
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(envelope))
	if err != nil {
		return "", err
	}
	if action != "" {
		req.Header.Set("Content-Type", fmt.Sprintf(`application/soap+xml; charset=utf-8; action="%s"`, action))
	} else {
		req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	text := string(data)
	if resp.StatusCode >= 400 {
		return text, fmt.Errorf("onvif HTTP %d: %s", resp.StatusCode, truncate(text, 240))
	}
	return text, nil
}

func (c *Client) fetchClockOffset(ctx context.Context) (time.Duration, error) {
	body := `<tds:GetSystemDateAndTime xmlns:tds="http://www.onvif.org/ver10/device/wsdl"/>`
	resp, err := c.doSOAP(ctx, c.httpClient, c.baseURL, "", body, false)
	if err != nil {
		return 0, err
	}
	utcBlock := extractBlock(resp, "UTCDateTime")
	if utcBlock == "" {
		return 0, fmt.Errorf("UTCDateTime not found")
	}
	var year, month, day, hour, min, sec int
	fmt.Sscanf(extractTag(utcBlock, "Year"), "%d", &year)
	fmt.Sscanf(extractTag(utcBlock, "Month"), "%d", &month)
	fmt.Sscanf(extractTag(utcBlock, "Day"), "%d", &day)
	fmt.Sscanf(extractTag(utcBlock, "Hour"), "%d", &hour)
	fmt.Sscanf(extractTag(utcBlock, "Minute"), "%d", &min)
	fmt.Sscanf(extractTag(utcBlock, "Second"), "%d", &sec)
	if year < 2000 {
		return 0, fmt.Errorf("invalid camera year %d", year)
	}
	camTime := time.Date(year, time.Month(month), day, hour, min, sec, 0, time.UTC)
	return camTime.Sub(time.Now().UTC()), nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func extractBlock(xmlStr, localName string) string {
	re := regexp.MustCompile(`(?s)<(?:[a-zA-Z0-9_-]+:)?` + regexp.QuoteMeta(localName) + `(?:\s[^>]*)?>(.*?)</(?:[a-zA-Z0-9_-]+:)?` + regexp.QuoteMeta(localName) + `>`)
	m := re.FindStringSubmatch(xmlStr)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func extractTag(xmlStr, localName string) string {
	return strings.TrimSpace(extractBlock(xmlStr, localName))
}

func extractNestedTag(xmlStr, parent, child string) string {
	block := extractBlock(xmlStr, parent)
	if block == "" {
		return ""
	}
	return extractTag(block, child)
}

var profileTokenRe = regexp.MustCompile(`<(?:[a-zA-Z0-9_-]+:)?Profiles[^>]*\btoken="([^"]+)"`)

func extractFirstProfileToken(xmlStr string) string {
	m := profileTokenRe.FindStringSubmatch(xmlStr)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

var presetRe = regexp.MustCompile(`(?s)<(?:[a-zA-Z0-9_-]+:)?Preset[^>]*\btoken="([^"]+)"[^>]*>(.*?)</(?:[a-zA-Z0-9_-]+:)?Preset>`)

func parsePresets(xmlStr string) []Preset {
	matches := presetRe.FindAllStringSubmatch(xmlStr, -1)
	out := make([]Preset, 0, len(matches))
	for _, m := range matches {
		tok := m[1]
		name := extractTag(m[2], "Name")
		if name == "" {
			name = "Preset " + tok
		}
		out = append(out, Preset{Token: tok, Name: name})
	}
	return out
}

var notifMsgRe = regexp.MustCompile(`(?s)<(?:[a-zA-Z0-9_-]+:)?NotificationMessage[^>]*>(.*?)</(?:[a-zA-Z0-9_-]+:)?NotificationMessage>`)
var simpleItemTagRe = regexp.MustCompile(`<[^>]*SimpleItem[^>]*>`)
var attrNameRe = regexp.MustCompile(`\bName=["']([^"']+)["']`)
var attrValueRe = regexp.MustCompile(`\bValue=["']([^"']+)["']`)

func (c *Client) parseONVIFEvents(xmlStr string) []EventNotification {
	msgs := notifMsgRe.FindAllStringSubmatch(xmlStr, -1)
	out := make([]EventNotification, 0, len(msgs))
	for _, m := range msgs {
		block := m[1]
		topic := strings.ToLower(extractTag(block, "Topic"))
		tags := simpleItemTagRe.FindAllString(block, -1)
		for _, tag := range tags {
			nm := attrNameRe.FindStringSubmatch(tag)
			vl := attrValueRe.FindStringSubmatch(tag)
			if len(nm) < 2 || len(vl) < 2 {
				continue
			}
			name := strings.ToLower(nm[1])
			val := strings.ToLower(strings.TrimSpace(vl[1]))
			active := val == "true" || val == "1"

			switch {
			case strings.Contains(topic, "people") || strings.Contains(topic, "person") || strings.Contains(topic, "human") ||
				strings.Contains(name, "people") || strings.Contains(name, "person") || strings.Contains(name, "human"):
				if active {
					log.Printf("%s person detected (topic=%s, %s=%s)", c.eventLogTag(), topic, nm[1], vl[1])
				}
				out = append(out, EventNotification{Kind: "person", Active: active})
			case strings.Contains(topic, "motion") || strings.Contains(name, "ismotion") || name == "state":
				if active {
					log.Printf("%s motion detected (topic=%s, %s=%s)", c.eventLogTag(), topic, nm[1], vl[1])
				}
				out = append(out, EventNotification{Kind: "motion", Active: active})
			}
		}
	}
	return out
}
