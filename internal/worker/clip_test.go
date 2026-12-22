package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
	"github.com/sharkusmanch/protect-clips/internal/protect"
)

func TestShortClip(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	seconds := 5
	r.footage = func(export) ([]byte, error) {
		seconds++
		return mp4test.Build(time.Duration(seconds)*time.Second, 1920, 1080, 100), nil
	}
	r.run(19 * minute)
	r.want("uploads", len(r.puts), 0)
	r.wantMissing("Yard", "short", 1)
	r.run(2 * minute)
	r.want("exports at 0, 1, 3, 7, 15 and 20 min", len(r.exports), 6)
	r.want("uploads", len(r.puts), 1)
	r.want("marked", strings.Contains(r.puts[0], " 15s smartDetectZone (person) short [a]"), true)
	r.want("short_total", value(r.m.Short.WithLabelValues("Yard")), 1)
	r.wantMissing("Yard", "short", 0)
}

func TestShortClipRecovers(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	n := 0
	r.footage = func(export) ([]byte, error) {
		if n++; n == 1 {
			return mp4test.Build(12900*time.Millisecond, 1920, 1080, 100), nil
		}
		return mp4test.Build(13*time.Second, 1920, 1080, 100), nil // 2 s less is fine
	}
	r.run(5 * minute)
	r.want("exports", len(r.exports), 2)
	r.want("marked", strings.Contains(r.puts[0], "short"), false)
	r.want("short_total", value(r.m.Short.WithLabelValues("Yard")), 0)
}

func TestLowRes(t *testing.T) {
	for _, tt := range []struct {
		w, h int
		want bool
	}{{640, 360, true}, {1920, 1080, false}, {1080, 1920, false}, {1920, 1000, false}, {2688, 1512, false}} {
		r := newRig(t)
		r.add("a", 25*hour, length) // too old for Protect to have better footage later
		r.footage = func(export) ([]byte, error) { return mp4test.Build(16*time.Second, tt.w, tt.h, 100), nil }
		r.run(minute)
		r.want(fmt.Sprintf("%dx%d marked", tt.w, tt.h), strings.Contains(r.puts[0], ") lowres [a]"), tt.want)
		r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")) == 1, tt.want)
	}
}

// Right after an event Protect can answer with the low-resolution footage, and a little later with the full
// one. The first is saved at once, as Protect may be gone a minute later, and then replaced.
func TestLowResIsReplaced(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1)
	r.run(30 * time.Second)
	r.want("uploads", len(r.puts), 1)
	r.want("marked", strings.Contains(r.puts[0], ") lowres [a]"), true)
	r.wantMissing("Yard", "lowres", 1)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
	r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")), 0)
	r.run(minute)
	r.want("exports", len(r.exports), 2)
	r.want("files", len(r.files), 1)
	r.want("marked", strings.Contains(r.puts[1], "lowres"), false)
	r.wantMissing("Yard", "lowres", 0)
	r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")), 0)
	r.want("clips in the live lane", r.lane("live"), 1)
	r.want("failures", value(r.m.Failures.WithLabelValues("Yard", "download", "truncated")), 0)
	r.run(25 * hour)
	r.want("exports in the end", len(r.exports), 2)
}

func TestLowResForGood(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1000)
	r.run(23 * hour)
	r.want("pauses", gaps(r.exports), []time.Duration{1 * minute, 2 * minute, 4 * minute, 8 * minute, 16 * minute,
		32 * minute, 64 * minute, 128 * minute, 256 * minute, 512 * minute})
	r.want("uploads", len(r.puts), 1)
	r.wantMissing("Yard", "lowres", 1)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
	r.run(65 * minute)
	r.wantMissing("Yard", "lowres", 0)
	r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")), 1)
	r.want("missing", len(r.w.Status().Missing), 0)
	n := len(r.exports)
	r.restart()
	r.run(24 * hour)
	r.want("exports after that", len(r.exports), n)
}

