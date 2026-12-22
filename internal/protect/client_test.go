package protect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUDM is a Protect server: it signs in, sets a session cookie and answers 401 without it.
type fakeUDM struct {
	*httptest.Server
	mu      sync.Mutex
	logins  int
	session string
	paths   []string // every authenticated request, with its query

	login  func(w http.ResponseWriter, r *http.Request) bool // true if it answered
	handle func(w http.ResponseWriter, r *http.Request)
}

func newUDM(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *fakeUDM {
	t.Helper()
	u := &fakeUDM{handle: handle}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(u.serve))
	u.Config.ErrorLog = log.New(io.Discard, "", 0)
	u.StartTLS()
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUDM) serve(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if r.URL.Path == "/api/auth/login" {
		u.logins++
		if u.login != nil && u.login(w, r) {
			return
		}
		var body struct{ Username, Password string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Username != "user" || body.Password != "secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		u.session = "s" + strconv.Itoa(u.logins)
		http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: u.session, Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, "{}")
		return
	}
	c, err := r.Cookie("TOKEN")
	if err != nil || u.session == "" || c.Value != u.session {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	u.paths = append(u.paths, r.URL.Path+"?"+r.URL.RawQuery)
	u.handle(w, r)
}

func (u *fakeUDM) pin() string {
	sum := sha256.Sum256(u.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func (u *fakeUDM) client(t *testing.T, change func(*Config)) *Client {
	t.Helper()
	cfg := Config{BaseURL: u.URL, Username: "user", Password: "secret", CertSHA256: u.pin()}
	if change != nil {
		change(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func ok(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }
}

const twoCameras = `[{"id":"cam1","name":"Front","channels":[{"id":0,"width":1920,"height":1080},{"id":1,"width":640,"height":360}]},
	{"id":"cam2","name":null,"channels":[{"id":1,"width":640,"height":360},{"id":0,"width":2688,"height":1512}]}]`

func TestCameras(t *testing.T) {
	got, err := newUDM(t, ok(twoCameras)).client(t, nil).Cameras(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Camera{{"cam1", "Front", 1920, 1080}, {"cam2", "", 2688, 1512}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Cameras() = %v, want %v", got, want)
	}
}

func TestCertificatePin(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	upper := strings.ToUpper(u.pin())
	var colons []string
	for i := 0; i < len(upper); i += 2 {
		colons = append(colons, upper[i:i+2])
	}
	for _, pin := range []string{u.pin(), upper, strings.Join(colons, ":")} {
		c := u.client(t, func(c *Config) { c.CertSHA256 = pin })
		if _, err := c.Cameras(t.Context()); err != nil {
			t.Errorf("pin %q: %v", pin, err)
		}
		if !c.CertificateExpiry().Equal(u.Certificate().NotAfter) {
			t.Errorf("CertificateExpiry() = %v, want %v", c.CertificateExpiry(), u.Certificate().NotAfter)
		}
	}
	before := u.logins
	var codes []int
	c := u.client(t, func(c *Config) {
		c.CertSHA256 = strings.Repeat("ab", 32)
		c.OnRequest = func(_ string, code int) { codes = append(codes, code) }
	})
	_, err := c.Cameras(t.Context())
	if !errors.Is(err, ErrCertificate) {
		t.Errorf("wrong pin: err = %v, want ErrCertificate", err)
	}
	if err != nil && !strings.Contains(err.Error(), u.pin()) {
		t.Errorf("the error should show the certificate that was presented: %v", err)
	}
	if u.logins != before {
		t.Error("the password was sent to a server with the wrong certificate")
	}
	if fmt.Sprint(codes) != "[0]" {
		t.Errorf("request codes = %v, want [0]", codes)
	}
}

func TestNewRejectsBadPin(t *testing.T) {
	for _, pin := range []string{"", "abcd", strings.Repeat("zz", 32)} {
		if _, err := New(Config{BaseURL: "https://192.0.2.1", CertSHA256: pin}); err == nil {
			t.Errorf("New accepted pin %q", pin)
		}
	}
}

func TestExportSendsExactTimes(t *testing.T) {
	u := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "4")
		fmt.Fprint(w, "clip")
	})
	c := u.client(t, nil)
	for range 2 { // the old tool changed the times when it saw an event again
		var buf bytes.Buffer
		n, err := c.Export(t.Context(), "cam", 1766340263123, 1766340278113, &buf)
		if err != nil || n != 4 || buf.String() != "clip" {
			t.Fatalf("Export() = %d, %v, body %q", n, err, buf.String())
		}
	}
	want := "/proxy/protect/api/video/export?camera=cam&channel=0&end=1766340278113&start=1766340263123"
	if len(u.paths) != 2 {
		t.Fatalf("%d export requests, want 2", len(u.paths))
	}
	for _, p := range u.paths {
		if p != want {
			t.Errorf("request %q\n   want %q", p, want)
		}
	}
}

// Runs the test above, and the one that reads events, in a process with another time zone.
func TestTimesInAnotherZone(t *testing.T) {
	if os.Getenv("TZ") == "America/Los_Angeles" {
		t.Skip("this is the other process")
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^(TestExportSendsExactTimes|TestEventsParses)$")
	cmd.Env = append(os.Environ(), "TZ=America/Los_Angeles")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Count(string(out), "--- PASS") != 2 {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestExportRejects(t *testing.T) {
	send := func(status int, kind, length, body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind)
			if length != "" {
				w.Header().Set("Content-Length", length)
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			if length == "" {
				w.(http.Flusher).Flush() // chunked: no Content-Length
			}
		}
	}
	for name, tt := range map[string]struct {
		handle func(http.ResponseWriter, *http.Request)
		want   error
	}{
		"html":      {send(200, "text/html; charset=utf-8", "6", "<html>"), ErrNotVideo},
		"json":      {send(200, "application/json", "2", "{}"), ErrNotVideo},
		"empty":     {send(200, "video/mp4", "0", ""), ErrTruncated},
		"cut short": {send(200, "video/mp4", "100", "clip"), ErrTruncated},
		"no length": {send(200, "video/mp4", "", "clip"), ErrTruncated},
		"500":       {send(500, "text/plain", "2", "no"), StatusError{500}},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/login", http.StatusFound)
		}, StatusError{302}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newUDM(t, tt.handle).client(t, nil).Export(t.Context(), "cam", 1, 2, &bytes.Buffer{})
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestRelogin(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	c := u.client(t, nil)
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Fatal(err)
	}
	u.session = "expired"
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Fatalf("after the session expired: %v", err)
	}
	if u.logins != 2 {
		t.Errorf("%d logins, want 2", u.logins)
	}

	always := newUDM(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 401) })
	_, err := always.client(t, nil).Cameras(t.Context())
	if !errors.Is(err, StatusError{401}) {
		t.Errorf("err = %v, want StatusError 401", err)
	}
	if len(always.paths) != 2 {
		t.Errorf("%d requests, want one retry", len(always.paths))
	}
}

func TestLoginBackoff(t *testing.T) {
	for name, tt := range map[string]struct {
		login func(http.ResponseWriter, *http.Request) bool
		wait  time.Duration
	}{
		"rejected": {func(w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "no", http.StatusUnauthorized)
			return true
		}, time.Minute},
		"rate limited": {func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", "300")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return true
		}, 5 * time.Minute},
		"rate limited until a date": {func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", time.Unix(1766340000+300, 0).UTC().Format(http.TimeFormat))
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return true
		}, 5 * time.Minute},
		"rate limited until next year": {func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", time.Unix(1797876000, 0).UTC().Format(http.TimeFormat))
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return true
		}, time.Hour},
		"rate limited for years": {func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", "99999999999")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return true
		}, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUDM(t, ok(twoCameras))
			u.login = tt.login
			clk := &clock{time.Unix(1766340000, 0)}
			c := u.client(t, func(c *Config) { c.Now = clk.now })
			_, err := c.Cameras(t.Context())
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("err = %v", err)
			}
			clk.t = clk.t.Add(tt.wait - time.Second)
			if _, err := c.Cameras(t.Context()); !errors.Is(err, ErrLoginBackoff) {
				t.Errorf("err = %v, want ErrLoginBackoff", err)
			}
			if u.logins != 1 {
				t.Errorf("%d logins during the pause, want 1", u.logins)
			}
			clk.t = clk.t.Add(2 * time.Second)
			u.login = nil
			if _, err := c.Cameras(t.Context()); err != nil {
				t.Errorf("after the pause: %v", err)
			}
		})
	}
}

