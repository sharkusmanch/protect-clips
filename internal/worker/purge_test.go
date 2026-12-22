package worker

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
)

// clipAged returns the path of a clip that started the given time before now.
func clipAged(now time.Time, age time.Duration, id string) string {
	return clipname.Name{Camera: "Yard", StartMS: now.Add(-age).UnixMilli(), Seconds: 10, Kind: "motion", EventID: id}.Path()
}

func paths(victims []victim) string {
	var out []string
	for _, v := range victims {
		out = append(out, v.folder+":"+v.Path)
	}
	return strings.Join(out, "\n")
}

func TestPlanPurge(t *testing.T) {
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	file := func(path string) archive.File { return archive.File{Path: path, Size: 1} }
	exact, older := clipAged(now, 365*day, "exact"), clipAged(now, 366*day, "older")
	lost := strings.Replace(clipAged(now, 400*day, "lost"), ".mp4", ".lost.json", 1)
	got := planPurge(
		[]archive.File{file(older), file(exact), file(lost), file(clipAged(now, -day, "future")), file("Yard/notes.txt"), file("Yard/2020-01-01/notes.txt"),
			file("Yard/1970-01-01/1970-01-01T00-00-00Z 15s motion [reset].mp4")},
		[]archive.File{
			file("Yard/2025-12-21/a.mp4"),     // 365 days
			file("Yard/2025-12-20/b.mp4"),     // 366 days
			file("Yard/2025-12-19/c 10.mp4"),  // 367 days
			file("Yard/2024-02-30/d.mp4"),     // no such day
			file("Yard/2024-01-01/x/e.mp4"),   // too deep
			file("2024-01-01/f.mp4"),          // not deep enough
			file("../Yard/2024-01-01/g.mp4"),  // outside
			file("../2024-01-01/h.mp4"),       // outside
			file("Yard/2024-01-01/../i.mp4"),  // not what it seems
			file("incoming/2024-01-01/j.mp4"), // a camera may be called that in another archive
			file("Yard/1970-01-01/k.mp4"),     // the recorder's clock was wrong: this can be recent
			file("Yard/0001-01-01/l.mp4"),
		}, now, 365, 500)
	want := "old:incoming/2024-01-01/j.mp4\nnew:" + lost + "\nold:Yard/2025-12-19/c 10.mp4\nnew:" + older + "\nold:Yard/2025-12-20/b.mp4"
	if paths(got.victims) != want {
		t.Errorf("deletes\n%s\nwant\n%s", paths(got.victims), want)
	}
	if got.undated != 11 || got.tooOld != 5 || got.newest != "Yard/2025-12-20/b.mp4" {
		t.Errorf("%d without a date, %d too old, newest %q", got.undated, got.tooOld, got.newest)
	}
}

func TestPlanPurgeWaitsForTheWholeDay(t *testing.T) {
	files := []archive.File{{Path: "Yard/2025-12-20/a.mp4"}}
	end := time.Date(2025, 12, 21, 12, 0, 0, 0, time.UTC) // where the clocks are 12 hours behind
	for after, want := range map[time.Duration]int{365 * day: 0, 365*day + time.Second: 1} {
		if got := planPurge(nil, files, end.Add(after), 365, 500).victims; len(got) != want {
			t.Errorf("%v after the day's end: %d deleted, want %d", after, len(got), want)
		}
	}
}

func TestPlanPurgeLimit(t *testing.T) {
	now := start
	var files []archive.File
	for i := range 30 {
		files = append(files, archive.File{Path: clipAged(now, time.Duration(400+i)*day, fmt.Sprintf("e%d", i))})
	}
	got := planPurge(files, nil, now, 365, 3)
	want := "new:" + files[29].Path + "\nnew:" + files[28].Path + "\nnew:" + files[27].Path
	if paths(got.victims) != want {
		t.Errorf("deletes\n%s\nwant the three oldest\n%s", paths(got.victims), want)
	}
	if got.tooOld != 30 || got.newest != files[0].Path {
		t.Errorf("%d too old, newest %q", got.tooOld, got.newest)
	}
}