// A clip that is saved, if only in low resolution, is not late, whatever goes wrong with the better one.
func TestLowResAndThenNothing(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	low := lowThenFull(1000)
	r.footage = func(e export) ([]byte, error) {
		if len(r.exports) > 1 {
			return nil, protect.ErrTruncated
		}
		return low(e)
	}
	r.run(10 * hour)
	r.want("files", len(r.files), 1)
	r.wantMissing("Yard", "download", 0)
	r.wantMissing("Yard", "lowres", 1)
	m := r.w.Status().Missing[0]
	r.want("status", m.Reason+": "+m.LastError, "lowres: "+protect.ErrTruncated.Error())
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
	r.run(15 * hour)
	r.wantMissing("Yard", "lowres", 0)
	r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")), 1)
	r.want("files", len(r.files), 1)
	r.want("lost", len(r.lost), 0)
}

func TestLowResIsReplacedAfterRestart(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(3)
	r.run(2 * minute)
	r.want("marked", strings.Contains(r.puts[0], "lowres"), true)
	r.spend(9 * hour) // so that only the full check sees the event
	r.restart()
	r.run(5 * minute)
	r.want("events_seen_total, as it was saved before", value(r.m.EventsSeen.WithLabelValues("Yard", "smartDetectZone")), 0)
	r.want("files", len(r.files), 1)
	r.want("uploads", len(r.puts), 2)
	r.want("marked", strings.Contains(r.puts[1], "lowres"), false)
}

// The better clip is not given up when the archive is away for longer than the first few tries.
func TestLowResIsReplacedAfterAnOutage(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1)
	r.run(30 * time.Second)
	r.putErr = func(clipname.Name) error { return errors.New("the archive is full") }
	r.run(5 * hour)
	r.want("files", len(r.files), 1)
	r.wantMissing("Yard", "lowres", 1)
	r.putErr = nil
	r.run(2 * hour)
	r.want("files", len(r.files), 1)
	r.want("marked", strings.Contains(r.puts[len(r.puts)-1], "lowres"), false)
	r.wantMissing("Yard", "lowres", 0)
}

func TestLowResAfterAFailure(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	low := lowThenFull(1000)
	r.footage = func(e export) ([]byte, error) {
		if len(r.exports) == 1 {
			return nil, protect.ErrTruncated
		}
		return low(e)
	}
	r.run(90 * time.Second)
	s := r.w.Status().Missing[0]
	r.want("status", fmt.Sprintf("%s, %d attempts, error %q", s.Reason, s.Attempts, s.LastError), `lowres, 0 attempts, error ""`)
}

func TestGrownEventInLowRes(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = lowThenFull(6)
	r.run(20 * minute)
	r.want("exports at 0, 1, 3, 7 and 15 min", len(r.exports), 5)
	e.EndMS += 2000
	r.set(e)
	r.run(3 * minute)
	r.want("exports", len(r.exports), 7)
	r.want("files", len(r.files), 1)
	r.want("marked", strings.Contains(r.puts[len(r.puts)-1], "lowres"), false)
}

// A day later there is nothing to wait for, even if Protect cannot be asked.
func TestLowResIsFinalWithoutProtect(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1000)
	r.run(23 * hour)
	r.eventsErr = errors.New("no route to host")
	r.run(65 * minute)
	r.wantMissing("Yard", "lowres", 0)
	r.want("lowres_total", value(r.m.LowRes.WithLabelValues("Yard")), 1)
}

// Protect can leave out a camera's resolution, or the camera.
func TestLowResWithUnknownResolution(t *testing.T) {
	size := func(r *rig, w, h int) {
		for i := range r.cameras {
			r.cameras[i].Width, r.cameras[i].Height = w, h
		}
	}
	t.Run("from the start", func(t *testing.T) {
		r := newRig(t)
		size(r, 0, 0)
		r.add("a", minute, length)
		r.footage = lowThenFull(1)
		r.run(30 * time.Second)
		r.want("marked", strings.Contains(r.puts[0], "lowres"), true)
		r.run(5 * minute)
		r.want("uploads", len(r.puts), 2)
		r.want("marked", strings.Contains(r.puts[1], "lowres"), false)
	})
	t.Run("for a while", func(t *testing.T) {
		r := newRig(t)
		size(r, 3840, 2160)
		r.run(minute)
		size(r, 0, 0)
		r.run(11 * minute)
		r.add("a", minute, length)
		r.run(minute)
		r.want("1920x1080 of a 3840x2160 camera is marked", strings.Contains(r.puts[0], "lowres"), true)
	})
	t.Run("camera not listed", func(t *testing.T) {
		r := newRig(t)
		r.cameras = r.cameras[1:]
		r.add("a", minute, length)
		r.footage = lowThenFull(1000)
		r.run(30 * time.Second)
		r.want("marked", strings.Contains(r.puts[0], "lowres"), true)
	})
}