// A password that stays wrong must not be tried every minute for ever.
func TestLoginBackoffGrows(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	u.login = func(w http.ResponseWriter, _ *http.Request) bool { http.Error(w, "no", 403); return true }
	clk := &clock{time.Unix(1766340000, 0)}
	c := u.client(t, func(c *Config) { c.Now = clk.now })
	for range 6 * 60 {
		_, _ = c.Cameras(t.Context())
		clk.t = clk.t.Add(time.Minute)
	}
	if u.logins < 20 || u.logins > 32 {
		t.Errorf("%d logins in 6 hours, want one every 15 min at the end", u.logins)
	}
}

// A login that worked ends the matter.
func TestLoginBackoffStartsAgain(t *testing.T) {
	session := true
	u := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
		if !session {
			http.Error(w, "expired", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, twoCameras)
	})
	refuse := func(w http.ResponseWriter, _ *http.Request) bool { http.Error(w, "no", 403); return true }
	clk := &clock{time.Unix(1766340000, 0)}
	c := u.client(t, func(c *Config) { c.Now = clk.now })
	u.login = refuse
	for range 60 {
		_, _ = c.Cameras(t.Context())
		clk.t = clk.t.Add(time.Minute)
	}
	u.login = nil
	clk.t = clk.t.Add(15 * time.Minute)
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Fatal(err)
	}
	session, u.login = false, refuse
	_, _ = c.Cameras(t.Context())
	session, u.login = true, nil
	clk.t = clk.t.Add(time.Minute)
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Errorf("a minute after a new failure: %v", err)
	}
}