// purgeRig has one event to keep Protect's checks good, n clips of 400 days in the archive and two files
// of an older archive, one of them old enough.
func purgeRig(t *testing.T, mode string, n int) *rig {
	r := newRig(t)
	r.add("fresh", time.Hour, 10*time.Second)
	for i := range n {
		p := clipAged(r.now, 400*day+time.Duration(i)*time.Minute, fmt.Sprintf("old%d", i))
		r.files[p] = archive.File{Path: p, Size: 10}
	}
	for _, p := range []string{"Yard/2020-05-05/a.mp4", "Yard/2025-12-01/b.mp4"} {
		r.legacy[p] = archive.File{Path: p, Size: 7}
	}
	r.opt.Purge, r.opt.KeepDays, r.opt.Legacy = mode, 365, legacyStore{r}
	r.restart()
	return r
}

func (r *rig) purgeSuccess() float64 { return value(r.m.LastSuccess.WithLabelValues("purge")) }

func TestPurgeOff(t *testing.T) {
	r := purgeRig(t, PurgeOff, 3)
	r.run(3 * day)
	r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 0)
	r.want("old files", value(r.m.ArchiveFiles.WithLabelValues("old")), 2)
	r.want("old bytes", value(r.m.ArchiveBytes.WithLabelValues("old")), 14)
	r.want("oldest", value(r.m.ArchiveOldest.WithLabelValues("old")), float64(time.Date(2020, 5, 5, 0, 0, 0, 0, time.UTC).Unix()))
	r.want("legacy listings", r.legacyLists, 3)
	if strings.Contains(r.get("/metrics"), `last_success_timestamp_seconds{check="purge"}`) {
		t.Error("a purge that is off has a last success")
	}
}

func TestPurgeOffWithoutAnOlderArchive(t *testing.T) {
	r := purgeRig(t, PurgeOff, 3)
	r.opt.Legacy = nil
	r.restart()
	r.run(3 * day)
	r.want("deletes", len(r.deletes), 0)
	if m := r.get("/metrics"); strings.Contains(m, `folder="old"`) || strings.Contains(m, `check="purge"`) {
		t.Error("there are series of a folder or check that is not used")
	}
}

func TestPurgeDryRun(t *testing.T) {
	r := purgeRig(t, PurgeDryRun, 3)
	r.run(time.Hour)
	r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 0)
	r.want("purged", value(r.m.Purged.WithLabelValues("new")), 0)
	for p := range r.files {
		if strings.Contains(p, "[old") && !strings.Contains(r.log.String(), `"msg":"would delete","folder":"new","path":"`+p) {
			t.Errorf("%s is not in the log", p)
		}
	}
	if !strings.Contains(r.log.String(), `"msg":"would delete","folder":"old","path":"Yard/2020-05-05/a.mp4"`) || strings.Contains(r.log.String(), "2025-12-01/b.mp4") {
		t.Error("the older archive's part of the list is wrong")
	}
	if r.purgeSuccess() == 0 {
		t.Error("a dry run is a success")
	}
}

func TestPurge(t *testing.T) {
	r := purgeRig(t, PurgeOn, 60) // nearly all of the archive: the next listing must still be believed
	r.want("series before the first purge", testutil.CollectAndCount(r.m.Purged), 2)
	r.run(3 * time.Hour)
	r.want("deletes", len(r.deletes), 60)
	r.want("deletes in the older archive", r.legacyDeletes, "[Yard/2020-05-05/a.mp4]")
	r.want("purged new", value(r.m.Purged.WithLabelValues("new")), 60)
	r.want("purged old", value(r.m.Purged.WithLabelValues("old")), 1)
	r.want("saved", r.saved(), "fresh")
	r.want("files", value(r.m.ArchiveFiles.WithLabelValues("new")), 1)
	r.want("old files", value(r.m.ArchiveFiles.WithLabelValues("old")), 1)
	r.want("old bytes", value(r.m.ArchiveBytes.WithLabelValues("old")), 7)
	if at := time.Unix(int64(r.purgeSuccess()), 0); at.Before(start) || at.After(start.Add(10*time.Minute)) {
		t.Errorf("last success at %v", at)
	}
	if last := value(r.m.LastSuccess.WithLabelValues("listing")); r.now.Unix()-int64(last) > 3600 {
		t.Error("the listing after the purge was not believed")
	}
	if !strings.Contains(r.log.String(), `"msg":"deleted","folder":"old","path":"Yard/2020-05-05/a.mp4"`) {
		t.Error("a deletion is not in the log")
	}
}

