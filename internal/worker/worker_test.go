package worker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
	"github.com/sharkusmanch/protect-clips/internal/protect"
)

const (
	minute = time.Minute
	hour   = time.Hour
	day    = 24 * time.Hour
	length = 15 * time.Second

	firstFull = 30 * time.Second // the pauses in the full check that comes before the first clip
)

func TestSavesNewEvent(t *testing.T) {
	r := newRig(t)
	r.run(minute)
	r.want("exports without events", len(r.exports), 0)
	// It ends 9 s before the next check, so only the check after that may fetch it.
	r.now = start.Add(minute)
	e := r.add("a", -51*time.Second, length)
	r.run(minute + time.Second)
	r.want("exports 9 s after the end", len(r.exports), 0)
	r.run(minute)
	r.want("exports", len(r.exports), 1)
	n := clipname.Name{Camera: "Yard", StartMS: e.StartMS, Seconds: 15, Kind: "smartDetectZone (person)", EventID: "a"}
	r.want("uploads", r.puts, []string{n.Path()})
	r.want("verified_total", value(r.m.Verified.WithLabelValues("Yard")), 1)
	r.want("downloaded_total", value(r.m.Downloaded.WithLabelValues("Yard")), 1)
	r.want("uploaded_total", value(r.m.Uploaded.WithLabelValues("Yard")), 1)
	r.want("events_seen_total", value(r.m.EventsSeen.WithLabelValues("Yard", "smartDetectZone")), 1)
	r.want("missing series with a value", testutil.CollectAndCount(r.m.Missing), 18) // approved and held camera
	r.wantMissing("Yard", "waiting", 0)
	r.want("downloaded bytes", value(r.m.DownloadedBytes) > 100, true)
	r.want("uploaded bytes", value(r.m.UploadedBytes), value(r.m.DownloadedBytes))
	r.want("last event", value(r.m.LastEvent.WithLabelValues("Yard")), float64(e.EndMS)/1000)
	r.want("last verified", value(r.m.LastVerified.WithLabelValues("Yard")), float64(e.StartMS/1000+15))
	r.want("archive files", value(r.m.ArchiveFiles.WithLabelValues("new")), 1)
}

func TestRepeatedEventFetchedOnce(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.run(10 * minute)
	r.want("exports", r.exports, []export{{"yard", e.StartMS, e.EndMS, start.Add(firstFull)}})
	r.want("events_seen_total", value(r.m.EventsSeen.WithLabelValues("Yard", "smartDetectZone")), 1)
	// The archive is the only memory: a new pod knows it too.
	r.restart()
	r.run(10 * minute)
	r.want("exports after a restart", len(r.exports), 1)
	r.wantMissing("Yard", "waiting", 0)
}

func TestGrowingEvent(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.run(2 * minute)
	old := r.puts[0]
	shorter := e
	shorter.EndMS -= 5000
	r.set(shorter)
	r.run(2 * minute)
	r.want("exports after a shorter end", len(r.exports), 1)

	grown := e
	grown.EndMS = e.StartMS + 40_000
	r.set(grown)
	r.footage = func(export) ([]byte, error) { return nil, errors.New("busy") }
	r.run(90 * time.Second)
	r.want("files while the longer one fails", r.files[old].Path, old)
	r.want("deletes", len(r.deletes), 0)
	r.footage = nil
	r.run(5 * minute)
	r.want("deletes", r.deletes, []string{old})
	r.want("saved", r.saved(), "a")
	r.want("seconds", strings.Contains(r.puts[1], " 40s "), true)
	r.want("archive files", value(r.m.ArchiveFiles.WithLabelValues("new")), 1)
	r.want("archive bytes", value(r.m.ArchiveBytes.WithLabelValues("new")), r.files[r.puts[1]].Size)
}

// Failing to remove the shorter version only leaves an extra file.
func TestGrowingEventCannotDeleteOld(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.run(2 * minute)
	e.EndMS += 20_000
	r.set(e)
	r.delErr = errors.New("busy")
	r.run(10 * minute)
	r.want("exports", len(r.exports), 2)
	r.want("saved", r.saved(), "a,a")
	r.wantMissing("Yard", "waiting", 0)
	r.restart()
	r.run(10 * minute)
	r.want("exports after a restart", len(r.exports), 2)
}