// While the console starts, its web server answers for it. That says nothing about the password, so the
// pause must not grow: clips would wait long after the console is back.
func TestLoginBackoffStaysShortWhileTheConsoleStarts(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	u.login = func(w http.ResponseWriter, _ *http.Request) bool { http.Error(w, "starting", 502); return true }
	clk := &clock{time.Unix(1766340000, 0)}
	c := u.client(t, func(c *Config) { c.Now = clk.now })
	for range 8 {
		_, _ = c.Cameras(t.Context())
		clk.t = clk.t.Add(time.Minute)
	}
	u.login = nil
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Errorf("the console is back: %v", err)
	}
}

func eventJSON(id string, start int64) map[string]any {
	return map[string]any{"id": id, "type": "motion", "camera": "cam1", "start": start, "end": start + 1000, "smartDetectTypes": []string{}}
}

// eventServer answers like Protect: by start time, oldest first, cut off at the limit.
func eventServer(t *testing.T, all []map[string]any) *fakeUDM {
	return newUDM(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		from, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		to, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		out := []map[string]any{}
		for _, e := range all {
			if s := e["start"].(int64); s >= from && s <= to && len(out) < limit {
				out = append(out, e)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

func TestEventsSplitsAtLimit(t *testing.T) {
	base := int64(1766340000000)
	var all []map[string]any
	for i := range 5000 {
		all = append(all, eventJSON(fmt.Sprintf("e%04d", i), base+int64(i)*1000))
	}
	got, err := eventServer(t, all).client(t, nil).Events(t.Context(), time.UnixMilli(base), time.UnixMilli(base+5000*1000))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range got {
		seen[e.ID] = true
	}
	if len(got) != 5000 || len(seen) != 5000 {
		t.Errorf("%d events, %d different, want 5000", len(got), len(seen))
	}
}

func TestEventsLimitInOneSecond(t *testing.T) {
	base := int64(1766340000000)
	var all []map[string]any
	for i := range 2500 {
		all = append(all, eventJSON(fmt.Sprintf("e%04d", i), base+100))
	}
	got, err := eventServer(t, all).client(t, nil).Events(t.Context(), time.UnixMilli(base), time.UnixMilli(base+3600_000))
	if err == nil {
		t.Errorf("got %d events and no error: a cut-off list must be an error", len(got))
	}
}

func TestEventsParses(t *testing.T) {
	body := `[
	 {"id":"0123456789abcdef01234567","type":"smartDetectZone","camera":"cam1","start":1766340263123,"end":1766340278113,"smartDetectTypes":["person","vehicle"]},
	 {"id":"0190a0b0-c0d0-7e00-8f00-000000000001","type":"motion","camera":null,"start":1766340263124,"end":null}]`
	got, err := newUDM(t, ok(body)).client(t, nil).Events(t.Context(), time.UnixMilli(1), time.UnixMilli(2))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{ID:0123456789abcdef01234567 CameraID:cam1 Type:smartDetectZone Detections:[person vehicle] StartMS:1766340263123 EndMS:1766340278113}` +
		` {ID:0190a0b0-c0d0-7e00-8f00-000000000001 CameraID: Type:motion Detections:[] StartMS:1766340263124 EndMS:0}]`
	if s := fmt.Sprintf("%+v", got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

func TestBadAnswersAreErrors(t *testing.T) {
	for name, body := range map[string]string{
		"null":    "null",
		"html":    "<html>",
		"object":  `{"error":"starting"}`,
		"cut off": `[{"id":"a","type":"motion","start":1`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newUDM(t, ok(body)).client(t, nil)
			if got, err := c.Events(t.Context(), time.UnixMilli(1), time.UnixMilli(2)); err == nil {
				t.Errorf("Events() = %v, want an error", got)
			}
		})
	}
	// An empty event list is a quiet day. An empty camera list is Protect still starting.
	c := newUDM(t, ok("[]")).client(t, nil)
	if got, err := c.Events(t.Context(), time.UnixMilli(1), time.UnixMilli(2)); err != nil || len(got) != 0 {
		t.Errorf("Events() = %v, %v, want none", got, err)
	}
	if got, err := c.Cameras(t.Context()); err == nil {
		t.Errorf("Cameras() = %v, want an error", got)
	}
}

// One event we cannot use must be reported, but not hide the others.
func TestOddEvents(t *testing.T) {
	for name, odd := range map[string]string{
		"no id":         `{"type":"motion","start":1,"end":2}`,
		"no start":      `{"id":"a","type":"motion","end":2}`,
		"id with slash": `{"id":"../a","type":"motion","start":1,"end":2}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newUDM(t, ok(`[`+odd+`,{"id":"good","type":"motion","start":1,"end":2}]`)).client(t, nil)
			got, err := c.Events(t.Context(), time.UnixMilli(1), time.UnixMilli(2))
			if !errors.Is(err, ErrOddEvent) || len(got) != 1 || got[0].ID != "good" {
				t.Errorf("Events() = %v, %v, want the good event and ErrOddEvent", got, err)
			}
		})
	}
}

func TestRequestsAreCountedAndServerTimeKept(t *testing.T) {
	var got []string
	u := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", "Sun, 21 Dec 2025 18:04:23 GMT")
		fmt.Fprint(w, twoCameras)
	})
	c := u.client(t, func(c *Config) {
		c.OnRequest = func(e string, code int) { got = append(got, fmt.Sprint(e, " ", code)) }
	})
	if !c.ServerTime().IsZero() {
		t.Error("ServerTime() should be zero before the first answer")
	}
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[login 200 cameras 200]" {
		t.Errorf("requests = %v", got)
	}
	if want := time.Date(2025, 12, 21, 18, 4, 23, 0, time.UTC); !c.ServerTime().Equal(want) {
		t.Errorf("ServerTime() = %v, want %v", c.ServerTime(), want)
	}
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := newUDM(t, ok(twoCameras)).client(t, nil).Cameras(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// Half an answer must never look like a quiet day.
func TestEventsFailsWhenOnePartFails(t *testing.T) {
	base := int64(1766340000000)
	for name, failAt := range map[string]int{"first half": 2, "second half": 3} {
		t.Run(name, func(t *testing.T) {
			n := 0
			u := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
				if n++; n == failAt {
					http.Error(w, "restarting", http.StatusBadGateway)
					return
				}
				var out []map[string]any
				for i := range 2000 {
					if n > 1 && i == 10 {
						break
					}
					out = append(out, eventJSON(fmt.Sprintf("e%d-%d", n, i), base+int64(i)))
				}
				_ = json.NewEncoder(w).Encode(out)
			})
			got, err := u.client(t, nil).Events(t.Context(), time.UnixMilli(base), time.UnixMilli(base+3600_000))
			if !errors.Is(err, StatusError{502}) || got != nil {
				t.Errorf("Events() = %d events, %v, want none and StatusError 502", len(got), err)
			}
		})
	}
}

