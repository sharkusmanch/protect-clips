package worker

// Cases an adversarial review found: each one lost footage or hid that it was missing.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
	"github.com/sharkusmanch/protect-clips/internal/protect"
)

func on(day time.Time, err error) func(from, to time.Time) error {
	return func(from, to time.Time) error {
		if day.Before(from) || day.After(to) {
			return nil
		}
		return err
	}
}

// One day that Protect cannot list must not hide the days before it.
func TestOneBadDay(t *testing.T) {
	r := newRig(t)
	for i := range 19 {
		r.add(fmt.Sprint("d", i), time.Duration(i)*day+12*hour, length)
	}
	r.dayErr = on(start.Add(-3*day-13*hour), protect.StatusError{Code: 500}) // the day of d3
	r.run(11 * hour)
	r.want("saved", len(r.files), 18)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")), 0)
	// After 5, 10, 20 and 40 minutes, then hourly: 31 queries are work for the console.
	if n := (len(r.queries) - 11*60) / 31; n < 12 || n > 15 {
		t.Errorf("%d full checks in 11 hours", n)
	}
	r.dayErr = nil
	r.run(hour + minute)
	r.want("saved", len(r.files), 19)
	good := value(r.m.LastSuccess.WithLabelValues("full"))
	r.want("full check", good > 0, true)

	// The next failure is a new one: it is retried soon.
	var failedAt time.Time
	r.dayErr = func(from, to time.Time) error {
		if to.Sub(from) == day && failedAt.IsZero() {
			failedAt = r.now
			return protect.StatusError{Code: 500}
		}
		return nil
	}
	r.run(7 * hour)
	good = value(r.m.LastSuccess.WithLabelValues("full")) - float64(failedAt.Unix())
	r.want("retried within 10 minutes", good > 0 && good < 600, true)
}

// An event with an unusable ID is a reason to complain, not to stop saving.
func TestOddEventKeepsEverythingElseGoing(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	r.add("b", 5*day, length)
	r.dayErr = on(start, fmt.Errorf("events: %w", protect.ErrOddEvent))
	r.run(hour)
	r.want("saved", r.saved(), "a,b")
	r.want("protect_up", value(r.m.ProtectUp), 1)
	r.want("fast check", value(r.m.LastSuccess.WithLabelValues("fast")), 0)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")), 0)
}

// 31 days without one finished event mean that we cannot see them, not that nothing happened.
func TestFullCheckNeedsEvents(t *testing.T) {
	r := newRig(t)
	r.run(hour)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")), 0)
	r.want("fast check", value(r.m.LastSuccess.WithLabelValues("fast")) > 0, true)
	r.want("logged", strings.Contains(r.log.String(), "no finished event"), true)

	e := r.add("open", 2*day, length)
	e.EndMS = 0
	r.set(e)
	r.run(2 * hour)
	r.want("full check with only an open event", value(r.m.LastSuccess.WithLabelValues("full")), 0)

	e = r.add("held", 2*day, length)
	e.CameraID = "new"
	r.set(e)
	r.run(2 * hour)
	r.want("full check", value(r.m.LastSuccess.WithLabelValues("full")) > 0, true)
}

// If Protect renamed the field, everything would look like an event we don't want.
func TestFootageWithoutACamera(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(2 * minute)
	r.wantMissing("Yard", "download", 1)
	good := value(r.m.LastSuccess.WithLabelValues("fast"))
	e.CameraID = ""
	r.set(e)
	r.run(hour)
	r.want("last good fast check", value(r.m.LastSuccess.WithLabelValues("fast")), good)
	r.wantMissing("Yard", "download", 1)
	r.want("events_excluded_total", value(r.m.EventsExcluded.WithLabelValues("no_camera")), 1)
}