func TestNothingBeforeFirstListing(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.listErr = errors.New("the archive is down")
	r.run(10 * minute)
	r.want("event queries", len(r.queries), 0)
	r.want("exports", len(r.exports), 0)
	r.want("archive_up", value(r.m.ArchiveUp), 0)
	r.want("listing success", value(r.m.LastSuccess.WithLabelValues("listing")), 0)
	r.want("attempts, one a minute", r.lists, 11)
	r.listErr = nil
	r.run(2 * minute)
	r.want("saved", r.saved(), "a")
	r.want("archive_up", value(r.m.ArchiveUp), 1)
}

func TestFolderCannotBeCreated(t *testing.T) {
	r := newRig(t)
	r.initErr = errors.New("no such remote")
	r.run(3 * minute)
	r.want("listings", r.lists, 0)
	r.want("archive_up", value(r.m.ArchiveUp), 0)
	r.initErr = nil
	r.run(3 * hour)
	r.want("folder created", r.inits, 5) // four failures, then once
}

func (r *rig) fill(n int) {
	clear(r.files)
	for i := range n {
		p := clipname.Name{Camera: "Yard", StartMS: start.Add(-time.Duration(i) * 30 * minute).UnixMilli(), Seconds: 15, Kind: "motion", EventID: fmt.Sprint("old", i)}.Path()
		r.files[p] = archive.File{Path: p, Size: 10}
	}
}

func TestListingShrinks(t *testing.T) {
	r := newRig(t)
	r.fill(1000)
	last := start.Add(-999 * 30 * minute).UnixMilli()
	r.set(event.Event{ID: "old999", CameraID: "yard", Type: "motion", StartMS: last, EndMS: last + 15000})
	r.run(minute)
	r.want("files", value(r.m.ArchiveFiles.WithLabelValues("new")), 1000)
	r.want("bytes", value(r.m.ArchiveBytes.WithLabelValues("new")), 10000)
	r.want("oldest", value(r.m.ArchiveOldest.WithLabelValues("new")), float64(start.Add(-999*30*minute).Unix()))
	good := value(r.m.LastSuccess.WithLabelValues("listing"))

	// Its clip is gone from the listing, but the listing is not to be believed.
	r.fill(940)
	r.run(2 * hour)
	r.want("last good listing", value(r.m.LastSuccess.WithLabelValues("listing")), good)
	r.want("exports", len(r.exports), 0)
	r.want("files", value(r.m.ArchiveFiles.WithLabelValues("new")), 1000)
	r.want("archive_up", value(r.m.ArchiveUp), 1)

	r.fill(951)
	r.run(2 * minute)
	r.want("accepted", value(r.m.LastSuccess.WithLabelValues("listing")) > good, true)
	r.run(6 * hour)
	r.want("fetched again", r.exported("yard"), 1)
}

func TestListedClipIsNoLongerMissing(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.putErr = func(n clipname.Name) error { // it arrived, but the answer was lost
		r.files[n.Path()] = archive.File{Path: n.Path(), Size: 1}
		return archive.StageError{Stage: "upload", Err: errors.New("timeout")}
	}
	r.run(3 * minute)
	r.want("exports", r.exports, []export{{"yard", e.StartMS, e.EndMS, start.Add(firstFull)}})
	r.wantMissing("Yard", "upload", 0)
}

func TestStrangeFilesAreReported(t *testing.T) {
	r := newRig(t)
	r.files["notes.txt"] = archive.File{Path: "notes.txt", Size: 1}
	r.run(minute)
	r.want("listing works", value(r.m.LastSuccess.WithLabelValues("listing")) > 0, true)
	r.want("logged", strings.Contains(r.log.String(), "notes.txt"), true)
}