func TestCutOffAnswer(t *testing.T) {
	c := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, "[]")
	}).client(t, nil)
	if got, err := c.Events(t.Context(), time.UnixMilli(1), time.UnixMilli(2)); err == nil {
		t.Errorf("Events() = %v, want an error", got)
	}
}

func TestCameraWithoutID(t *testing.T) {
	if got, err := newUDM(t, ok(`[{"name":"x"}]`)).client(t, nil).Cameras(t.Context()); err == nil {
		t.Errorf("Cameras() = %v, want an error", got)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestExportCannotWrite(t *testing.T) {
	u := newUDM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "4")
		fmt.Fprint(w, "clip")
	})
	_, err := u.client(t, nil).Export(t.Context(), "cam", 1, 2, fullDisk{})
	if err == nil || errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), "no space left") {
		t.Errorf("err = %v, want the disk error", err)
	}
}

func TestSessionExpiresAndLoginIsRefused(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	c := u.client(t, nil)
	if _, err := c.Cameras(t.Context()); err != nil {
		t.Fatal(err)
	}
	u.session = "expired"
	u.login = func(w http.ResponseWriter, _ *http.Request) bool { http.Error(w, "no", 403); return true }
	if _, err := c.Cameras(t.Context()); !errors.Is(err, StatusError{403}) {
		t.Errorf("err = %v, want StatusError 403", err)
	}
	if _, err := c.Cameras(t.Context()); !errors.Is(err, ErrLoginBackoff) {
		t.Errorf("err = %v, want ErrLoginBackoff", err)
	}
}

