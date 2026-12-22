package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
	"github.com/sharkusmanch/protect-clips/internal/metrics"
	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
	"github.com/sharkusmanch/protect-clips/internal/protect"
	"github.com/sharkusmanch/protect-clips/internal/web"
)

var start = time.Date(2025, 12, 21, 18, 0, 0, 0, time.UTC)

type export struct {
	camera     string
	start, end int64
	at         time.Time
}

// rig is a worker with a fake console, a fake archive and a fake clock.
type rig struct {
	t    *testing.T
	w    *Worker
	h    *web.Heart
	m    *metrics.Metrics
	log  *bytes.Buffer
	opt  Options
	now  time.Time
	stop time.Time
	quit context.CancelFunc
	at   map[time.Time]func() // things that happen while the worker sleeps

	// console
	cameras    []protect.Camera
	camerasErr error
	events     []event.Event
	eventsErr  error
	noEvents   bool                           // answers with an empty list
	dayErr     func(from, to time.Time) error // comes with the events, as protect.ErrOddEvent does
	queries    [][2]time.Time
	exports    []export
	footage    func(export) ([]byte, error)
	takes      time.Duration // per export
	queryTakes time.Duration // per event query
	check      func()        // runs at the end of every query and export
	certExpiry time.Time

	// archive
	files    map[string]archive.File
	puts     []string
	deletes  []string
	lost     map[string]string
	lists    int
	inits    int
	cleaned  int
	initErr  error
	listErr  error
	putErr   func(clipname.Name) error
	lostErr  error
	delErr   error
	cleanErr error

	delErrFor   func(path string) error // for both archives
	delTakes    time.Duration
	legacyTakes time.Duration

	// older archive
	legacy        map[string]archive.File
	legacyErr     error
	legacyLists   int
	legacyDeletes []string

	clockOff time.Duration // the console's clock minus ours
	noClock  bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	set := func(ids ...string) map[string]bool {
		m := map[string]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	r := &rig{
		t: t, now: start, log: &bytes.Buffer{}, m: metrics.New(), at: map[time.Time]func(){},
		files: map[string]archive.File{}, lost: map[string]string{}, legacy: map[string]archive.File{},
		cameras: []protect.Camera{
			{ID: "yard", Name: "Yard", Width: 1920, Height: 1080},
			{ID: "bed", Name: "Bedroom", Width: 1920, Height: 1080},
			{ID: "new", Name: "Shed", Width: 1920, Height: 1080},
		},
	}
	r.opt = DefaultOptions()
	r.opt.TempDir = t.TempDir()
	r.opt.Now = func() time.Time { return r.now }
	r.opt.Sleep = r.sleep
	r.opt.Policy = event.Policy{
		Approved: set("yard"), Ignored: set("bed"), ExcludedTypes: set(event.DefaultExcludedTypes...),
		ExcludedDetections: set(event.DefaultExcludedDetections...), KnownTypes: set(event.DefaultKnownTypes...),
	}
	r.restart()
	return r
}

// restart replaces the worker, as a new pod would. The archive stays.
func (r *rig) restart() {
	r.m = metrics.New()
	r.h = &web.Heart{}
	r.w = New(r, store{r}, r.m, r.h, slog.New(slog.NewJSONHandler(r.log, nil)), r.opt)
}

// get asks the real HTTP handler.
func (r *rig) get(path string) string {
	rec := httptest.NewRecorder()
	now := func() time.Time { return r.now }
	web.Public(r.m, r.h, r.w.Status, now).ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Body.String()
}

func (r *rig) spend(d time.Duration) {
	r.now = r.now.Add(d)
	if r.check != nil {
		r.check()
	}
}

func (r *rig) sleep(ctx context.Context, d time.Duration) error {
	if d < 0 {
		r.t.Fatalf("slept %v", d)
	}
	until := r.now.Add(d)
	for _, at := range slices.SortedFunc(maps.Keys(r.at), time.Time.Compare) {
		if !at.After(until) && !at.After(r.stop) {
			r.now = at
			r.at[at]()
			delete(r.at, at)
		}
	}
	if until.After(r.stop) {
		r.now = r.stop
		r.quit()
		return context.Canceled
	}
	r.now = until
	return ctx.Err()
}

// run lets the worker work for d of fake time.
func (r *rig) run(d time.Duration) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	defer cancel()
	r.quit, r.stop = cancel, r.now.Add(d)
	if err := r.w.Run(ctx); !errors.Is(err, context.Canceled) {
		r.t.Fatalf("Run() = %v", err)
	}
	left, err := os.ReadDir(r.opt.TempDir)
	if err != nil || len(left) != 0 {
		r.t.Errorf("temporary files left: %v, %v", left, err)
	}
}

// add adds an event that ended the given time before now.
func (r *rig) add(id string, ended, length time.Duration) event.Event {
	end := r.now.Add(-ended).UnixMilli()
	e := event.Event{ID: id, CameraID: "yard", Type: "smartDetectZone", Detections: []string{"person"}, StartMS: end - length.Milliseconds(), EndMS: end}
	r.events = append(r.events, e)
	return e
}

