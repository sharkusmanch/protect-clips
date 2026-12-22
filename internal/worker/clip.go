package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
	"github.com/sharkusmanch/protect-clips/internal/metrics"
	"github.com/sharkusmanch/protect-clips/internal/mp4"
	"github.com/sharkusmanch/protect-clips/internal/protect"
)

const (
	slack          = 2 * time.Second  // a clip may be this much shorter than its event, but not than half of it
	footageWait    = 20 * time.Minute // how long to wait for the rest of the footage, or for a better one
	footageTries   = 5                // and how often to look, as Protect may be away in the meantime
	lowResFinal    = 24 * time.Hour   // Protect has nothing better than low resolution for an event this old
	maxPause       = time.Hour        // between attempts
	maxUploadPause = 15 * time.Minute // between any uploads, while the archive refuses them
)

// next returns the clip to try now, or nil. That is the newest one. After a failure it is the one that has
// waited longest for its turn instead, so that a few bad clips cannot hold up all the others.
func (w *Worker) next() *clip {
	w.mu.Lock()
	defer w.mu.Unlock()
	var best *clip
	for _, c := range w.missing {
		if !c.skipped() && w.due(c.nextTry) && (best == nil || w.before(c, best)) {
			best = c
		}
	}
	return best
}

func (w *Worker) before(a, b *clip) bool {
	if w.failed && !a.nextTry.Equal(b.nextTry) {
		return a.nextTry.Before(b.nextTry)
	}
	if a.event.StartMS != b.event.StartMS {
		return a.event.StartMS > b.event.StartMS
	}
	return a.event.ID > b.event.ID
}