// Protect keeps full quality for a month. What replaces a clip after that must not be worse.
func TestWorseClipReplacesNothing(t *testing.T) {
	for name, worse := range map[string][]byte{
		"lowres": mp4test.Build(40*time.Second, 640, 360, 10),
		"short":  mp4test.Build(3*time.Second, 1920, 1080, 10),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			e := r.add("a", minute, length)
			r.run(2 * minute)
			good := r.puts[0]
			e.EndMS += 20_000
			r.set(e)
			r.footage = func(export) ([]byte, error) { return worse, nil }
			r.run(25 * hour)
			r.want("files", len(r.files), 2)
			r.want("the good clip", r.files[good].Path, good)
			r.wantMissing("Yard", name, 0)
			n := len(r.exports)
			r.restart()
			r.run(hour)
			r.want("exports after a restart", len(r.exports), n)
		})
	}
}

// Clips that fail slowly must not keep an older one from its turn, let alone have it given up untried.
func TestSlowFailuresDoNotStarveOthers(t *testing.T) {
	r := newRig(t)
	good := r.add("good", 27*day, length)
	for i := range 14 {
		r.add(fmt.Sprint("slow", i), minute+time.Duration(i)*time.Second, length)
	}
	r.footage = func(e export) ([]byte, error) {
		if e.start == good.StartMS && len(r.exports) > 60 { // it fails too at first
			return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
		}
		r.now = r.now.Add(5 * minute)
		return nil, context.DeadlineExceeded
	}
	r.run(day)
	r.want("saved", r.saved(), "good")
}

func TestNothingIsGivenUpUntried(t *testing.T) {
	r := newRig(t)
	r.add("a", 28*day, length)
	r.w.nextExport = start.Add(5 * day) // not its turn before
	r.run(4 * day)
	r.want("lost", len(r.lost), 0)
	r.wantMissing("Yard", "waiting", 1)
	r.run(2 * day)
	r.want("saved", r.saved(), "a")
}

// Restarts reset what we know about a clip. That must not let it drop out of the 31 days unrecorded.
func TestRestartsNearTheEndOfTheWindow(t *testing.T) {
	r := newRig(t)
	r.add("a", 28*day, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	for range 4 {
		r.run(20 * hour)
		r.restart()
	}
	r.run(day)
	r.want("saved", r.saved(), "a lost")
}

// The camera gets its 20 minutes even if Protect was away in the meantime.
func TestOutageDoesNotUseUpTheWaitForFootage(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, length)
	have := 5 * time.Second
	r.footage = func(export) ([]byte, error) { return mp4test.Build(have, 1920, 1080, 100), nil }
	r.run(35 * time.Second)
	r.eventsErr = errors.New("rebooting")
	r.run(25 * minute)
	r.eventsErr = nil
	r.run(2 * minute)
	r.want("uploads", len(r.puts), 0)
	have = 16 * time.Second
	r.run(hour)
	r.want("saved", r.saved(), "a")
	r.want("marked short", strings.Contains(r.puts[0], "short"), false)
}

// A full remote still lists its files. The same clips must not be downloaded over and over for that.
func TestUploadsRefused(t *testing.T) {
	r := newRig(t)
	for i := range 30 {
		r.add(fmt.Sprint("e", i), minute+time.Duration(i)*time.Second, length)
	}
	r.putErr = func(clipname.Name) error { return archive.StageError{Stage: "upload", Err: errors.New("quota")} }
	r.run(4 * hour)
	if n := len(r.exports); n < 15 || n > 25 { // after 1, 2, 4, 8, then every 15 minutes
		t.Errorf("%d exports", n)
	}
	r.putErr = nil
	r.run(20 * minute)
	r.want("saved", len(r.files), 30)
}

