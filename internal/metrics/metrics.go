// Package metrics holds every metric the service exposes. Alerts and the dashboard use their names.
//
// The camera label is the camera's folder name in the archive. Event IDs are never labels: each clip
// would create a new series.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Reasons why an event has no verified clip. Those with a stage of the same name in Failures are set by
// a failed attempt.
const (
	Waiting    = "waiting"
	Download   = "download"
	Short      = "short"
	LowRes     = "lowres"
	Upload     = "upload"
	Verify     = "verify"
	TooLong    = "too_long"
	NeverEnded = "never_ended"
	CameraHeld = "camera_held"
)

// MissingReasons are all values of the reason label of Missing.
var MissingReasons = []string{Waiting, Download, Short, LowRes, Upload, Verify, TooLong, NeverEnded, CameraHeld}

// FailureReasons are the values of the reason label of Failures, by stage.
var FailureReasons = map[string][]string{
	Download: {"certificate", "connection", "disk", "login", "not_video", "status", "timeout", "truncated", "unreadable"},
	Short:    {"short"},
	Upload:   {"rclone", "timeout"},
	Verify:   {"rclone", "timeout"},
}

// The lanes of EventToVerified: an event found soon after it ended, or one found much later.
const (
	Live     = "live"
	Backfill = "backfill"
)

// Metrics has one field per metric.
type Metrics struct {
	registry *prometheus.Registry

	// Is it working?
	LastSuccess       *prometheus.GaugeVec // check
	CheckDuration     *prometheus.GaugeVec // check
	ProtectUp         prometheus.Gauge
	ArchiveUp         prometheus.Gauge
	ProtectRequests   *prometheus.CounterVec // call, code
	CertificateMatch  prometheus.Gauge
	CertificateExpiry prometheus.Gauge

	// Is anything missing?
	Missing          *prometheus.GaugeVec // camera, reason
	OldestMissingAge *prometheus.GaugeVec // camera
	Lost             *prometheus.GaugeVec // camera

	// What happened to each event?
	EventsSeen      *prometheus.CounterVec // camera, type
	EventsExcluded  *prometheus.CounterVec // reason
	Downloaded      *prometheus.CounterVec // camera
	Uploaded        *prometheus.CounterVec // camera
	Verified        *prometheus.CounterVec // camera
	Failures        *prometheus.CounterVec // camera, stage, reason
	DownloadedBytes prometheus.Counter
	UploadedBytes   prometheus.Counter

	// How fast?
	EventToVerified *prometheus.HistogramVec // lane
	ExportDuration  prometheus.Histogram
	UploadDuration  prometheus.Histogram

	// Is the footage good?
	Short       *prometheus.CounterVec // camera
	LowRes      *prometheus.CounterVec // camera
	UnknownType *prometheus.CounterVec // type

	// Cameras and archive
	Cameras       *prometheus.GaugeVec   // state
	LastEvent     *prometheus.GaugeVec   // camera
	LastVerified  *prometheus.GaugeVec   // camera
	ArchiveFiles  *prometheus.GaugeVec   // folder
	ArchiveBytes  *prometheus.GaugeVec   // folder
	ArchiveOldest *prometheus.GaugeVec   // folder
	Purged        *prometheus.CounterVec // folder
}

