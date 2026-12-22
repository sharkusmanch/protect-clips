// Package worker compares Protect's finished events with the clips in the archive and saves the
// difference, one clip at a time.
//
// The archive's file names are the only state that survives a restart. An error, a partial answer or an
// empty list is never taken as "nothing to do", and never removes an event from the missing ones.
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
	"github.com/sharkusmanch/protect-clips/internal/metrics"
	"github.com/sharkusmanch/protect-clips/internal/protect"
	"github.com/sharkusmanch/protect-clips/internal/web"
)

// Source is the console, as in protect.Client.
type Source interface {
	Cameras(ctx context.Context) ([]protect.Camera, error)
	Events(ctx context.Context, from, to time.Time) ([]event.Event, error)
	Export(ctx context.Context, cameraID string, startMS, endMS int64, w io.Writer) (int64, error)
	ServerTime() time.Time
	CertificateExpiry() time.Time
}

// Store is the archive, as in archive.Rclone.
type Store interface {
	Init(ctx context.Context) error
	List(ctx context.Context) ([]archive.File, error)
	Put(ctx context.Context, local string, n clipname.Name) error
	PutLost(ctx context.Context, n clipname.Name, reason string) error
	Delete(ctx context.Context, path string) error
	CleanIncoming(ctx context.Context, olderThan time.Duration) error
}