func TestPurgeLimitPerDay(t *testing.T) {
	r := purgeRig(t, PurgeOn, 1200)
	r.opt.Legacy = nil
	r.restart()
	for _, want := range []int{500, 1000} {
		r.run(day - time.Hour)
		r.want("deletes", len(r.deletes), want)
		r.want("last success while files are left over", r.purgeSuccess(), 0)
		r.run(time.Hour)
	}
	r.run(day)
	r.want("deletes after three days", len(r.deletes), 1200)
	if r.purgeSuccess() == 0 {
		t.Error("no success at the end")
	}
}

// The list ends after 500 files, so it looks the same with a wrong retention. The summary does not.
func TestPurgeSaysHowMuchIsTooOld(t *testing.T) {
	r := purgeRig(t, PurgeDryRun, 1200)
	r.run(time.Hour)
	for _, want := range []string{`"mode":"dry-run"`, `"files":500`, `"too_old":1201`, `"before":"2024-12-21`, `[old0].mp4"`} {
		if line := logLine(r, `"msg":"purge"`); !strings.Contains(line, want) {
			t.Errorf("no %s in %s", want, line)
		}
	}
	if r.purgeSuccess() == 0 {
		t.Error("a dry run is a success, however long the list is")
	}
}

func logLine(r *rig, part string) string {
	for line := range strings.Lines(r.log.String()) {
		if strings.Contains(line, part) {
			return line
		}
	}
	return ""
}

func TestPurgeRefuses(t *testing.T) {
	for name, breakIt := range map[string]func(*rig){
		"our clock is ahead":       func(r *rig) { r.clockOff = -61 * time.Minute },
		"our clock is behind":      func(r *rig) { r.clockOff = 61 * time.Minute },
		"no clock to compare with": func(r *rig) { r.noClock = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := purgeRig(t, PurgeOn, 3)
			breakIt(r)
			r.run(150 * time.Minute)
			r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 0)
			r.want("last success", r.purgeSuccess(), 0)
			r.want("tries, one an hour", strings.Count(r.log.String(), `"check":"purge"`), 3)
			r.clockOff, r.noClock = 0, false
			r.run(time.Hour)
			r.want("deletes later", len(r.deletes)+len(r.legacyDeletes), 4)
		})
	}
}

func TestPurgeAcceptsASmallClockDifference(t *testing.T) {
	r := purgeRig(t, PurgeOn, 3)
	r.clockOff = -59 * time.Minute
	r.run(time.Hour)
	r.want("deletes", len(r.deletes), 3)
}

// The listing before the purge is due loses most files.
func TestPurgeAfterARejectedListing(t *testing.T) {
	r := purgeRig(t, PurgeOn, 60)
	r.run(time.Hour)
	r.want("deletes", len(r.deletes), 60)
	r.at[start.Add(22*time.Hour+30*time.Minute)] = func() {
		for i := range 60 {
			p := clipAged(start, 380*day, fmt.Sprintf("more%d", i))
			r.files[p] = archive.File{Path: p}
		}
	}
	r.at[start.Add(23*time.Hour+30*time.Minute)] = func() {
		for p := range r.files {
			if !strings.Contains(p, "more1") {
				delete(r.files, p)
			}
		}
	}
	r.run(48 * time.Hour)
	r.want("deletes after the listing was rejected", len(r.deletes), 60)
	if !strings.Contains(r.log.String(), "not believed") {
		t.Error("the listing was believed")
	}
}

// Without a good full check nothing says that new clips can be saved, or that both clocks are not wrong.
func TestPurgeNeedsAGoodFullCheck(t *testing.T) {
	t.Run("Protect lists no events", func(t *testing.T) {
		r := purgeRig(t, PurgeOn, 3)
		r.events = nil
		r.run(3 * day)
		r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 0)
		r.want("last success", r.purgeSuccess(), 0)
	})
	t.Run("both clocks jump ahead", func(t *testing.T) {
		r := purgeRig(t, PurgeOn, 3)
		r.run(3 * time.Hour)
		r.want("deletes", len(r.deletes), 3)
		r.now = r.now.Add(500 * day)
		r.run(3 * day)
		r.want("saved", r.saved(), "fresh")
		r.want("deletes after the jump", len(r.deletes)+len(r.legacyDeletes), 4)
	})
}