func TestEmptyOrFailedEventListKeepsMissing(t *testing.T) {
	for name, breakIt := range map[string]func(*rig){
		"empty": func(r *rig) { r.noEvents = true },
		"error": func(r *rig) { r.eventsErr = protect.StatusError{Code: 502} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.add("a", minute, length)
			r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
			r.run(30 * time.Second)
			r.wantMissing("Yard", "download", 1)
			breakIt(r)
			r.run(12 * hour)
			r.wantMissing("Yard", "download", 1)
			r.want("status", len(r.w.Status().Missing), 1)
		})
	}
}

// While Protect is down, clips must not use up their retries or add to its load.
func TestNoExportsWhileProtectIsDown(t *testing.T) {
	r := newRig(t)
	for i := range 20 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	r.run(30 * time.Second)
	before := len(r.exports)
	r.eventsErr = errors.New("connection refused")
	r.footage = func(export) ([]byte, error) { return nil, errors.New("connection refused") }
	r.run(2 * hour)
	r.want("protect_up", value(r.m.ProtectUp), 0)
	r.want("exports before the outage was noticed", len(r.exports)-before <= 10, true)
	good := value(r.m.LastSuccess.WithLabelValues("fast"))
	r.eventsErr, r.footage = nil, nil
	r.run(5 * minute)
	r.want("saved", len(r.files), 20)
	r.want("protect_up", value(r.m.ProtectUp), 1)
	r.want("fast check", value(r.m.LastSuccess.WithLabelValues("fast")) > good, true)
}

func TestFullCheckFailsPartWay(t *testing.T) {
	r := newRig(t)
	r.add("a", 2*day, length)
	r.run(minute)
	first := value(r.m.LastSuccess.WithLabelValues("full"))
	r.want("queries: 1 fast, 31 full, 1 fast", len(r.queries), 33)
	for i, q := range r.queries[1:32] {
		if want := start.Add(-time.Duration(i+1) * day); q[0].Sub(want).Abs() > minute {
			t.Errorf("day %d starts at %v, want %v", i, q[0], want)
		}
	}
	r.want("time covered once", r.queries[2][1], r.queries[1][0])

	r.run(6*hour - 2*minute)
	r.want("full check only every 6 h", value(r.m.LastSuccess.WithLabelValues("full")), first)
	n := len(r.queries)
	r.at[start.Add(6*hour+5*time.Second)] = func() { r.eventsErr = errors.New("restarting") }
	r.at[start.Add(6*hour+3*minute)] = func() { r.eventsErr = nil }
	r.run(3 * minute)
	r.want("stopped early", len(r.queries)-n < 20, true)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")), first)
	r.run(6 * minute)
	r.want("retried soon", value(r.m.LastSuccess.WithLabelValues("full")) > first, true)
}

func TestExcludedCameraNeverExported(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	e.CameraID = "bed"
	r.set(e)
	r.run(12 * hour)
	r.want("exports", len(r.exports), 0)
	r.want("files", len(r.files), 0)
	r.want("excluded, counted once", value(r.m.EventsExcluded.WithLabelValues("camera")), 1)
	r.want("named in the log", strings.Contains(r.log.String(), "Bedroom"), false)
	if s := fmt.Sprintf("%+v", r.w.Status()); strings.Contains(s, "Bedroom") || !strings.Contains(s, "{ID:bed Name: State:excluded}") {
		t.Errorf("status = %s", s)
	}
	if n := testutil.CollectAndCount(r.m.Missing); n != 18 {
		t.Errorf("%d missing series, want none for the excluded camera", n)
	}
}

