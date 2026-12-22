// Package protect reads cameras, events and footage from a UniFi Protect console.
//
// It uses the same private API as the Protect web app. Times are epoch milliseconds and are
// passed on exactly as Protect gave them, never through a local time zone.
package protect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/event"
)

var (
	ErrCertificate  = errors.New("the console's certificate is not the pinned one")
	ErrLoginBackoff = errors.New("waiting before the next login")
	ErrNotVideo     = errors.New("the answer is not a video")
	ErrTruncated    = errors.New("the video is incomplete")
	ErrOddEvent     = errors.New("an event has an unusable ID or start")
)

// StatusError is an HTTP answer other than 200.
type StatusError struct{ Code int }

func (e StatusError) Error() string {
	return fmt.Sprintf("Protect answered %d %s", e.Code, http.StatusText(e.Code))
}

const (
	queryTimeout  = 30 * time.Second
	exportTimeout = 5 * time.Minute
	eventLimit    = 2000
	maxJSON       = 64 << 20

	minLoginPause = time.Minute
	maxLoginPause = 15 * time.Minute
	maxRetryAfter = time.Hour
)

// Config is what New needs. OnRequest is called once per request with its HTTP status, or 0
// when there was no answer.
type Config struct {
	BaseURL, Username, Password, CertSHA256 string

	Now       func() time.Time
	OnRequest func(endpoint string, code int)
}

// Camera is a camera with its full-quality resolution.
type Camera struct {
	ID, Name      string
	Width, Height int
}

// Client talks to one console. It is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client

	mu         sync.Mutex // guards the fields below
	csrf       string
	serverTime time.Time
	certExpiry time.Time

	loginMu    sync.Mutex // held while signing in; guards the fields below
	signedIn   bool
	notBefore  time.Time
	loginPause time.Duration
}

// New checks the configuration. It does not contact the console.
func New(cfg Config) (*Client, error) {
	pin, err := hex.DecodeString(strings.ReplaceAll(cfg.CertSHA256, ":", ""))
	if err != nil || len(pin) != sha256.Size {
		return nil, errors.New("the certificate fingerprint must be a SHA-256 in hex")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.OnRequest == nil {
		cfg.OnRequest = func(string, int) {}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	c := &Client{cfg: cfg}
	jar, _ := cookiejar.New(nil) // never fails without options
	c.http = &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConns:        4,
			IdleConnTimeout:     90 * time.Second,
			TLSClientConfig: &tls.Config{
				// The console signs its own certificate, so the usual checks cannot pass.
				// VerifyConnection replaces them with an exact match, before anything is sent.
				InsecureSkipVerify: true, //nolint:gosec
				VerifyConnection: func(s tls.ConnectionState) error {
					leaf := s.PeerCertificates[0]
					got := sha256.Sum256(leaf.Raw)
					if !bytes.Equal(got[:], pin) {
						return fmt.Errorf("%w: it presented %x", ErrCertificate, got)
					}
					c.mu.Lock()
					c.certExpiry = leaf.NotAfter
					c.mu.Unlock()
					return nil
				},
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

// ServerTime is the console's clock at its last answer, or zero before the first.
func (c *Client) ServerTime() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverTime
}

// CertificateExpiry is the end of the certificate's validity, or zero before the first connection.
func (c *Client) CertificateExpiry() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.certExpiry
}

// Cameras lists the cameras. An empty list is an error: Protect answers that while it starts.
func (c *Client) Cameras(ctx context.Context) ([]Camera, error) {
	var raw []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Channels []struct {
			ID, Width, Height int
		} `json:"channels"`
	}
	if err := c.getJSON(ctx, "cameras", "/proxy/protect/api/cameras", nil, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("cameras: Protect listed none")
	}
	out := make([]Camera, len(raw))
	for i, r := range raw {
		if r.ID == "" {
			return nil, errors.New("cameras: one has no ID")
		}
		out[i] = Camera{ID: r.ID, Name: r.Name}
		for _, ch := range r.Channels {
			if ch.ID == 0 {
				out[i].Width, out[i].Height = ch.Width, ch.Height
			}
		}
	}
	return out, nil
}

// Events returns every event that started between from and to, unfinished ones included (EndMS 0).
// It never returns a shortened list: when the console cuts an answer off, it asks for less at a time.
// With ErrOddEvent it still returns all the other events; any other error comes without events.
func (c *Client) Events(ctx context.Context, from, to time.Time) ([]event.Event, error) {
	var out []event.Event
	var odd error
	seen := map[string]bool{}
	var fetch func(from, to int64) error
	fetch = func(from, to int64) error {
		page, err := c.eventPage(ctx, from, to)
		if err != nil {
			return err
		}
		if len(page) >= eventLimit {
			if to-from <= 1000 {
				return fmt.Errorf("events: %d or more in one second", eventLimit)
			}
			mid := from + (to-from)/2
			if err := fetch(from, mid); err != nil {
				return err
			}
			return fetch(mid, to)
		}
		for _, e := range page {
			switch {
			case !eventID.MatchString(e.ID) || e.Start <= 0:
				odd = fmt.Errorf("events: %w: ID %q, start %d", ErrOddEvent, e.ID, e.Start)
			case !seen[e.ID]:
				seen[e.ID] = true
				out = append(out, event.Event{ID: e.ID, CameraID: e.Camera, Type: e.Type, Detections: e.Detections, StartMS: e.Start, EndMS: e.End})
			}
		}
		return nil
	}
	if err := fetch(from.UnixMilli(), to.UnixMilli()); err != nil {
		return nil, err
	}
	return out, odd
}

// An event ID becomes part of a file name.
var eventID = regexp.MustCompile(`^[0-9A-Za-z_-]+$`)

type rawEvent struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Camera     string   `json:"camera"`
	Start      int64    `json:"start"`
	End        int64    `json:"end"`
	Detections []string `json:"smartDetectTypes"`
}