func TestAcceptOfAClipSavedInLowRes(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1)
	r.run(30 * time.Second)
	if err := r.w.Accept(t.Context(), "a", "x"); err == nil || !strings.Contains(err.Error(), "saved") {
		t.Errorf("error = %v", err)
	}
	r.want("lost", len(r.lost), 0)
	r.run(minute)
	r.want("uploads", len(r.puts), 2)
}

func TestLowResCopyDisappears(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = lowThenFull(1000)
	r.run(10 * hour)
	delete(r.files, r.puts[0])
	r.run(hour + minute)
	r.want("uploads", len(r.puts), 2)
	r.want("files", len(r.files), 1)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")), 0)
}

// What is not in the archive at all comes before what may get better.
func TestUnsavedGoesBeforeLowRes(t *testing.T) {
	r := newRig(t)
	for i := range 40 {
		r.add(fmt.Sprintf("low%02d", i), time.Duration(i+1)*minute, length)
	}
	r.footage = lowThenFull(1000)
	r.run(3 * minute) // the first ones are due again long before the last one had its turn
	r.want("enough to be in doubt", len(r.exports) > 20, true)
	r.want("uploads", len(r.puts), len(r.exports))
}

func TestShortAndLowRes(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) {
		if len(r.exports) <= 6 {
			return mp4test.Build(6*time.Second, 640, 360, 100), nil
		}
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
	r.run(21 * minute)
	r.want("uploads", len(r.puts), 1)
	r.want("marked", strings.Contains(r.puts[0], ") short lowres [a]"), true)
	r.wantMissing("Yard", "lowres", 1)
	r.run(5 * minute)
	r.want("uploads", len(r.puts), 2)
	r.want("files", len(r.files), 1)
	r.want("marked", strings.Contains(r.puts[1], ") [a]"), true)
}

func TestLowResIsFinalAfterADay(t *testing.T) {
	for age, exports := range map[time.Duration]int{24*hour - 10*minute: 2, 24*hour + 10*minute: 1} {
		r := newRig(t)
		r.add("a", age, length)
		r.footage = lowThenFull(1000)
		r.run(2 * minute)
		r.want(fmt.Sprintf("exports of an event %v ago", age), len(r.exports), exports)
		r.want("uploads", len(r.puts), 1)
	}
}

// lowThenFull answers a number of exports in low resolution.
func lowThenFull(low int) func(export) ([]byte, error) {
	return func(export) ([]byte, error) {
		if low--; low >= 0 {
			return mp4test.Build(16*time.Second, 640, 360, 100), nil
		}
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
}

func gaps(exports []export) (out []time.Duration) {
	for i := 1; i < len(exports); i++ {
		out = append(out, exports[i].at.Sub(exports[i-1].at).Round(minute))
	}
	return out
}

func TestBackoff(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) { return []byte("half"), protect.ErrTruncated }
	r.run(10 * hour)
	want := []time.Duration{1 * minute, 2 * minute, 4 * minute, 8 * minute, 16 * minute, 32 * minute}
	for range 8 {
		want = append(want, hour)
	}
	r.want("pauses", gaps(r.exports), want)
	r.want("failures_total", value(r.m.Failures.WithLabelValues("Yard", "download", "truncated")), len(r.exports))
	r.want("downloaded_total", value(r.m.Downloaded.WithLabelValues("Yard")), 0)
	r.want("age", value(r.m.OldestMissingAge.WithLabelValues("Yard")) > 9*3600, true)
	s := r.w.Status().Missing[0]
	if s.EventID != "a" || s.Camera != "Yard" || s.Type != "smartDetectZone (person)" || s.Seconds != 15 || s.Reason != "download" ||
		s.Attempts != len(r.exports) || !strings.Contains(s.LastError, "incomplete") || s.Start != "2025-12-21T17:58:45Z" {
		t.Errorf("status = %+v", s)
	}
}