// Options are the limits and intervals.
type Options struct {
	Policy      event.Policy
	MaxLength   time.Duration // longer events are not fetched
	Settle      time.Duration // from an event's end to its export
	FastEvery   time.Duration
	FastWindow  time.Duration // events are listed by their start, so this must exceed MaxLength
	FullEvery   time.Duration
	FullDays    int
	ListEvery   time.Duration
	ExportEvery time.Duration // the rate limit
	TempDir     string
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

// DefaultOptions returns everything but the policy.
func DefaultOptions() Options {
	return Options{
		MaxLength: 15 * time.Minute, Settle: 10 * time.Second,
		FastEvery: time.Minute, FastWindow: 6 * time.Hour,
		FullEvery: 6 * time.Hour, FullDays: 31,
		ListEvery: time.Hour, ExportEvery: 6 * time.Second,
		TempDir: os.TempDir(), Now: time.Now, Sleep: sleep,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return ctx.Err()
	}
}

const (
	retryEvery   = time.Minute     // a failed listing
	fullRetry    = 5 * time.Minute // a failed full check
	camerasEvery = 10 * time.Minute
	cleanEvery   = 24 * time.Hour
	incomingAge  = 24 * time.Hour
	dayPause     = time.Second      // between the queries of a full check
	ahead        = 10 * time.Minute // the console's clock may be ahead of ours

	neverEndedAfter = time.Hour
	footageAge      = 29 * 24 * time.Hour // Protect keeps full quality about this long
	expireAfter     = 24 * time.Hour      // at least this long is an event tried before it expires

	folder     = "new" // the archive this service writes, in metrics
	tempPrefix = "clip-"
)

// clip is a finished event without a verified clip.
type clip struct {
	event      event.Event
	firstSeen  time.Time
	reason     string
	attempts   int
	lastError  string
	nextTry    time.Time
	shortSince time.Time // when the footage was first found to be too short
}

// saved is what the archive has about an event.
type saved struct {
	camera  string
	seconds int
	lost    bool             // a record that there is no footage, instead of a clip
	files   map[string]int64 // sizes by path; more than one if an older version could not be removed
}

// Worker does everything in the goroutine that calls Run. Status and Accept may be called from others.
type Worker struct {
	src   Source
	store Store
	m     *metrics.Metrics
	heart *web.Heart
	log   *slog.Logger
	opt   Options

	// Used only by Run.
	nextList, nextCameras, nextFast, nextFull, nextClean, nextExport time.Time

	protectOK bool // the last event query worked
	pcloudOK  bool // the last call to the archive worked
	counted   map[string]counted

	mu      sync.Mutex // guards the rest, which only Run and Accept change
	listed  bool       // a listing has been accepted, so we know what is saved
	cameras map[string]camera
	labels  map[string]*label // by name, every one used so far
	missing map[string]*clip
	open    map[string]event.Event
	saved   map[string]saved
	files   int
	bytes   int64
	oldest  int64 // epoch ms
}

type camera struct {
	name   string // its folder name, also used as label
	state  string
	pixels int
}

// counted is an event that is in the counters already.
type counted struct {
	as      event.Decision
	startMS int64
}

// label is a camera's name in metrics. The times are ends of events in epoch ms.
type label struct{ lastEvent, lastVerified int64 }

// New returns a worker that has not started yet.
func New(src Source, store Store, m *metrics.Metrics, heart *web.Heart, log *slog.Logger, opt Options) *Worker {
	w := &Worker{
		src: src, store: store, m: m, heart: heart, log: log, opt: opt,
		counted: map[string]counted{}, labels: map[string]*label{}, missing: map[string]*clip{},
		open: map[string]event.Event{}, saved: map[string]saved{},
	}
	w.beat()
	return w
}

func (w *Worker) beat() { w.heart.Beat(w.opt.Now()) }

// Run works until the context ends.
func (w *Worker) Run(ctx context.Context) error {
	w.removeTempFiles()
	for {
		w.round(ctx)
		w.beat()
		if err := w.opt.Sleep(ctx, w.idle()); err != nil {
			return err
		}
	}
}

// removeTempFiles removes what a crashed container left on the volume.
func (w *Worker) removeTempFiles() {
	old, _ := filepath.Glob(filepath.Join(w.opt.TempDir, tempPrefix+"*"))
	for _, p := range old {
		_ = os.Remove(p)
	}
}

// round runs the checks that are due and then saves at most one clip, so that a long backfill never
// delays the next check.
func (w *Worker) round(ctx context.Context) {
	defer w.publish()
	if w.due(w.nextList) {
		w.nextList = w.opt.Now().Add(retryEvery)
		if w.check(ctx, "listing", w.list) {
			w.nextList = w.opt.Now().Add(w.opt.ListEvery)
		}
	}
	if !w.listed {
		return // everything would look missing
	}
	if w.due(w.nextFast) {
		w.nextFast = w.opt.Now().Add(w.opt.FastEvery)
		w.check(ctx, "fast", w.fast)
	}
	if w.protectOK && w.due(w.nextFull) {
		w.nextFull = w.opt.Now().Add(fullRetry)
		if w.check(ctx, "full", w.full) {
			w.nextFull = w.opt.Now().Add(w.opt.FullEvery)
		}
	}
	if w.due(w.nextClean) {
		w.nextClean = w.opt.Now().Add(cleanEvery)
		if err := w.store.CleanIncoming(ctx, incomingAge); err != nil && ctx.Err() == nil {
			w.log.Warn("could not remove abandoned uploads", "error", err)
		}
		w.beat()
	}
	if w.canSave() && w.due(w.nextExport) {
		if c := w.newestDue(); c != nil {
			w.publish() // a clip can take minutes
			w.save(ctx, c)
		}
	}
}

func (w *Worker) due(t time.Time) bool { return !w.opt.Now().Before(t) }

// canSave is false while either side is down: a clip would only use up its retries.
func (w *Worker) canSave() bool { return w.listed && w.protectOK && w.pcloudOK }

// idle is the time until something is due.
func (w *Worker) idle() time.Duration {
	next := w.nextList
	earlier := func(t time.Time) {
		if t.Before(next) {
			next = t
		}
	}
	if w.listed {
		earlier(w.nextFast)
		earlier(w.nextClean)
		if w.protectOK {
			earlier(w.nextFull)
		}
	}
	if w.canSave() {
		w.mu.Lock()
		for _, c := range w.missing {
			if !c.skipped() {
				earlier(later(c.nextTry, w.nextExport))
			}
		}
		w.mu.Unlock()
	}
	return max(0, next.Sub(w.opt.Now()))
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// check runs one check and records how it went.
func (w *Worker) check(ctx context.Context, name string, f func(context.Context) error) bool {
	begin := w.opt.Now()
	err := f(ctx)
	w.beat()
	if ctx.Err() != nil {
		return false
	}
	w.m.CheckDuration.WithLabelValues(name).Set(w.opt.Now().Sub(begin).Seconds())
	if err != nil {
		w.log.Error("check failed", "check", name, "error", err)
		return false
	}
	w.m.LastSuccess.WithLabelValues(name).Set(unix(w.opt.Now()))
	return true
}

// list replaces what we know about the archive.
func (w *Worker) list(ctx context.Context) error {
	if !w.listed {
		if err := w.pcloud(w.store.Init(ctx)); err != nil {
			return err
		}
	}
	files, err := w.store.List(ctx)
	if w.pcloud(err) != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.listed && len(files)*100 < w.files*95 {
		return fmt.Errorf("the archive went from %d to %d files: not believed, restart to accept it", w.files, len(files))
	}
	w.saved, w.files, w.bytes, w.oldest = map[string]saved{}, 0, 0, 0
	var strange []string
	for _, f := range files {
		n, err := clipname.Parse(f.Path)
		if err != nil {
			strange = append(strange, f.Path)
			w.files++
			w.bytes += f.Size
			continue
		}
		w.addFile(n, f.Path, f.Size)
	}
	if len(strange) > 0 {
		w.log.Warn("files in the archive that are not clips", "count", len(strange), "first", strange[0])
	}
	for id, c := range w.missing {
		if s, ok := w.saved[id]; ok && s.seconds >= c.event.Seconds() {
			delete(w.missing, id)
		}
	}
	w.listed = true
	return nil
}

// addFile records a file in the archive. The caller holds mu.
func (w *Worker) addFile(n clipname.Name, path string, size int64) {
	s, known := w.saved[n.EventID]
	if !known {
		s.files = map[string]int64{}
	}
	if !known || n.Seconds > s.seconds || n.Seconds == s.seconds && s.lost {
		s.camera, s.seconds, s.lost = n.Camera, n.Seconds, n.Lost
	}
	s.files[path] = size
	w.saved[n.EventID] = s
	w.files++
	w.bytes += size
	if w.oldest == 0 || n.StartMS < w.oldest {
		w.oldest = n.StartMS
	}
	if l := w.label(n.Camera); !n.Lost {
		l.lastVerified = max(l.lastVerified, n.StartMS+int64(n.Seconds)*1000)
	}
}

// fast looks for events of the last hours.
func (w *Worker) fast(ctx context.Context) error {
	var camerasErr error
	if w.due(w.nextCameras) {
		if camerasErr = w.readCameras(ctx); camerasErr == nil {
			w.nextCameras = w.opt.Now().Add(camerasEvery)
		} else if w.cameras == nil {
			w.protectOK = false
			return camerasErr
		} // otherwise the names we have will do, but the check is not a good one
	}
	now := w.opt.Now()
	events, err := w.src.Events(ctx, now.Add(-w.opt.FastWindow), now.Add(ahead))
	w.protectOK = w.protect(err) == nil
	w.observe(events)
	return errors.Join(camerasErr, err)
}

// full looks for events of the last weeks, one day per query, newest first.
func (w *Worker) full(ctx context.Context) error {
	now := w.opt.Now()
	seen := map[string]bool{}
	for day := range w.opt.FullDays {
		from, to := now.Add(-time.Duration(day+1)*24*time.Hour), now.Add(-time.Duration(day)*24*time.Hour)
		if day == 0 {
			to = to.Add(ahead)
		} else if err := w.opt.Sleep(ctx, dayPause); err != nil {
			return err
		}
		events, err := w.src.Events(ctx, from, to)
		w.protectOK = w.protect(err) == nil
		if err != nil {
			return err
		}
		w.observe(events)
		for _, e := range events {
			seen[e.ID] = true
		}
		w.publish()
		w.beat()
	}
	w.mu.Lock()
	for id := range w.open {
		if !seen[id] {
			delete(w.open, id)
		}
	}
	w.mu.Unlock()
	// Not by absence: Protect may list nothing for a while and then everything again.
	for id, c := range w.counted {
		if now.Sub(time.UnixMilli(c.startMS)) > time.Duration(w.opt.FullDays+1)*24*time.Hour {
			delete(w.counted, id)
		}
	}
	w.expire(ctx)
	return nil
}

func (w *Worker) readCameras(ctx context.Context) error {
	list, err := w.src.Cameras(ctx)
	if w.protect(err) != nil {
		return err
	}
	cameras, states := map[string]camera{}, map[string]int{"approved": 0, "excluded": 0, "held": 0}
	for _, c := range list {
		v := camera{name: clipname.Folder(c.Name), state: "held", pixels: c.Width * c.Height}
		if c.Name == "" {
			v.name = clipname.Folder(c.ID)
		}
		switch {
		case w.opt.Policy.Ignored[c.ID]:
			v = camera{state: "excluded"} // never named
		case w.opt.Policy.Approved[c.ID]:
			v.state = "approved"
		}
		cameras[c.ID] = v
		states[v.state]++
	}
	for state, n := range states {
		w.m.Cameras.WithLabelValues(state).Set(float64(n))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cameras = cameras
	for id, c := range cameras {
		if c.state != "excluded" {
			w.name(id)
		}
	}
	return nil
}

// name returns a camera's name for labels, logs and folders. The caller holds mu.
func (w *Worker) name(id string) string {
	name := w.cameras[id].name
	if name == "" {
		name = clipname.Folder(id) // Protect no longer lists it
	}
	w.label(name)
	return name
}

// label returns a name's label, with all its series. The caller holds mu.
func (w *Worker) label(name string) *label {
	if w.labels[name] == nil {
		w.labels[name] = &label{}
		w.m.AddCamera(name)
	}
	return w.labels[name]
}

// observe takes in events from Protect. Only what Protect says about an event changes its state: an
// event that is not in the list stays as it is.
func (w *Worker) observe(events []event.Event) {
	now := w.opt.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range events {
		d := w.opt.Policy.Decide(e)
		if d != event.Want && d != event.Held {
			w.count(e, d)
			delete(w.missing, e.ID)
			delete(w.open, e.ID)
			continue
		}
		if e.EndMS == 0 {
			w.open[e.ID] = e
			continue
		}
		delete(w.open, e.ID)
		if now.Sub(time.UnixMilli(e.EndMS)) < w.opt.Settle {
			continue
		}
		w.count(e, d)
		if d == event.Want {
			l := w.label(w.name(e.CameraID))
			l.lastEvent = max(l.lastEvent, e.EndMS)
		}
		if s, ok := w.saved[e.ID]; ok && s.seconds >= e.Seconds() {
			continue
		}
		c := w.missing[e.ID]
		if c == nil {
			c = &clip{firstSeen: now, reason: metrics.Waiting}
			w.missing[e.ID] = c
		} else if c.event.StartMS != e.StartMS || c.event.EndMS != e.EndMS {
			c.nextTry, c.shortSince = time.Time{}, time.Time{}
		}
		c.event = e
		switch {
		case d == event.Held:
			c.reason = metrics.CameraHeld
		case time.Duration(e.EndMS-e.StartMS)*time.Millisecond > w.opt.MaxLength:
			c.reason = metrics.TooLong
		case c.skipped():
			c.reason = metrics.Waiting
		}
	}
}

// count counts an event once per decision. The caller holds mu.
func (w *Worker) count(e event.Event, d event.Decision) {
	if w.counted[e.ID].as == d {
		return
	}
	w.counted[e.ID] = counted{d, e.StartMS}
	switch d {
	case event.Held:
	case event.Want:
		name := w.name(e.CameraID)
		w.m.EventsSeen.WithLabelValues(name, e.Type).Inc()
		if w.opt.Policy.Unknown(e) {
			w.m.UnknownType.WithLabelValues(e.Type).Inc()
			w.log.Warn("unknown event type, saving it anyway", "event_id", e.ID, "camera", name, "type", e.Type)
		}
	default:
		w.m.EventsExcluded.WithLabelValues(string(d)).Inc()
	}
}

// skipped reports a clip that is not fetched until someone changes the configuration.
func (c *clip) skipped() bool { return c.reason == metrics.TooLong || c.reason == metrics.CameraHeld }

// protect records whether a call to Protect worked, and returns its error.
func (w *Worker) protect(err error) error {
	if t := w.src.CertificateExpiry(); !t.IsZero() {
		w.m.CertificateExpiry.Set(unix(t))
	}
	w.m.ProtectUp.Set(boolean(err == nil))
	if err == nil {
		w.m.CertificateMatch.Set(1)
	} else if errors.Is(err, protect.ErrCertificate) {
		w.m.CertificateMatch.Set(0)
	}
	return err
}

// pcloud records whether a call to the archive worked, and returns its error.
func (w *Worker) pcloud(err error) error {
	w.pcloudOK = err == nil
	w.m.PCloudUp.Set(boolean(err == nil))
	return err
}

// publish updates the metrics that show the current state.
func (w *Worker) publish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.publishLocked()
}

func (w *Worker) publishLocked() {
	now := w.opt.Now()
	type key struct{ camera, reason string }
	missing, age, never, lost := map[key]int{}, map[string]time.Duration{}, map[string]int{}, map[string]int{}
	for _, c := range w.missing {
		cam := w.name(c.event.CameraID)
		missing[key{cam, c.reason}]++
		if !c.skipped() {
			age[cam] = max(age[cam], now.Sub(c.since()))
		}
	}
	for _, e := range w.open {
		if now.Sub(time.UnixMilli(e.StartMS)) > neverEndedAfter {
			never[w.name(e.CameraID)]++
		}
	}
	for _, s := range w.saved {
		if s.lost {
			lost[s.camera]++
		}
	}
	for cam, l := range w.labels {
		for _, reason := range metrics.MissingReasons {
			w.m.Missing.WithLabelValues(cam, reason).Set(float64(missing[key{cam, reason}]))
		}
		w.m.OldestMissingAge.WithLabelValues(cam).Set(age[cam].Seconds())
		w.m.NeverEnded.WithLabelValues(cam).Set(float64(never[cam]))
		w.m.Lost.WithLabelValues(cam).Set(float64(lost[cam]))
		if l.lastEvent > 0 {
			w.m.LastEvent.WithLabelValues(cam).Set(float64(l.lastEvent) / 1000)
		}
		if l.lastVerified > 0 {
			w.m.LastVerified.WithLabelValues(cam).Set(float64(l.lastVerified) / 1000)
		}
	}
	if w.listed {
		w.m.ArchiveFiles.WithLabelValues(folder).Set(float64(w.files))
		w.m.ArchiveBytes.WithLabelValues(folder).Set(float64(w.bytes))
		if w.oldest > 0 {
			w.m.ArchiveOldest.WithLabelValues(folder).Set(float64(w.oldest) / 1000)
		}
	}
}

// since is when we could first have saved the clip: a backfill of old events is not late.
func (c *clip) since() time.Time { return later(time.UnixMilli(c.event.EndMS), c.firstSeen) }

// Status lists the missing clips, oldest first, and the cameras.
func (w *Worker) Status() web.Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	var s web.Status
	for _, c := range w.missing {
		s.Missing = append(s.Missing, web.MissingClip{
			EventID: c.event.ID, Camera: w.name(c.event.CameraID), Type: clipname.Kind(c.event),
			Start:   time.UnixMilli(c.event.StartMS).UTC().Format(time.RFC3339),
			Seconds: c.event.Seconds(), Reason: c.reason, Attempts: c.attempts, LastError: c.lastError,
		})
	}
	sort.Slice(s.Missing, func(i, j int) bool {
		a, b := s.Missing[i], s.Missing[j]
		return a.Start < b.Start || a.Start == b.Start && a.EventID < b.EventID
	})
	for id, c := range w.cameras {
		s.Cameras = append(s.Cameras, web.CameraStatus{ID: id, Name: c.name, State: c.state})
	}
	sort.Slice(s.Cameras, func(i, j int) bool { return s.Cameras[i].ID < s.Cameras[j].ID })
	return s
}

func unix(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

func boolean(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
