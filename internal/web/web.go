// Package web serves metrics, health and status, and takes the accept command.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/metrics"
)

// maxSilence is how long the worker may go without finishing a step, good or bad. Every step has a
// shorter timeout.
const maxSilence = 10 * time.Minute

// Status is the answer of /status.
type Status struct {
	Missing []MissingClip  `json:"missing"`
	Cameras []CameraStatus `json:"cameras"`
}

// MissingClip is a finished event without a verified clip.
type MissingClip struct {
	EventID   string `json:"event_id"`
	Camera    string `json:"camera"`
	Type      string `json:"type"`
	Start     string `json:"start"`
	Seconds   int    `json:"seconds"`
	Reason    string `json:"reason"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error"`
}

// CameraStatus is a camera and whether its clips are saved. Excluded cameras have no name here.
type CameraStatus struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// Heart remembers when the worker last finished a step.
type Heart struct{ last atomic.Int64 }

// Beat records that a step finished.
func (h *Heart) Beat(now time.Time) { h.last.Store(now.UnixNano()) }

func (h *Heart) alive(now time.Time) bool { return now.Sub(time.Unix(0, h.last.Load())) <= maxSilence }

// Public is the handler for the cluster-facing port. Nothing on it changes anything.
func Public(m *metrics.Metrics, h *Heart, status func() Status, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		if !h.alive(now()) {
			http.Error(w, "the worker is stuck", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		s := status()
		if s.Missing == nil {
			s.Missing = []MissingClip{}
		}
		if s.Cameras == nil {
			s.Cameras = []CameraStatus{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
	})
	return mux
}

// Private is the handler for the loopback port. POST /accept takes event_id and reason, and gives up
// on that event.
func Private(accept func(ctx context.Context, eventID, reason string) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /accept", func(w http.ResponseWriter, r *http.Request) {
		id, reason := strings.TrimSpace(r.PostFormValue("event_id")), strings.TrimSpace(r.PostFormValue("reason"))
		if id == "" || reason == "" {
			http.Error(w, "event_id and reason are required", http.StatusBadRequest)
			return
		}
		if err := accept(r.Context(), id, reason); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return mux
}