// New returns the metrics in their own registry, together with the usual Go and process metrics.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := promauto.With(reg)
	const ns = "protect_clips"
	gauge := func(name, help string) prometheus.Gauge {
		return f.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: name, Help: help})
	}
	gauges := func(name, help string, labels ...string) *prometheus.GaugeVec {
		return f.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: name, Help: help}, labels)
	}
	counter := func(name, help string) prometheus.Counter {
		return f.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: name, Help: help})
	}
	counters := func(name, help string, labels ...string) *prometheus.CounterVec {
		return f.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: name, Help: help}, labels)
	}
	seconds := func(name, help string, buckets ...float64) prometheus.HistogramOpts {
		return prometheus.HistogramOpts{Namespace: ns, Name: name, Help: help, Buckets: buckets}
	}
	slow := []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300}

	m := &Metrics{
		registry: reg,

		LastSuccess:       gauges("last_success_timestamp_seconds", "When each check last succeeded, 0 if not since the start.", "check"),
		CheckDuration:     gauges("check_duration_seconds", "How long the last run of each check took.", "check"),
		ProtectUp:         gauge("protect_up", "Whether the last call to Protect worked."),
		ArchiveUp:         gauge("archive_up", "Whether the last call to the archive's remote worked."),
		ProtectRequests:   counters("protect_requests_total", "Requests to Protect by HTTP status; code 0 means no answer.", "call", "code"),
		CertificateMatch:  gauge("certificate_match", "0 when Protect presented a certificate other than the pinned one."),
		CertificateExpiry: gauge("certificate_expiry_timestamp_seconds", "When Protect's certificate expires."),

		Missing:          gauges("missing", "Events without a verified clip, and as lowres those that may still get a better one.", "camera", "reason"),
		OldestMissingAge: gauges("oldest_missing_age_seconds", "Age of the oldest missing clip, without too_long, never_ended, camera_held and lowres.", "camera"),
		Lost:             gauges("lost", "Events recorded in the archive as impossible to save.", "camera"),

		EventsSeen:      counters("events_seen_total", "Wanted events that ended and were not in the archive yet.", "camera", "type"),
		EventsExcluded:  counters("events_excluded_total", "Events left out on purpose.", "reason"),
		Downloaded:      counters("downloaded_total", "Clips downloaded from Protect.", "camera"),
		Uploaded:        counters("uploaded_total", "Clips uploaded to the archive.", "camera"),
		Verified:        counters("verified_total", "Clips that passed every check.", "camera"),
		Failures:        counters("failures_total", "Failed attempts to save a clip.", "camera", "stage", "reason"),
		DownloadedBytes: counter("downloaded_bytes_total", "Bytes downloaded from Protect."),
		UploadedBytes:   counter("uploaded_bytes_total", "Bytes uploaded to the archive."),

		EventToVerified: f.NewHistogramVec(seconds("event_to_verified_seconds",
			"Time from the end of an event to its first verified clip.", 30, 60, 120, 300, 600, 1800, 3600, 14400, 86400), []string{"lane"}),
		ExportDuration: f.NewHistogram(seconds("export_duration_seconds", "Time to download a clip.", slow...)),
		UploadDuration: f.NewHistogram(seconds("upload_duration_seconds", "Time to upload and check a clip.", slow...)),

		Short:       counters("short_total", "Clips saved although shorter than their event.", "camera"),
		LowRes:      counters("lowres_total", "Clips kept in a lower resolution than the camera's.", "camera"),
		UnknownType: counters("unknown_type_total", "Events of a type this version does not know.", "type"),

		Cameras:       gauges("cameras", "Cameras by state; missing ones are approved, but Protect does not list them.", "state"),
		LastEvent:     gauges("last_event_timestamp_seconds", "End of the newest wanted event.", "camera"),
		LastVerified:  gauges("last_verified_timestamp_seconds", "End of the newest event with a verified clip.", "camera"),
		ArchiveFiles:  gauges("archive_files", "Files in the archive.", "folder"),
		ArchiveBytes:  gauges("archive_bytes", "Size of the archive.", "folder"),
		ArchiveOldest: gauges("archive_oldest_timestamp_seconds", "Start of the oldest event in the archive.", "folder"),
		Purged:        counters("purged_total", "Clips deleted because of their age.", "folder"),
	}
	m.CertificateMatch.Set(1) // until a connection proves otherwise
	for _, check := range []string{"fast", "full", "listing"} {
		m.LastSuccess.WithLabelValues(check)
	}
	for _, reason := range []string{"camera", "event_type", "detection_type", "no_camera"} {
		m.EventsExcluded.WithLabelValues(reason)
	}
	for _, lane := range []string{Live, Backfill} {
		m.EventToVerified.WithLabelValues(lane)
	}
	return m
}

// AddCamera creates a camera's series at 0, so that increase() sees the first step. It leaves
// existing values alone.
func (m *Metrics) AddCamera(camera string) {
	for _, reason := range MissingReasons {
		m.Missing.WithLabelValues(camera, reason)
	}
	for stage, reasons := range FailureReasons {
		for _, reason := range reasons {
			m.Failures.WithLabelValues(camera, stage, reason)
		}
	}
	for _, g := range []*prometheus.GaugeVec{m.OldestMissingAge, m.Lost} {
		g.WithLabelValues(camera)
	}
	for _, c := range []*prometheus.CounterVec{m.Downloaded, m.Uploaded, m.Verified, m.Short, m.LowRes} {
		c.WithLabelValues(camera)
	}
}

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}