func TestFailureReasons(t *testing.T) {
	rclone := errors.New("exit status 1")
	for name, tt := range map[string]struct {
		export error
		data   []byte
		put    error
		stage  string
		reason string
	}{
		"certificate": {export: fmt.Errorf("export: %w", protect.ErrCertificate), stage: "download", reason: "certificate"},
		"login":       {export: fmt.Errorf("login: %w", protect.ErrLoginBackoff), stage: "download", reason: "login"},
		"not video":   {export: protect.ErrNotVideo, stage: "download", reason: "not_video"},
		"truncated":   {export: protect.ErrTruncated, stage: "download", reason: "truncated"},
		"status":      {export: fmt.Errorf("export: %w", protect.StatusError{Code: 500}), stage: "download", reason: "status"},
		"timeout":     {export: fmt.Errorf("export: %w", context.DeadlineExceeded), stage: "download", reason: "timeout"},
		"other":       {export: errors.New("connection reset"), stage: "download", reason: "connection"},
		"unreadable":  {data: []byte("not a video"), stage: "download", reason: "unreadable"},
		"upload":      {put: archive.StageError{Stage: "upload", Err: rclone}, stage: "upload", reason: "rclone"},
		"slow upload": {put: archive.StageError{Stage: "upload", Err: context.DeadlineExceeded}, stage: "upload", reason: "timeout"},
		"verify":      {put: archive.StageError{Stage: "verify", Err: rclone}, stage: "verify", reason: "rclone"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.add("a", minute, length)
			if tt.export != nil || tt.data != nil {
				r.footage = func(export) ([]byte, error) { return tt.data, tt.export }
			}
			r.putErr = func(clipname.Name) error { r.listErr = tt.put; return tt.put }
			r.run(30 * time.Second)
			r.want("failures_total", value(r.m.Failures.WithLabelValues("Yard", tt.stage, tt.reason)), 1)
			r.want("series", testutil.CollectAndCount(r.m.Failures), 28) // 14 per camera: no reason was made up
			r.wantMissing("Yard", tt.stage, 1)
			r.want("saved", len(r.files), 0)
			r.want("uploaded_total", value(r.m.Uploaded.WithLabelValues("Yard")) == 1, tt.stage == "verify")
			r.want("verified_total", value(r.m.Verified.WithLabelValues("Yard")), 0)
			r.want("archive_up", value(r.m.ArchiveUp) == 1, tt.put == nil)
			r.want("protect_up", value(r.m.ProtectUp) == 1, tt.export == nil)
		})
	}
}

func TestDiskFull(t *testing.T) {
	r := newRig(t)
	r.opt.TempDir = "/nonexistent"
	r.restart()
	r.opt.TempDir = t.TempDir() // only for the check in run
	r.add("a", minute, length)
	r.run(30 * time.Second)
	r.want("failures_total", value(r.m.Failures.WithLabelValues("Yard", "download", "disk")), 1)
	r.want("exports", len(r.exports), 0)
}

// The archive being down must not make us download the same clips from Protect over and over.
func TestArchiveDown(t *testing.T) {
	r := newRig(t)
	for i := range 30 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	r.putErr = func(clipname.Name) error { return archive.StageError{Stage: "upload", Err: errors.New("down")} }
	r.listErr = nil
	r.at[start.Add(time.Second)] = func() { r.listErr = errors.New("down") }
	r.run(2 * hour)
	r.want("exports while the archive is down", len(r.exports), 1)
	r.listErr, r.putErr = nil, nil
	r.run(5 * minute)
	r.want("saved", len(r.files), 30)
}

// One clip that never uploads must not stop the others.
func TestPoisonClip(t *testing.T) {
	r := newRig(t)
	r.add("bad", 30*time.Second, length)
	for i := range 5 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	r.putErr = func(n clipname.Name) error {
		if n.EventID == "bad" {
			return archive.StageError{Stage: "upload", Err: errors.New("no")}
		}
		return nil
	}
	r.run(10 * minute)
	r.want("saved", r.saved(), "e0,e1,e2,e3,e4")
	r.wantMissing("Yard", "upload", 1)
}