func (r *rig) set(e event.Event) {
	for i := range r.events {
		if r.events[i].ID == e.ID {
			r.events[i] = e
			return
		}
	}
	r.events = append(r.events, e)
}

func (r *rig) Cameras(context.Context) ([]protect.Camera, error) { return r.cameras, r.camerasErr }

func (r *rig) Events(_ context.Context, from, to time.Time) ([]event.Event, error) {
	r.queries = append(r.queries, [2]time.Time{from, to})
	r.spend(r.queryTakes)
	if r.eventsErr != nil || r.noEvents {
		return nil, r.eventsErr
	}
	var out []event.Event
	for _, e := range r.events {
		if e.StartMS >= from.UnixMilli() && e.StartMS <= to.UnixMilli() {
			out = append(out, e)
		}
	}
	if r.dayErr != nil {
		err := r.dayErr(from, to)
		if err != nil && !errors.Is(err, protect.ErrOddEvent) {
			out = nil
		}
		return out, err
	}
	return out, nil
}

func (r *rig) Export(ctx context.Context, camera string, startMS, endMS int64, w io.Writer) (int64, error) {
	e := export{camera, startMS, endMS, r.now}
	r.exports = append(r.exports, e)
	r.spend(r.takes)
	data, err := mp4test.Build(time.Duration(endMS-startMS)*time.Millisecond+900*time.Millisecond, 1920, 1080, 100), error(nil)
	if r.footage != nil {
		data, err = r.footage(e)
	}
	n, werr := w.Write(data)
	return int64(n), errors.Join(err, werr, ctx.Err())
}

func (r *rig) ServerTime() time.Time {
	if r.noClock {
		return time.Time{}
	}
	return r.now.Add(r.clockOff)
}
func (r *rig) CertificateExpiry() time.Time { return r.certExpiry }

// store is the archive side of the rig.
type store struct{ *rig }

func (s store) Init(context.Context) error { s.inits++; return s.initErr }

func (s store) List(context.Context) ([]archive.File, error) {
	s.lists++
	if s.listErr != nil {
		return nil, s.listErr
	}
	return slices.Collect(maps.Values(s.files)), nil
}

func (s store) Put(ctx context.Context, local string, n clipname.Name) error {
	if err := ctx.Err(); err != nil {
		return archive.StageError{Stage: "upload", Err: err}
	}
	if s.putErr != nil {
		if err := s.putErr(n); err != nil {
			return err
		}
	}
	info, err := os.Stat(local)
	if err != nil {
		return err
	}
	s.puts = append(s.puts, n.Path())
	s.files[n.Path()] = archive.File{Path: n.Path(), Size: info.Size()}
	return nil
}

func (s store) PutLost(_ context.Context, n clipname.Name, reason string) error {
	if s.lostErr != nil {
		return s.lostErr
	}
	n.Lost = true
	s.lost[n.EventID] = reason
	s.files[n.Path()] = archive.File{Path: n.Path(), Size: 100}
	return nil
}

func (s store) Delete(_ context.Context, path string) error {
	if s.delErr != nil {
		return s.delErr
	}
	if s.delErrFor != nil {
		if err := s.delErrFor(path); err != nil {
			return err
		}
	}
	s.spend(s.delTakes)
	s.deletes = append(s.deletes, path)
	delete(s.files, path)
	return nil
}

func (s store) CleanIncoming(_ context.Context, age time.Duration) error {
	if age != 24*time.Hour {
		s.t.Errorf("cleaning uploads older than %v", age)
	}
	s.cleaned++
	if s.cleanErr != nil {
		return s.cleanErr
	}
	return nil
}

// legacyStore is an older archive that is only read and purged.
type legacyStore struct{ *rig }

func (s legacyStore) List(context.Context) ([]archive.File, error) {
	s.legacyLists++
	s.spend(s.legacyTakes)
	if s.legacyErr != nil {
		return nil, s.legacyErr
	}
	return slices.Collect(maps.Values(s.legacy)), nil
}

func (s legacyStore) Delete(_ context.Context, path string) error {
	if s.delErrFor != nil {
		if err := s.delErrFor(path); err != nil {
			return err
		}
	}
	s.spend(s.delTakes)
	s.legacyDeletes = append(s.legacyDeletes, path)
	delete(s.legacy, path)
	return nil
}

func value(c prometheus.Collector) float64 { return testutil.ToFloat64(c) }

func (r *rig) want(what string, got, want any) {
	r.t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func (r *rig) wantMissing(camera, reason string, want int) {
	r.t.Helper()
	r.want("missing "+reason, value(r.m.Missing.WithLabelValues(camera, reason)), want)
}

// saved lists the archive's clips by event ID.
func (r *rig) saved() string {
	var ids []string
	for p := range r.files {
		n, err := clipname.Parse(p)
		if err != nil {
			r.t.Fatal(err)
		}
		id := n.EventID
		if n.Lost {
			id += " lost"
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

func (r *rig) exported(camera string) (n int) {
	for _, e := range r.exports {
		if e.camera == camera {
			n++
		}
	}
	return n
}