func TestCameraRecheckedBeforePut(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = func(e export) ([]byte, error) {
		delete(r.opt.Policy.Approved, "yard") // the worker shares this map
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
	r.run(10 * minute)
	r.want("exports", len(r.exports), 1)
	r.want("uploads", len(r.puts), 0)
	r.wantMissing("Yard", "camera_held", 1)
}

func TestHeldCamera(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	e.CameraID = "new"
	r.set(e)
	r.run(40 * day)
	r.want("exports", len(r.exports), 0)
	r.wantMissing("Shed", "camera_held", 1)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Shed")), 0)
	r.want("given up", len(r.lost), 0)
	for state, n := range map[string]int{"approved": 1, "excluded": 1, "held": 1, "missing": 0} {
		r.want("cameras "+state, value(r.m.Cameras.WithLabelValues(state)), n)
	}
	r.want("status", strings.Contains(fmt.Sprintf("%+v", r.w.Status()), "{ID:new Name:Shed State:held}"), true)

	r = newRig(t)
	r.set(e)
	r.run(minute)
	r.opt.Policy.Approved["new"] = true
	r.run(6 * hour)
	r.want("exports once approved", r.exported("new"), 1)
	r.wantMissing("Shed", "camera_held", 0)
}

func TestTooLong(t *testing.T) {
	r := newRig(t)
	r.add("ok", minute, 15*minute)
	r.add("long", minute, 15*minute+time.Second)
	r.run(10 * minute)
	r.want("saved", r.saved(), "ok")
	r.wantMissing("Yard", "too_long", 1)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
	r.want("status", r.w.Status().Missing[0].Reason, "too_long")
}

func TestExcludedAndUnknownTypes(t *testing.T) {
	r := newRig(t)
	for id, change := range map[string]func(*event.Event){
		"sensor":  func(e *event.Event) { e.Type = "sensorOpened" },
		"baby":    func(e *event.Event) { e.Type, e.Detections = "smartAudioDetect", []string{"alrmBabyCry"} },
		"unknown": func(e *event.Event) { e.Type, e.Detections = "telepathy", nil },
	} {
		e := r.add(id, minute, length)
		change(&e)
		r.set(e)
	}
	r.run(7 * hour)
	r.want("saved", r.saved(), "unknown")
	r.want("excluded types", value(r.m.EventsExcluded.WithLabelValues("event_type")), 1)
	r.want("excluded detections", value(r.m.EventsExcluded.WithLabelValues("detection_type")), 1)
	r.want("unknown types", value(r.m.UnknownType.WithLabelValues("telepathy")), 1)
}

// Protect sometimes knows what it detected only after the event ended.
func TestMissingEventBecomesExcluded(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(30 * time.Second)
	r.wantMissing("Yard", "download", 1)
	e.Detections = []string{"alrmSpeak"}
	r.set(e)
	r.run(minute)
	r.wantMissing("Yard", "download", 0)
}

func TestNeverEnded(t *testing.T) {
	r := newRig(t)
	r.add("fine", day, length)
	e := r.add("a", 0, length)
	e.EndMS = 0
	r.set(e)
	future := r.add("b", 0, length) // an end far ahead is no better than none
	future.EndMS = r.now.Add(1000 * day).UnixMilli()
	r.set(future)
	r.run(59 * minute)
	r.wantMissing("Yard", "never_ended", 0)
	r.run(3 * minute)
	r.wantMissing("Yard", "never_ended", 2)
	r.want("seen", testutil.CollectAndCount(r.m.EventsSeen), 1)
	r.noEvents = true
	r.run(12 * hour) // says nothing about this event
	r.noEvents = false
	r.wantMissing("Yard", "never_ended", 2)
	r.want("status", r.w.Status().Missing[0].EventID, "a")
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
	r.want("exports", len(r.exports), 1)
	if err := r.w.Accept(t.Context(), "b", "camera was unplugged"); err != nil {
		t.Fatal(err)
	}
	r.run(day)
	r.want("saved", r.saved(), "b lost,fine")
	r.run(30 * day)
	r.want("given up like any other", r.saved(), "a lost,b lost,fine")
	r.want("reason", r.lost["a"], "expired: never_ended")
}

func TestEndsAfterAll(t *testing.T) {
	r := newRig(t)
	e := r.add("a", 0, 5*time.Second)
	open := e
	open.EndMS = 0
	r.set(open)
	r.run(2 * hour)
	r.wantMissing("Yard", "never_ended", 1)
	r.set(e)
	r.run(2 * minute)
	r.wantMissing("Yard", "never_ended", 0)
	r.want("saved", r.saved(), "a")
}

func TestCameraNames(t *testing.T) {
	r := newRig(t)
	r.cameras = []protect.Camera{{ID: "yard", Name: "Back/Yard ", Width: 1920, Height: 1080}, {ID: "noname"}}
	r.opt.Policy.Approved["noname"] = true
	r.opt.Policy.Approved["gone"] = true
	r.add("a", minute, length)
	for _, id := range []string{"noname", "gone"} { // the second is no longer listed, but still has events
		e := r.add(id, minute, length)
		e.CameraID = id
		r.set(e)
	}
	r.run(2 * minute)
	r.want("saved", r.saved(), "a,gone,noname")
	for _, label := range []string{"Back_Yard", "noname", "gone"} {
		r.want("verified "+label, value(r.m.Verified.WithLabelValues(label)), 1)
	}
	r.want("approved", value(r.m.Cameras.WithLabelValues("approved")), 2)
	r.want("missing", value(r.m.Cameras.WithLabelValues("missing")), 1)
	r.want("status", strings.Contains(fmt.Sprintf("%+v", r.w.Status()), "{ID:gone Name: State:missing}"), true)

	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.add("b", 0, length)
	r.run(2 * minute)
	r.wantMissing("Back_Yard", "download", 1)
	r.cameras[0].Name = "Garden"
	r.run(20 * minute)
	r.wantMissing("Back_Yard", "download", 0)
	r.wantMissing("Garden", "download", 1)
}

func TestCamerasFail(t *testing.T) {
	r := newRig(t)
	r.camerasErr = errors.New("not ready")
	r.add("a", minute, length)
	r.run(5 * minute)
	r.want("exports without knowing the cameras", len(r.exports), 0)
	r.want("fast check", value(r.m.LastSuccess.WithLabelValues("fast")), 0)
	r.camerasErr = nil
	r.run(2 * minute)
	r.want("saved", r.saved(), "a")

	// Later on the known names do, but the check must not count as good.
	r.camerasErr = errors.New("not ready")
	r.run(11 * minute)
	good := value(r.m.LastSuccess.WithLabelValues("fast"))
	r.add("b", 0, length)
	r.run(5 * minute)
	r.want("saved", r.saved(), "a,b")
	r.want("last good fast check", value(r.m.LastSuccess.WithLabelValues("fast")), good)
}

func TestCertificateMetrics(t *testing.T) {
	r := newRig(t)
	r.certExpiry = start.Add(100 * day)
	r.run(minute)
	r.want("match", value(r.m.CertificateMatch), 1)
	r.want("expiry", value(r.m.CertificateExpiry), float64(start.Add(100*day).Unix()))
	r.eventsErr = fmt.Errorf("events: %w", protect.ErrCertificate)
	r.run(2 * minute)
	r.want("match", value(r.m.CertificateMatch), 0)
	r.eventsErr = errors.New("connection refused")
	r.run(2 * minute)
	r.want("match while unreachable", value(r.m.CertificateMatch), 0)
	r.eventsErr = nil
	r.run(2 * minute)
	r.want("match", value(r.m.CertificateMatch), 1)
}

func TestCleansUp(t *testing.T) {
	r := newRig(t)
	// The volume outlives a crashed container.
	if err := os.WriteFile(filepath.Join(r.opt.TempDir, "clip-123.mp4"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.run(2*day + hour) // run checks that the folder is empty
	r.want("incoming cleaned daily", r.cleaned, 3)
}

func TestHeartBeats(t *testing.T) {
	r := newRig(t)
	r.listErr = errors.New("down")
	r.at[start.Add(hour)] = func() { r.want("livez while the archive is down", r.get("/livez"), "ok\n") }
	r.run(2 * hour)
	r.listErr, r.eventsErr = nil, errors.New("down")
	r.at[start.Add(3*hour)] = func() { r.want("livez while Protect is down", r.get("/livez"), "ok\n") }
	r.run(2 * hour)
	r.now = r.now.Add(11 * minute)
	r.want("livez when stuck", r.get("/livez"), "the worker is stuck\n")
}

// A slow first check of 31 days, or a slow clip, is no reason for a restart.
func TestHeartBeatsDuringSlowWork(t *testing.T) {
	r := newRig(t)
	r.queryTakes, r.takes = 50*time.Second, 5*minute
	r.add("a", minute, length)
	r.check = func() { r.want("livez", r.get("/livez"), "ok\n") }
	r.run(2 * hour)
	r.want("saved", r.saved(), "a")
}

// /status and accept run beside the worker. The race detector does the checking.
func TestStatusWhileWorking(t *testing.T) {
	r := newRig(t)
	for i := range 50 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				r.w.Status()
				_ = r.w.Accept(t.Context(), "nope", "x")
			}
		}
	}()
	r.run(hour)
	close(done)
	<-stopped
	r.want("saved", len(r.files), 50)
}

