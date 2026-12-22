package metrics

import (
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func names(t *testing.T, m *Metrics) []string {
	t.Helper()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range families {
		if name, ours := strings.CutPrefix(f.GetName(), "protect_clips_"); ours {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Alerts and the dashboard use these names.
func TestAllSpecMetricsExist(t *testing.T) {
	m := New()
	m.AddCamera("Yard")
	m.LastSuccess.WithLabelValues("fast").Set(1)
	m.CheckDuration.WithLabelValues("fast").Set(1)
	m.ProtectRequests.WithLabelValues("events", "200").Inc()
	m.EventsSeen.WithLabelValues("Yard", "motion").Inc()
	m.UnknownType.WithLabelValues("new").Inc()
	m.LastEvent.WithLabelValues("Yard").Set(1)
	m.LastVerified.WithLabelValues("Yard").Set(1)
	m.Cameras.WithLabelValues("approved").Set(1)
	m.ArchiveFiles.WithLabelValues("new").Set(1)
	m.ArchiveBytes.WithLabelValues("new").Set(1)
	m.ArchiveOldest.WithLabelValues("new").Set(1)
	m.Purged.WithLabelValues("new").Inc()
	want := []string{
		"archive_bytes", "archive_files", "archive_oldest_timestamp_seconds", "cameras",
		"certificate_expiry_timestamp_seconds", "certificate_match", "check_duration_seconds",
		"downloaded_bytes_total", "downloaded_total", "event_to_verified_seconds", "events_excluded_total",
		"events_seen_total", "export_duration_seconds", "failures_total", "last_event_timestamp_seconds",
		"last_success_timestamp_seconds", "last_verified_timestamp_seconds", "lost", "lowres_total", "missing",
		"never_ended", "oldest_missing_age_seconds", "pcloud_up", "protect_requests_total", "protect_up",
		"purged_total", "short_total", "unknown_type_total", "upload_duration_seconds",
		"uploaded_bytes_total", "uploaded_total", "verified_total",
	}
	if got := names(t, m); !slices.Equal(got, want) {
		t.Errorf("metrics\n got %q\nwant %q", got, want)
	}
	// The reference lists exactly these, and every value of the reason labels.
	raw, err := os.ReadFile("../../docs/reference/metrics.md")
	if err != nil {
		t.Fatal(err)
	}
	var documented []string
	for _, row := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\| (?:gauge|counter|histogram) ").FindAllStringSubmatch(string(raw), -1) {
		documented = append(documented, row[1])
	}
	slices.Sort(documented)
	if !slices.Equal(documented, want) {
		t.Errorf("docs/reference/metrics.md\n has %q\nwant %q", documented, want)
	}
	for stage, reasons := range FailureReasons {
		if row := "| `" + stage + "` | `" + strings.Join(reasons, "`, `") + "` |"; !strings.Contains(string(raw), row) {
			t.Errorf("docs/reference/metrics.md lacks the row %s", row)
		}
	}
	if list := "`" + strings.Join(MissingReasons, "`, `") + "`"; !strings.Contains(string(raw), list) {
		t.Errorf("docs/reference/metrics.md lacks the reasons %s", list)
	}
	if len(want) != 32 {
		t.Errorf("the design lists 32 metrics, not %d", len(want))
	}
}

// increase() misses a counter's first step unless the series was there at 0 before.
func TestSeriesStartAtZero(t *testing.T) {
	m := New()
	for _, check := range []string{"fast", "full", "listing"} {
		if n := testutil.ToFloat64(m.LastSuccess.WithLabelValues(check)); n != 0 {
			t.Errorf("last success of %s = %v", check, n)
		}
	}
	if got := testutil.CollectAndCount(m.EventsExcluded); got != 3 {
		t.Errorf("%d series for excluded events, want 3", got)
	}
	m.AddCamera("Yard")
	if got := testutil.CollectAndCount(m.Missing); got != len(MissingReasons) || got != 7 {
		t.Errorf("%d series for missing, want 7", got)
	}
	if got := testutil.CollectAndCount(m.Failures); got < 10 {
		t.Errorf("only %d series for failures", got)
	}
	m.Missing.WithLabelValues("Yard", "waiting").Set(3)
	m.Verified.WithLabelValues("Yard").Inc()
	m.AddCamera("Yard") // cameras are read again and again
	if testutil.ToFloat64(m.Missing.WithLabelValues("Yard", "waiting")) != 3 || testutil.ToFloat64(m.Verified.WithLabelValues("Yard")) != 1 {
		t.Error("AddCamera reset a value")
	}
}

// A start before the first connection must not look like a changed certificate.
func TestCertificateMatchesUntilProvenOtherwise(t *testing.T) {
	if testutil.ToFloat64(New().CertificateMatch) != 1 {
		t.Error("certificate_match should start at 1")
	}
}

func TestHandler(t *testing.T) {
	m := New()
	m.Missing.WithLabelValues("Yard 🐶", "waiting").Set(2)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{`protect_clips_missing{camera="Yard 🐶",reason="waiting"} 2`, "go_goroutines", "process_start_time_seconds"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in the output", want)
		}
	}
}

func TestLint(t *testing.T) {
	m := New()
	m.AddCamera("Yard")
	problems, err := testutil.GatherAndLint(m.registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s: %s", p.Metric, p.Text)
	}
}