// One bad file must not keep the others, nor be tried all day.
func TestPurgeGoesOnAfterAFailure(t *testing.T) {
	r := purgeRig(t, PurgeOn, 30)
	tries := 0
	r.delErrFor = func(p string) error {
		if strings.Contains(p, "[old29]") {
			tries++
			return errors.New("access denied")
		}
		return nil
	}
	r.run(3*day - time.Hour)
	r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 30)
	r.want("tries", tries, 3)
	r.want("last success", r.purgeSuccess(), 0)
	r.want("purged", value(r.m.Purged.WithLabelValues("new"))+value(r.m.Purged.WithLabelValues("old")), 30)
	if !strings.Contains(r.log.String(), "[old29].mp4: access denied") {
		t.Error("the file is not in the log")
	}
	r.delErrFor = nil
	r.run(day)
	r.want("deletes later", len(r.deletes)+len(r.legacyDeletes), 31)
	if r.purgeSuccess() == 0 {
		t.Error("the last purge is no success")
	}
}

func TestPurgeGivesUpAfterTenFailures(t *testing.T) {
	r := purgeRig(t, PurgeOn, 30)
	tries := 0
	r.delErrFor = func(string) error { tries++; return errors.New("read-only") }
	r.run(30 * time.Minute)
	r.want("tries", tries, 10)
	r.run(time.Hour)
	r.want("tries after an hour", tries, 20)
	r.delErrFor = nil
	r.run(time.Hour)
	r.want("deletes later", len(r.deletes)+len(r.legacyDeletes), 31)
}

// Otherwise a purge that breaks off again and again would delete far more than 500 files a day.
func TestPurgeStuckHalfway(t *testing.T) {
	r := purgeRig(t, PurgeOn, 30)
	r.delErrFor = func(string) error {
		if len(r.deletes) >= 5 {
			return errors.New("read-only")
		}
		return nil
	}
	r.run(day - time.Hour)
	r.want("errors", strings.Count(r.log.String(), "read-only"), 10)
	r.want("deletes", len(r.deletes), 5)
	r.delErrFor = nil
	r.run(2 * time.Hour)
	r.want("deletes on the next day", len(r.deletes), 30)
}

// Trouble with the older archive is no reason to keep our own clips.
func TestPurgeWithoutTheOlderArchive(t *testing.T) {
	for name, breakIt := range map[string]func(*rig){
		"it cannot be listed": func(r *rig) { r.legacyErr = errors.New("directory not found") },
		"it is another folder": func(r *rig) {
			r.legacy = map[string]archive.File{"clips/Yard/2020-05-05/a.mp4": {Path: "clips/Yard/2020-05-05/a.mp4"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := purgeRig(t, PurgeOn, 3)
			breakIt(r)
			r.run(time.Hour)
			r.want("deletes", len(r.deletes), 3)
			r.want("deletes in the older archive", len(r.legacyDeletes), 0)
			r.want("last success", r.purgeSuccess(), 0)
			if !strings.Contains(logLine(r, `"level":"ERROR"`), "the older archive") {
				t.Error("the reason is not in the log")
			}
		})
	}
	t.Run("it is empty", func(t *testing.T) {
		r := purgeRig(t, PurgeOn, 3)
		clear(r.legacy)
		r.run(time.Hour)
		r.want("deletes", len(r.deletes), 3)
		if r.purgeSuccess() == 0 {
			t.Error("an archive that is purged to the end is no failure")
		}
	})
}

func TestPurgeOffRetriesTheOlderArchive(t *testing.T) {
	r := purgeRig(t, PurgeOff, 3)
	r.legacyErr = errors.New("down")
	r.run(150 * time.Minute)
	r.want("listings, one an hour", r.legacyLists, 3)
}

// 500 deletions of 2 seconds each take 17 minutes.
func TestPurgeDoesNotHoldUpClips(t *testing.T) {
	for _, takes := range []time.Duration{2 * time.Second, 50 * time.Second} {
		t.Run(takes.String(), func(t *testing.T) { purgeDoesNotHoldUpClips(t, takes) })
	}
}

func purgeDoesNotHoldUpClips(t *testing.T, takes time.Duration) {
	r := purgeRig(t, PurgeOn, 500)
	r.opt.Legacy = nil
	r.restart()
	r.delTakes = takes
	r.at[start.Add(5*time.Minute)] = func() { r.add("urgent", 15*time.Second, 10*time.Second) }
	// The fake clock only stops at r.at while the worker sleeps, so the event is added by a query, too.
	r.check = func() {
		if f := r.at[start.Add(5*time.Minute)]; f != nil && r.now.After(start.Add(5*time.Minute)) {
			delete(r.at, start.Add(5*time.Minute))
			f()
		}
	}
	r.run(10 * time.Minute)
	if !strings.Contains(r.saved(), "urgent") {
		t.Error("the clip waited for the purge")
	}
	if n := len(r.deletes); n < 10 || n >= 500 {
		t.Errorf("%d deleted after 10 minutes: the purge should still be running", n)
	}
	var last time.Time
	for _, q := range r.queries {
		if !last.IsZero() && q[1].Sub(last) > 2*time.Minute {
			t.Errorf("no query between %v and %v", last, q[1])
		}
		if q[1].After(last) {
			last = q[1]
		}
	}
	r.run(500 * takes * 2)
	r.want("deletes in the end", len(r.deletes), 500)
}

// A round of slow deletions, or a slow listing of the older archive before it, is no reason for a restart.
func TestHeartBeatsDuringAPurge(t *testing.T) {
	r := purgeRig(t, PurgeOn, 30)
	r.legacyTakes, r.delTakes = 6*time.Minute, 5*time.Minute
	r.check = func() { r.want("livez", r.get("/livez"), "ok\n") }
	r.run(4 * time.Hour)
	r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 31)
}