// Just after a restart Protect can answer with empty lists for a while.
func TestEmptyListsDoNotCountEventsTwice(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	e := r.add("b", minute, length)
	e.CameraID = "bed"
	r.set(e)
	r.run(2 * minute)
	r.noEvents = true
	r.run(7 * hour)
	r.noEvents = false
	r.run(7 * hour)
	r.want("events_seen_total", value(r.m.EventsSeen.WithLabelValues("Yard", "smartDetectZone")), 1)
	r.want("events_excluded_total", value(r.m.EventsExcluded.WithLabelValues("camera")), 1)
	r.run(40 * day)
	r.want("events still remembered", len(r.w.counted), 0)
}

func TestStoppedDuringAFullCheck(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.run(10 * time.Second)
	r.want("queries", len(r.queries) < 15, true)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")), 0)
	r.want("logged as a failure", strings.Contains(r.log.String(), "check failed"), false)
}

func TestStoppedDuringAQuery(t *testing.T) {
	r := newRig(t)
	r.eventsErr = errors.New("cancelled")
	r.check = func() { r.quit() }
	r.run(minute)
	r.want("queries", len(r.queries), 1)
	r.want("logged as a failure", strings.Contains(r.log.String(), "check failed"), false)
}

func TestCannotCleanIncoming(t *testing.T) {
	r := newRig(t)
	r.cleanErr = errors.New("no permission")
	r.add("a", minute, length)
	r.run(2 * minute)
	r.want("saved", r.saved(), "a")
	r.want("logged", strings.Contains(r.log.String(), "no permission"), true)
}