// While the console restarts nothing answers. That is no failed login, so the next check may try at once.
func TestNoAnswerIsNoFailedLogin(t *testing.T) {
	u := newUDM(t, ok(twoCameras))
	var codes []int
	c := u.client(t, func(c *Config) { c.OnRequest = func(_ string, code int) { codes = append(codes, code) } })
	u.Close()
	for range 2 {
		if _, err := c.Cameras(t.Context()); err == nil || errors.Is(err, ErrLoginBackoff) {
			t.Errorf("err = %v, want a connection error", err)
		}
	}
	if fmt.Sprint(codes) != "[0 0]" {
		t.Errorf("request codes = %v, want [0 0]", codes)
	}
}

func TestCSRFToken(t *testing.T) {
	var got []string
	u := newUDM(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-CSRF-Token"))
		w.Header().Set("X-Updated-CSRF-Token", "second")
		w.Header().Set("X-CSRF-Token", "first")
		fmt.Fprint(w, twoCameras)
	})
	u.login = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("X-CSRF-Token", "first")
		return false
	}
	c := u.client(t, nil)
	for range 2 {
		if _, err := c.Cameras(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(got) != "[first second]" {
		t.Errorf("tokens = %v, want [first second]", got)
	}
}

func TestBadURL(t *testing.T) {
	c, err := New(Config{BaseURL: "https://bad host", CertSHA256: strings.Repeat("ab", 32)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Cameras(t.Context()); err == nil {
		t.Error("want an error")
	}
}

func TestConnectionDropped(t *testing.T) {
	u := newUDM(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	var last string
	c := u.client(t, func(c *Config) { c.OnRequest = func(e string, code int) { last = fmt.Sprint(e, " ", code) } })
	if _, err := c.Export(t.Context(), "cam", 1, 2, &bytes.Buffer{}); err == nil {
		t.Error("want an error")
	}
	if last != "export 0" {
		t.Errorf("last request = %q, want export 0", last)
	}
}