func TestNewestFirstAndBackfillDoesNotDelayLive(t *testing.T) {
	r := newRig(t)
	for i := range 100 {
		r.add(fmt.Sprintf("old%02d", i), time.Duration(i+1)*5*hour, length)
	}
	r.takes = 2 * time.Second
	// It ends 5 minutes into a backfill of at least 10.
	r.at[start.Add(5*minute)] = func() { r.add("live", 0, length) }
	r.run(30 * minute)
	var ids []string
	var liveAt time.Duration
	for _, p := range r.puts {
		n, _ := clipname.Parse(p)
		ids = append(ids, n.EventID)
	}
	i := slices.Index(ids, "live")
	if i < 0 || i > 90 {
		t.Fatalf("live clip at position %d of %d", i, len(ids))
	}
	liveAt = r.exports[i].at.Sub(start.Add(5 * minute))
	if liveAt > 80*time.Second {
		t.Errorf("the live clip waited %v", liveAt)
	}
	if ids = slices.Delete(ids, i, i+1); len(ids) != 100 || !slices.IsSorted(ids) {
		t.Errorf("backfill order: %v", ids)
	}
	r.want("live clips", r.lane("live"), 2) // "live" and the one that ended 5 h before the start
}

func TestAgeStartsAtFirstSeen(t *testing.T) {
	r := newRig(t)
	r.add("a", 20*day, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(minute)
	if age := value(r.m.OldestMissingAge.WithLabelValues("Yard")); age > 60 {
		t.Errorf("age = %v s, want it counted from when it was found", age)
	}
	r.footage = nil
	r.run(5 * minute)
	r.want("backfill clips", r.lane("backfill"), 1)
	r.want("live clips", r.lane("live"), 0)

	r = newRig(t)
	r.add("b", 5*hour, length)
	r.run(minute)
	r.want("live clips", r.lane("live"), 1)
}

// lane is the number of clips measured in a lane.
func (r *rig) lane(lane string) int {
	r.t.Helper()
	_, after, found := strings.Cut(r.get("/metrics"), `protect_clips_event_to_verified_seconds_count{lane="`+lane+`"} `)
	if !found {
		r.t.Fatalf("no lane %q", lane)
	}
	var n int
	_, _ = fmt.Sscan(after, &n)
	return n
}

func TestExpires(t *testing.T) {
	r := newRig(t)
	r.add("a", 28*day+hour, length)
	r.add("long", 28*day+2*hour, 20*minute)
	r.footage = func(export) ([]byte, error) { return nil, protect.StatusError{Code: 404} }
	r.run(20 * hour)
	r.want("given up before 29 days", len(r.lost), 0)
	r.run(12 * hour)
	r.want("saved", r.saved(), "a lost,long lost")
	r.want("reason", strings.HasPrefix(r.lost["a"], "expired: download: ") && strings.Contains(r.lost["a"], "404"), true)
	r.want("reason", r.lost["long"], "expired: too_long")
	r.want("lost", value(r.m.Lost.WithLabelValues("Yard")), 2)
	r.want("missing", len(r.w.Status().Missing), 0)
	n := len(r.exports)
	r.restart()
	r.run(day)
	r.want("exports after a restart", len(r.exports), n)
	r.want("lost after a restart", value(r.m.Lost.WithLabelValues("Yard")), 2)
}

// Something found only after 29 days still gets a day of attempts.
func TestOldEventIsTriedFirst(t *testing.T) {
	r := newRig(t)
	r.add("a", 29*day+hour, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.StatusError{Code: 404} }
	r.run(23 * hour)
	r.want("given up", len(r.lost), 0)
	r.want("exports", len(r.exports) > 10, true)
	r.lostErr = errors.New("the archive is down")
	r.run(8 * hour)
	r.want("missing while it cannot be recorded", len(r.w.Status().Missing), 1)
	r.lostErr = nil
	r.run(7 * hour)
	r.want("saved", r.saved(), "a lost")
}

func TestAccept(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	e := r.add("held", minute, length)
	e.CameraID = "new"
	r.set(e)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(2 * minute)
	if err := r.w.Accept(t.Context(), "nope", "x"); err == nil {
		t.Error("accepted an unknown event")
	}
	if err := r.w.Accept(t.Context(), "held", "x"); err == nil {
		t.Error("accepted an event of a held camera")
	}
	r.lostErr = errors.New("the archive is down")
	if err := r.w.Accept(t.Context(), "a", "x"); err == nil {
		t.Error("accepted without a record")
	}
	r.wantMissing("Yard", "download", 1)
	r.lostErr = nil
	if err := r.w.Accept(t.Context(), "a", "camera was offline"); err != nil {
		t.Fatal(err)
	}
	r.want("record", r.lost, map[string]string{"a": "accepted: camera was offline"})
	r.wantMissing("Yard", "download", 0)
	r.want("lost", value(r.m.Lost.WithLabelValues("Yard")), 1)
	n := len(r.exports)
	r.run(2 * hour)
	r.want("exports afterwards", len(r.exports), n)
}

// A real clip replaces an earlier record that there was none.
func TestGrownEventReplacesLostRecord(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(30 * time.Second)
	if err := r.w.Accept(t.Context(), "a", "x"); err != nil {
		t.Fatal(err)
	}
	e.EndMS += 10_000
	r.set(e)
	r.footage = func(export) ([]byte, error) { return mp4test.Build(26*time.Second, 640, 360, 100), nil } // even a poor one
	r.run(2 * minute)
	r.want("saved", r.saved(), "a")
	r.want("lost", value(r.m.Lost.WithLabelValues("Yard")), 0)
}

func TestCancelledDuringAClip(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) {
		r.quit()
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
	r.run(minute) // checks that no temporary file is left
	r.want("saved", len(r.files), 0)
	r.want("counted as a failure", value(r.m.Failures.WithLabelValues("Yard", "upload", "rclone")), 0)
	r.want("counted as a failure", value(r.m.Failures.WithLabelValues("Yard", "download", "connection")), 0)
	r.footage = nil
	r.restart()
	r.run(minute)
	r.want("saved", r.saved(), "a")
}

func TestRateLimit(t *testing.T) {
	r := newRig(t)
	for i := range 20 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	r.run(5 * minute)
	r.want("exports", len(r.exports), 20)
	if took := r.exports[19].at.Sub(r.exports[0].at); took < 114*time.Second || took > 4*minute {
		t.Errorf("20 clips took %v", took)
	}
	for i, g := range r.exports[1:] {
		if d := g.at.Sub(r.exports[i].at); d < 6*time.Second {
			t.Errorf("only %v between exports", d)
		}
	}
}

func TestLogNamesTheClip(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.add("b", 2*minute, length)
	r.footage = func(e export) ([]byte, error) {
		if len(r.exports) == 1 {
			return nil, protect.ErrTruncated
		}
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
	r.run(minute)
	for _, want := range []string{`"event_id":"a","camera":"Yard"`, `"event_id":"b","camera":"Yard"`} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("no %s in the log:\n%s", want, r.log)
		}
	}
}