// save tries once to download, check and upload a clip.
func (w *Worker) save(ctx context.Context, c *clip) {
	w.nextExport = w.opt.Now().Add(w.opt.ExportEvery)
	w.failed = false
	w.mu.Lock()
	e, name := c.event, w.nameOf(c.event)
	w.mu.Unlock()

	tmp, err := os.CreateTemp(w.opt.TempDir, tempPrefix+"*.mp4")
	if err != nil {
		w.fail(ctx, c, metrics.Download, err)
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	begin := w.opt.Now()
	size, err := w.src.Export(ctx, e.CameraID, e.StartMS, e.EndMS, tmp)
	w.beat()
	if err != nil {
		w.fail(ctx, c, metrics.Download, err)
		return
	}
	_ = w.protect(nil)
	w.m.ExportDuration.Observe(w.opt.Now().Sub(begin).Seconds())
	w.m.Downloaded.WithLabelValues(name.Camera).Inc()
	w.m.DownloadedBytes.Add(float64(size))

	info, err := mp4.Probe(tmp)
	if err != nil {
		w.fail(ctx, c, metrics.Download, unreadable{err})
		return
	}
	want := time.Duration(e.EndMS-e.StartMS) * time.Millisecond
	w.mu.Lock()
	pixels := w.cameras[e.CameraID].pixels
	w.mu.Unlock()
	name.Short = info.Duration < want-min(slack, want/2)
	name.LowRes = info.Width*info.Height*10 < pixels*9
	switch {
	case name.Short:
		// The camera may still be sending the rest. Protect only ever adds footage to a time range, so
		// the last download is also the longest.
		if w.wait(c) {
			w.fail(ctx, c, metrics.Short, fmt.Errorf("%v of footage for an event of %v", info.Duration, want))
			return
		}
	case name.LowRes && w.opt.Now().Sub(time.UnixMilli(e.EndMS)) < lowResFinal:
		// In the first seconds after an event Protect sometimes has only the low-resolution footage ready.
		if w.wait(c) {
			w.fail(ctx, c, metrics.LowRes, fmt.Errorf("footage of %dx%d is below the camera's resolution", info.Width, info.Height))
			return
		}
	}

	if d := w.opt.Policy.Decide(e); d != event.Want {
		w.log.Error("not uploading: the camera is not approved", "event_id", e.ID, "camera", name.Camera)
		w.mu.Lock()
		c.reason = metrics.CameraHeld
		w.mu.Unlock()
		return
	}
	begin = w.opt.Now()
	err = w.store.Put(ctx, tmp.Name(), name)
	w.beat()
	if ctx.Err() != nil {
		return
	}
	if w.remote(err) != nil {
		stage := metrics.Upload
		var se archive.StageError
		if errors.As(err, &se) && se.Stage == metrics.Verify {
			stage = metrics.Verify
			w.m.Uploaded.WithLabelValues(name.Camera).Inc()
			w.m.UploadedBytes.Add(float64(size))
		}
		// Look again before the next clip: is the archive there, and did this one arrive after all?
		w.nextList = w.opt.Now()
		// A full remote still lists its files, so downloading on would be for nothing.
		w.nextExport = w.opt.Now().Add(backoff(time.Minute, w.uploadFails, maxUploadPause))
		w.uploadFails++
		w.fail(ctx, c, stage, err)
		return
	}
	w.uploadFails = 0
	w.m.UploadDuration.Observe(w.opt.Now().Sub(begin).Seconds())
	w.m.Uploaded.WithLabelValues(name.Camera).Inc()
	w.m.UploadedBytes.Add(float64(size))
	w.verified(ctx, c, name, size)
}

// wait reports whether to try again later because Protect may have better footage then.
func (w *Worker) wait(c *clip) bool {
	if c.waitSince.IsZero() {
		c.waitSince = w.opt.Now()
	}
	c.waits++
	return c.waits < footageTries || w.opt.Now().Before(c.waitSince.Add(footageWait))
}

// nameOf returns the clip name for an event. The caller holds mu.
func (w *Worker) nameOf(e event.Event) clipname.Name {
	n := clipname.Name{Camera: w.name(e.CameraID), StartMS: e.StartMS, Seconds: e.Seconds(), Kind: clipname.Kind(e), EventID: e.ID}
	return n.In(w.opt.Zone)
}

// verified records a clip that is in the archive, and then removes what it replaces.
func (w *Worker) verified(ctx context.Context, c *clip, n clipname.Name, size int64) {
	now, path := w.opt.Now(), n.Path()
	end := time.UnixMilli(c.event.EndMS)
	lane := metrics.Live
	if c.firstSeen.Sub(end) > w.opt.FastWindow {
		lane = metrics.Backfill
	}
	w.m.EventToVerified.WithLabelValues(lane).Observe(now.Sub(end).Seconds())
	w.m.Verified.WithLabelValues(n.Camera).Inc()
	if n.Short {
		w.m.Short.WithLabelValues(n.Camera).Inc()
	}
	if n.LowRes {
		w.m.LowRes.WithLabelValues(n.Camera).Inc()
	}
	w.log.Info("saved", "event_id", n.EventID, "camera", n.Camera, "path", path, "bytes", size, "lane", lane,
		"seconds_after_end", int(now.Sub(end).Seconds()))

	w.mu.Lock()
	w.addFile(path, file{n, size})
	delete(w.missing, n.EventID)
	var replaced []string
	for p, f := range w.saved[n.EventID] {
		// The clip of a longer event can be the worse one, when it was made much later. Then both stay.
		if p != path && (f.Lost || !n.Short && !n.LowRes) {
			replaced = append(replaced, p)
		}
	}
	w.mu.Unlock()
	for _, old := range replaced {
		err := w.store.Delete(ctx, old)
		w.beat()
		if err != nil {
			w.log.Warn("could not remove the version it replaces", "event_id", n.EventID, "camera", n.Camera, "path", old, "error", err)
			continue
		}
		w.mu.Lock()
		w.dropFile(n.EventID, old)
		w.mu.Unlock()
	}
}

// unreadable is a download that is not a usable MP4.
type unreadable struct{ error }

// fail records a failed attempt and when to try again.
func (w *Worker) fail(ctx context.Context, c *clip, stage string, err error) {
	if ctx.Err() != nil {
		return // we are stopping
	}
	w.failed = true
	reason := failureReason(stage, err)
	if stage == metrics.Download && reason != "disk" && reason != "unreadable" {
		_ = w.protect(err)
	}
	now := w.opt.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	c.reason, c.lastError, c.nextTry = stage, err.Error(), now.Add(backoff(time.Minute, c.attempts, maxPause))
	c.attempts++
	if stage == metrics.Short || stage == metrics.LowRes {
		c.nextTry = now.Add(backoff(time.Minute, c.waits-1, maxPause))
		if deadline := c.waitSince.Add(footageWait); now.Before(deadline) && c.nextTry.After(deadline) {
			c.nextTry = deadline
		}
	}
	name := w.name(c.event.CameraID)
	w.m.Failures.WithLabelValues(name, stage, reason).Inc()
	w.log.Warn("attempt failed", "event_id", c.event.ID, "camera", name, "stage", stage, "reason", reason,
		"attempt", c.attempts, "next_try", c.nextTry.UTC().Format(time.RFC3339), "error", err)
}

// failureReason returns one of metrics.FailureReasons.
func failureReason(stage string, err error) string {
	var status protect.StatusError
	var path *fs.PathError
	switch {
	case stage == metrics.Short, stage == metrics.LowRes:
		return stage
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case stage != metrics.Download:
		return "rclone"
	case errors.As(err, new(unreadable)):
		return "unreadable"
	case errors.Is(err, protect.ErrCertificate):
		return "certificate"
	case errors.Is(err, protect.ErrLoginBackoff):
		return "login"
	case errors.Is(err, protect.ErrNotVideo):
		return "not_video"
	case errors.Is(err, protect.ErrTruncated):
		return "truncated"
	case errors.As(err, &status):
		return "status"
	case errors.As(err, &path):
		return "disk"
	}
	return "connection"
}

// expire gives up on events whose footage is gone, so that they are on record instead of dropping out
// of the window unseen.
func (w *Worker) expire(ctx context.Context) {
	now := w.opt.Now()
	lastDay := time.Duration(w.opt.FullDays-1) * 24 * time.Hour // after a restart we could not see it any more
	reasons := map[string]string{}
	w.mu.Lock()
	for id, c := range w.missing {
		age := now.Sub(time.UnixMilli(c.event.StartMS))
		switch {
		case c.reason == metrics.CameraHeld, age <= footageAge:
			continue
		case !c.skipped() && c.attempts == 0:
			continue // it has not had its turn
		case now.Sub(c.firstSeen) < expireAfter && age <= lastDay:
			continue
		}
		reasons[id] = "expired: " + c.reason
		if c.lastError != "" {
			reasons[id] += ": " + c.lastError
		}
	}
	w.mu.Unlock()
	for id, reason := range reasons {
		if err := w.giveUp(ctx, id, reason); err != nil {
			w.log.Error("could not record a lost clip", "event_id", id, "error", err)
		}
		w.beat()
	}
}

// Accept gives up on a missing clip: the archive gets a record of it instead.
func (w *Worker) Accept(ctx context.Context, eventID, reason string) error {
	return w.giveUp(ctx, eventID, "accepted: "+reason)
}

func (w *Worker) giveUp(ctx context.Context, id, reason string) error {
	w.mu.Lock()
	c := w.missing[id]
	if c == nil {
		w.mu.Unlock()
		return fmt.Errorf("event %s is not missing", id)
	}
	if c.reason == metrics.CameraHeld {
		w.mu.Unlock()
		return fmt.Errorf("event %s is from a camera that is neither approved nor ignored: decide about the camera", id)
	}
	n := w.nameOf(c.event)
	w.mu.Unlock()

	if err := w.store.PutLost(ctx, n, reason); err != nil {
		return err
	}
	n.Lost = true
	w.log.Warn("gave up on a clip", "event_id", id, "camera", n.Camera, "reason", reason)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.addFile(n.Path(), file{n, 0})
	delete(w.missing, id)
	w.publishLocked()
	return nil
}