// The same length at another time is other footage.
func TestMovedEvent(t *testing.T) {
	for _, by := range []int64{60_000, -60_000} {
		r := newRig(t)
		e := r.add("a", 2*minute, length)
		r.run(2 * minute)
		old := r.puts[0]
		e.StartMS += by
		e.EndMS += by
		r.set(e)
		r.run(2 * minute)
		r.want("exports", len(r.exports), 2)
		r.want("deletes", r.deletes, []string{old})
		r.restart()
		r.run(hour)
		r.want("exports after a restart", len(r.exports), 2)
	}
}

// File names keep whole seconds only. That must not make a clip look too short after a restart.
func TestFractionsOfASecond(t *testing.T) {
	r := newRig(t)
	r.now = start.Add(300 * time.Millisecond)
	r.add("a", minute, 15400*time.Millisecond)
	r.run(2 * minute)
	r.restart()
	r.run(hour)
	r.want("exports", len(r.exports), 1)
}

// In a long backfill, a new clip that failed once must not go to the back of the queue.
func TestNewClipIsRetriedDuringABackfill(t *testing.T) {
	r := newRig(t)
	for i := range 200 {
		r.add(fmt.Sprintf("old%03d", i), time.Duration(i+1)*3*hour, length)
	}
	live := r.add("live", minute, length)
	r.footage = func(e export) ([]byte, error) {
		if e.start == live.StartMS && len(r.exports) == 1 {
			return nil, protect.ErrTruncated
		}
		return mp4test.Build(16*time.Second, 1920, 1080, 100), nil
	}
	r.run(3 * minute)
	r.want("saved", strings.HasPrefix(r.saved(), "live,"), true)
}

// New times are a new clip, also for the pauses.
func TestChangedEventIsRetriedSoon(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(3 * hour)
	n := len(r.exports)
	e.EndMS += 20_000
	r.set(e)
	r.run(5 * minute)
	r.want("exports", len(r.exports)-n, 3)
}

// The saved clip is enough again, so nothing is missing any more.
func TestEventGrowsAndShrinksBack(t *testing.T) {
	r := newRig(t)
	e := r.add("a", minute, length)
	r.run(2 * minute)
	grown := e
	grown.EndMS += 20_000
	r.set(grown)
	r.footage = func(export) ([]byte, error) { return nil, protect.ErrTruncated }
	r.run(2 * minute)
	r.wantMissing("Yard", "download", 1)
	r.set(e)
	r.run(2 * minute)
	r.wantMissing("Yard", "download", 0)
}

func TestTinyEventNeedsFootageToo(t *testing.T) {
	r := newRig(t)
	r.add("a", minute, 1900*time.Millisecond)
	r.footage = func(export) ([]byte, error) { return mp4test.Build(40*time.Millisecond, 1920, 1080, 10), nil }
	r.run(2 * minute)
	r.want("uploads", len(r.puts), 0)
	r.wantMissing("Yard", "short", 1)
}

// Someone who tries the service out deletes a file now and then.
func TestSmallArchiveMayShrink(t *testing.T) {
	r := newRig(t)
	r.fill(20)
	r.run(minute)
	r.fill(3)
	r.run(hour)
	r.want("files", value(r.m.ArchiveFiles.WithLabelValues("new")), 3)
}

// A camera that disappears keeps its name and is reported.
func TestApprovedCameraDisappears(t *testing.T) {
	r := newRig(t)
	r.run(minute)
	yard := r.cameras[0]
	r.cameras = r.cameras[1:]
	r.add("a", 0, length)
	r.run(12 * minute)
	r.want("approved", value(r.m.Cameras.WithLabelValues("approved")), 0)
	r.want("missing", value(r.m.Cameras.WithLabelValues("missing")), 1)
	r.want("status", strings.Contains(fmt.Sprintf("%+v", r.w.Status()), "{ID:yard Name:Yard State:missing}"), true)
	r.want("folder", strings.HasPrefix(r.puts[0], "Yard/"), true)
	r.cameras = append(r.cameras, yard)
	r.run(11 * minute)
	r.want("missing", value(r.m.Cameras.WithLabelValues("missing")), 0)
}