func TestDefaultOptions(t *testing.T) {
	o := DefaultOptions()
	r := newRig(t)
	r.want("limits", fmt.Sprint(o.MaxLength, o.Settle, o.FastEvery, o.FastWindow, o.FullEvery, o.ListEvery, o.ExportEvery, o.FullDays),
		"15m0s 10s 1m0s 6h0m0s 6h0m0s 1h0m0s 6s 31")
	if d := time.Since(o.Now()); d > minute || d < 0 {
		t.Error("Now is not the current time")
	}
	begin := time.Now()
	if err := o.Sleep(t.Context(), 20*time.Millisecond); err != nil || time.Since(begin) < 20*time.Millisecond {
		t.Errorf("Sleep: %v after %v", err, time.Since(begin))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, d := range []time.Duration{0, hour} {
		if err := o.Sleep(ctx, d); !errors.Is(err, context.Canceled) {
			t.Errorf("Sleep(%v) after cancelling: %v", d, err)
		}
	}
}

func TestStoppedDuringAnUpload(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.putErr = func(clipname.Name) error {
		r.quit()
		return archive.StageError{Stage: "upload", Err: context.Canceled}
	}
	r.run(minute)
	r.want("counted as a failure", value(r.m.Failures.WithLabelValues("Yard", "upload", "rclone")), 0)
	r.want("archive_up", value(r.m.ArchiveUp), 1)
}

// New times are a new clip: it is tried at once, and the wait for missing footage starts again.
func TestEventChangesWhileMissing(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = func(e export) ([]byte, error) { return mp4test.Build(5*time.Second, 1920, 1080, 100), nil }
	r.run(16 * minute)
	n := len(r.exports)
	e.EndMS += 20_000
	r.set(e)
	r.run(2 * minute)
	r.want("tried at once", len(r.exports) > n, true)
	r.want("new end", r.exports[n].end, e.EndMS)
	r.run(15 * minute)
	r.want("uploads before the new wait is over", len(r.puts), 0)
	r.run(5 * minute)
	r.want("uploads", len(r.puts), 1)
}
