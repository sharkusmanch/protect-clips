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
	slack     = 2 * time.Second  // a clip may be this much shorter than its event
	shortWait = 20 * time.Minute // how long to wait for the rest of the footage
	maxPause  = time.Hour        // between attempts
)

// newestDue returns the newest clip that may be tried now, or nil.
func (w *Worker) newestDue() *clip {
	w.mu.Lock()
	defer w.mu.Unlock()
	var best *clip
	for _, c := range w.missing {
		if c.skipped() || !w.due(c.nextTry) {
			continue
		}
		if best == nil || c.event.StartMS > best.event.StartMS || c.event.StartMS == best.event.StartMS && c.event.ID > best.event.ID {
			best = c
		}
	}
	return best
}

// save tries once to download, check and upload a clip.
func (w *Worker) save(ctx context.Context, c *clip) {
	w.nextExport = w.opt.Now().Add(w.opt.ExportEvery)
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
	if want := time.Duration(e.EndMS-e.StartMS) * time.Millisecond; info.Duration < want-slack {
		// The camera may still be sending the rest. Protect only ever adds footage to a time range, so
		// the last download is also the longest.
		if c.shortSince.IsZero() {
			c.shortSince = w.opt.Now()
		}
		if w.opt.Now().Before(c.shortSince.Add(shortWait)) {
			w.fail(ctx, c, metrics.Short, fmt.Errorf("%v of footage for an event of %v", info.Duration, want))
			return
		}
		name.Short = true
	}
	w.mu.Lock()
	pixels := w.cameras[e.CameraID].pixels
	w.mu.Unlock()
	name.LowRes = info.Width*info.Height*10 < pixels*9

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
	if w.pcloud(err) != nil {
		stage := metrics.Upload
		var se archive.StageError
		if errors.As(err, &se) && se.Stage == metrics.Verify {
			stage = metrics.Verify
			w.m.Uploaded.WithLabelValues(name.Camera).Inc()
			w.m.UploadedBytes.Add(float64(size))
		}
		// Look again before the next clip: is pCloud there, and did this one arrive after all?
		w.nextList = w.opt.Now()
		w.fail(ctx, c, stage, err)
		return
	}
	w.m.UploadDuration.Observe(w.opt.Now().Sub(begin).Seconds())
	w.m.Uploaded.WithLabelValues(name.Camera).Inc()
	w.m.UploadedBytes.Add(float64(size))
	w.verified(ctx, c, name, size)
}

// nameOf returns the clip name for an event. The caller holds mu.
func (w *Worker) nameOf(e event.Event) clipname.Name {
	return clipname.Name{Camera: w.name(e.CameraID), StartMS: e.StartMS, Seconds: e.Seconds(), Kind: clipname.Kind(e), EventID: e.ID}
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
	replaced := w.saved[n.EventID].files
	delete(replaced, path)
	delete(w.saved, n.EventID)
	w.addFile(n, path, size)
	delete(w.missing, n.EventID)
	w.mu.Unlock()
	for old, oldSize := range replaced {
		err := w.store.Delete(ctx, old)
		w.beat()
		if err != nil {
			w.log.Warn("could not remove the shorter version", "event_id", n.EventID, "camera", n.Camera, "path", old, "error", err)
			continue
		}
		w.mu.Lock()
		w.files--
		w.bytes -= oldSize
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
	reason := failureReason(stage, err)
	if stage == metrics.Download && reason != "disk" && reason != "unreadable" {
		_ = w.protect(err)
	}
	now := w.opt.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	pause := min(time.Minute<<min(c.attempts, 10), maxPause)
	c.attempts++
	c.reason, c.lastError, c.nextTry = stage, err.Error(), now.Add(pause)
	if deadline := c.shortSince.Add(shortWait); stage == metrics.Short && c.nextTry.After(deadline) {
		c.nextTry = deadline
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
	case stage == metrics.Short:
		return "short"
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
	reasons := map[string]string{}
	w.mu.Lock()
	for id, c := range w.missing {
		if c.reason != metrics.CameraHeld && now.Sub(time.UnixMilli(c.event.EndMS)) > footageAge && now.Sub(c.firstSeen) >= expireAfter {
			reasons[id] = "expired: " + c.reason
			if c.lastError != "" {
				reasons[id] += ": " + c.lastError
			}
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
	w.addFile(n, n.Path(), 0)
	delete(w.missing, id)
	w.publishLocked()
	return nil
}