func TestPurgeWaitsForProtect(t *testing.T) {
	r := purgeRig(t, PurgeOn, 3)
	r.eventsErr = errors.New("down")
	r.run(2 * time.Hour)
	r.want("deletes", len(r.deletes)+len(r.legacyDeletes), 0)
	r.eventsErr = nil
	r.run(10 * time.Minute)
	r.want("deletes later", len(r.deletes)+len(r.legacyDeletes), 4)
}

func TestShutdownDuringAPurge(t *testing.T) {
	r := purgeRig(t, PurgeOn, 50)
	r.delErrFor = func(string) error {
		if len(r.deletes) == 7 {
			r.quit()
		}
		return nil
	}
	r.run(time.Hour)
	r.want("deletes", len(r.deletes), 8)
	r.want("last success", r.purgeSuccess(), 0)
	if strings.Contains(r.log.String(), `"level":"ERROR"`) {
		t.Errorf("a shutdown is no error: %s", r.log)
	}
}

// A clip that is purged must not be saved again: the full check looks back 31 days, the purge must not
// reach into that.
func TestPurgedClipsStayAway(t *testing.T) {
	r := purgeRig(t, PurgeOn, 0)
	r.opt.KeepDays = 32
	r.restart()
	r.set(event.Event{ID: "edge", CameraID: "yard", Type: "smartDetectZone", Detections: []string{"person"}, StartMS: r.now.Add(-20 * day).UnixMilli(), EndMS: r.now.Add(-20*day + 10*time.Second).UnixMilli()})
	r.run(14 * day)
	n := 0
	for _, p := range r.puts {
		if strings.Contains(p, "[edge]") {
			n++
		}
	}
	r.want("times saved", n, 1)
	if strings.Contains(r.saved(), "edge") {
		t.Error("a clip of 34 days is still there")
	}
}

// After a restart the full check sees every event of the last month again.
func TestSeenEventsAreCountedOnce(t *testing.T) {
	r := newRig(t)
	r.add("a", time.Hour, 10*time.Second)
	r.add("b", 20*day, 10*time.Second)
	seen := func() float64 { return value(r.m.EventsSeen.WithLabelValues("Yard", "smartDetectZone")) }
	r.run(10 * time.Minute)
	r.want("seen at first", seen(), 2)
	r.restart()
	r.add("c", time.Minute, 10*time.Second)
	r.run(10 * time.Minute)
	r.want("seen after the restart", seen(), 1)
}