func TestStatusIsSorted(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"c", "a", "b"} {
		r.add(id, minute, 20*minute)
	}
	r.add("d", 2*minute, 20*minute)
	r.run(minute)
	var ids []string
	for _, m := range r.w.Status().Missing {
		ids = append(ids, m.EventID)
	}
	r.want("order", ids, []string{"d", "a", "b", "c"})
}

// The names are for people, so they can have local times. An event stays the same one in another zone.
func TestLocalTimesInNames(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.opt.Zone = la
	r.restart()
	r.add("a", 14*hour, length) // it started on 2025-12-21 at 03:59:45 UTC
	r.run(5 * minute)
	r.want("saved", r.puts, "[Yard/2025-12-20/2025-12-20T19-59-45-0800 15s smartDetectZone (person) [a].mp4]")
	for _, z := range []*time.Location{time.UTC, la} {
		r.opt.Zone = z
		r.restart()
		r.run(5 * minute)
		r.want("exports after a restart in "+z.String(), len(r.exports), 1)
		r.wantMissing("Yard", "waiting", 0)
	}
}

func TestStatusShowsLocalTimes(t *testing.T) {
	r := newRig(t)
	r.opt.Zone = time.FixedZone("", -8*3600)
	r.restart()
	r.add("a", 2*hour, length)
	r.footage = func(export) ([]byte, error) { return nil, errors.New("no") }
	r.run(5 * minute)
	if s := r.get("/status"); !strings.Contains(s, "2025-12-21T07:59:45-08:00") {
		t.Errorf("/status = %s", s)
	}
}
