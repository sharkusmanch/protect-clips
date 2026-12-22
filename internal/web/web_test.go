package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/metrics"
)

func get(h http.Handler, method, target string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func public(h *Heart, now func() time.Time) http.Handler {
	return Public(metrics.New(), h, func() Status {
		return Status{Missing: []MissingClip{{
			EventID: "abc", Camera: "Yard", Type: "motion", Start: "2025-12-21T18:04:23Z",
			Reason: "download", LastError: "it broke", Seconds: 15, Attempts: 2,
		}}}
	}, now)
}

func TestLivez(t *testing.T) {
	now := time.Unix(1766340000, 0)
	var h Heart
	handler := public(&h, func() time.Time { return now })
	if got := get(handler, "GET", "/livez", nil).Code; got != 503 {
		t.Errorf("before the first beat: %d, want 503", got)
	}
	h.Beat(now)
	for _, tt := range []struct {
		after time.Duration
		want  int
	}{{0, 200}, {10 * time.Minute, 200}, {10*time.Minute + time.Second, 503}} {
		now = time.Unix(1766340000, 0).Add(tt.after)
		if got := get(handler, "GET", "/livez", nil).Code; got != tt.want {
			t.Errorf("%v after the last beat: %d, want %d", tt.after, got, tt.want)
		}
	}
}

// The public port is reachable from the monitoring namespace, so it must not change anything.
func TestPublicHasNoAccept(t *testing.T) {
	handler := public(&Heart{}, time.Now)
	if got := get(handler, "POST", "/accept", url.Values{"event_id": {"abc"}, "reason": {"x"}}).Code; got != 404 {
		t.Errorf("POST /accept = %d, want 404", got)
	}
	if got := get(handler, "POST", "/status", nil).Code; got != 405 {
		t.Errorf("POST /status = %d, want 405", got)
	}
}

func TestStatusJSON(t *testing.T) {
	rec := get(public(&Heart{}, time.Now), "GET", "/status", nil)
	want := `{"missing":[{"event_id":"abc","camera":"Yard","type":"motion","start":"2025-12-21T18:04:23Z",` +
		`"seconds":15,"reason":"download","attempts":2,"last_error":"it broke"}],"cameras":[]}` + "\n"
	if rec.Body.String() != want || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("got  %s\nwant %s", rec.Body, want)
	}
	empty := Public(metrics.New(), &Heart{}, func() Status { return Status{} }, time.Now)
	if got := get(empty, "GET", "/status", nil).Body.String(); got != `{"missing":[],"cameras":[]}`+"\n" {
		t.Errorf("empty status = %s", got)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	rec := get(public(&Heart{}, time.Now), "GET", "/metrics", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "protect_clips_protect_up 0") {
		t.Errorf("GET /metrics = %d", rec.Code)
	}
}

func TestAccept(t *testing.T) {
	var got []string
	fail := error(nil)
	h := Private(func(_ context.Context, id, reason string) error {
		got = append(got, id+": "+reason)
		return fail
	})
	if rec := get(h, "POST", "/accept", url.Values{"event_id": {"abc"}, "reason": {"camera was offline"}}); rec.Code != 200 {
		t.Errorf("POST /accept = %d %s", rec.Code, rec.Body)
	}
	if len(got) != 1 || got[0] != "abc: camera was offline" {
		t.Errorf("accepted %q", got)
	}
	for _, form := range []url.Values{{"event_id": {"abc"}}, {"reason": {"x"}}, {"event_id": {"abc"}, "reason": {"  "}}} {
		if rec := get(h, "POST", "/accept", form); rec.Code != 400 {
			t.Errorf("%v: %d, want 400", form, rec.Code)
		}
	}
	if rec := get(h, "GET", "/accept?event_id=abc&reason=x", nil); rec.Code != 405 {
		t.Errorf("GET /accept = %d, want 405", rec.Code)
	}
	if len(got) != 1 {
		t.Errorf("accepted %q", got)
	}
	fail = errors.New("no such event")
	if rec := get(h, "POST", "/accept", url.Values{"event_id": {"x"}, "reason": {"x"}}); rec.Code != 422 || !strings.Contains(rec.Body.String(), "no such event") {
		t.Errorf("failed accept = %d %s", rec.Code, rec.Body)
	}
}