func (c *Client) eventPage(ctx context.Context, from, to int64) ([]rawEvent, error) {
	var raw []rawEvent
	q := url.Values{
		"start": {strconv.FormatInt(from, 10)},
		"end":   {strconv.FormatInt(to, 10)},
		"limit": {strconv.Itoa(eventLimit)},
	}
	if err := c.getJSON(ctx, "events", "/proxy/protect/api/events", q, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("events: the answer is not a list")
	}
	return raw, nil
}

// Export writes the full-quality footage between two times to w and returns its size.
func (c *Client) Export(ctx context.Context, cameraID string, startMS, endMS int64, w io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	resp, err := c.get(ctx, "export", "/proxy/protect/api/video/export", url.Values{
		"camera":  {cameraID},
		"channel": {"0"},
		"start":   {strconv.FormatInt(startMS, 10)},
		"end":     {strconv.FormatInt(endMS, 10)},
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if kind != "video/mp4" && kind != "application/octet-stream" {
		return 0, fmt.Errorf("export: %w: %q", ErrNotVideo, kind)
	}
	if resp.ContentLength <= 0 {
		return 0, fmt.Errorf("export: %w: its length is %d", ErrTruncated, resp.ContentLength)
	}
	n, err := io.Copy(w, resp.Body)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return n, fmt.Errorf("export: %w: %d of %d bytes", ErrTruncated, n, resp.ContentLength)
	}
	if err != nil {
		return n, fmt.Errorf("export: %w", err)
	}
	return n, nil
}

func (c *Client) getJSON(ctx context.Context, endpoint, path string, q url.Values, into any) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	resp, err := c.get(ctx, endpoint, path, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON))
	if err != nil {
		return fmt.Errorf("%s: %w", endpoint, err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("%s: %w", endpoint, err)
	}
	return nil
}

// get signs in when needed and returns a 200 answer. A 401 is tried once more with a new session.
func (c *Client) get(ctx context.Context, endpoint, path string, q url.Values) (*http.Response, error) {
	if err := c.login(ctx); err != nil {
		return nil, err
	}
	u := c.cfg.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.do(ctx, endpoint, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			return nil, fmt.Errorf("%s: %w", endpoint, StatusError{resp.StatusCode})
		}
		c.signOut()
		if err := c.login(ctx); err != nil {
			return nil, err
		}
	}
}

func (c *Client) signOut() {
	c.loginMu.Lock()
	c.signedIn = false
	c.loginMu.Unlock()
}

// login signs in unless there is a session. After a rejection it waits longer each time: the
// console locks accounts out after too many attempts.
func (c *Client) login(ctx context.Context) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.signedIn {
		return nil
	}
	if wait := c.notBefore.Sub(c.cfg.Now()); wait > 0 {
		return fmt.Errorf("login: %w (%s left)", ErrLoginBackoff, wait.Round(time.Second))
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"username": c.cfg.Username, "password": c.cfg.Password, "rememberMe": false})
	resp, err := c.do(ctx, "login", http.MethodPost, c.cfg.BaseURL+"/api/auth/login", body)
	if err != nil {
		return err // no answer, so no attempt was counted against the account
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		pause := minLoginPause
		if resp.StatusCode < 500 { // otherwise the console is only starting, and has not looked at the password
			c.loginPause = min(max(2*c.loginPause, minLoginPause), maxLoginPause)
			pause = c.loginPause
		}
		c.notBefore = c.cfg.Now().Add(max(pause, c.retryAfter(resp)))
		return fmt.Errorf("login: %w", StatusError{resp.StatusCode})
	}
	c.signedIn, c.loginPause = true, 0
	return nil
}

// retryAfter is how long the console asks us to wait, in seconds or until a date. We wait an hour at most.
func (c *Client) retryAfter(resp *http.Response) time.Duration {
	v := resp.Header.Get("Retry-After")
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Duration(min(s, int64(maxRetryAfter/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(t.Sub(c.cfg.Now()), maxRetryAfter)
	}
	return 0
}

func (c *Client) do(ctx context.Context, endpoint, method, u string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.mu.Lock()
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	c.mu.Unlock()
	resp, err := c.http.Do(req)
	if err != nil {
		c.cfg.OnRequest(endpoint, 0)
		return nil, fmt.Errorf("%s: %w", endpoint, err)
	}
	c.cfg.OnRequest(endpoint, resp.StatusCode)
	c.mu.Lock()
	if t := resp.Header.Get("X-Updated-CSRF-Token"); t != "" {
		c.csrf = t
	} else if t := resp.Header.Get("X-CSRF-Token"); t != "" {
		c.csrf = t
	}
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		c.serverTime = d
	}
	c.mu.Unlock()
	return resp, nil
}
