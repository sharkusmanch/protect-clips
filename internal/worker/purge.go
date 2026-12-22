package worker

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/clipname"
)

// What to do with clips that are too old.
const (
	PurgeOff    = "off"
	PurgeDryRun = "dry-run" // only log them
	PurgeOn     = "on"
)

const (
	purgeRetry = time.Hour
	purgeBatch = 10        // deletions between two rounds, so that a purge never holds up a clip
	clockLimit = time.Hour // how far our clock may be from the console's

	// A date folder is a day in an unknown time zone. In the last one it ends this long after it does in UTC.
	lastZone = 12 * time.Hour

	oldFolder = "old" // the older archive, in metrics and logs
)

// Legacy is an older archive, with files named camera/YYYY-MM-DD/file. It is only read and purged.
type Legacy interface {
	List(ctx context.Context) ([]archive.File, error)
	Delete(ctx context.Context, path string) error
}

// victim is a file to delete.
type victim struct {
	archive.File
	folder string
	id     string    // its event, if it is one of our clips
	time   time.Time // its age counts from here
}

var dated = regexp.MustCompile(`^[^/]+/(\d{4}-\d{2}-\d{2})/[^/]+$`)

// planPurge returns the files older than keepDays, oldest first and at most limit, and how many files it
// left alone because their names do not say how old they are.
func planPurge(newFiles, oldFiles []archive.File, now time.Time, keepDays, limit int) (victims []victim, skipped int) {
	keep := time.Duration(keepDays) * 24 * time.Hour
	add := func(v victim) {
		if now.Sub(v.time) > keep {
			victims = append(victims, v)
		}
	}
	for _, f := range newFiles {
		n, err := clipname.Parse(f.Path)
		if err != nil {
			skipped++
			continue
		}
		add(victim{f, folder, n.EventID, time.UnixMilli(n.StartMS)})
	}
	for _, f := range oldFiles {
		m := dated.FindStringSubmatch(f.Path)
		if m == nil || f.Path != path.Clean(f.Path) || path.Dir(path.Dir(f.Path)) == ".." {
			skipped++
			continue
		}
		date, err := time.Parse(time.DateOnly, m[1])
		if err != nil {
			skipped++
			continue
		}
		add(victim{f, oldFolder, "", date.Add(24*time.Hour + lastZone)})
	}
	sort.Slice(victims, func(i, j int) bool {
		a, b := victims[i], victims[j]
		return a.time.Before(b.time) || a.time.Equal(b.time) && a.Path < b.Path
	})
	return victims[:min(len(victims), limit)], skipped
}

// addPurgeSeries creates the series a purge will need, so that an alert can tell "never" from "off".
func (w *Worker) addPurgeSeries() {
	if w.opt.Purge != PurgeOff {
		w.m.LastSuccess.WithLabelValues("purge")
	}
	w.m.Purged.WithLabelValues(folder)
	if w.opt.Legacy != nil {
		w.m.Purged.WithLabelValues(oldFolder)
	}
}

// canPurge is false while anything is in doubt. With the purge off, the older archive is still listed.
func (w *Worker) canPurge() bool {
	return w.listed && w.listOK && w.protectOK && (w.opt.Purge != PurgeOff || w.opt.Legacy != nil)
}

// purge deletes a few files of the running purge, or starts one if it is due.
func (w *Worker) purge(ctx context.Context) {
	if len(w.victims) == 0 {
		if !w.due(w.nextPurge) {
			return
		}
		w.nextPurge = w.opt.Now().Add(purgeRetry)
		if err := w.planPurge(ctx); err != nil {
			w.purgeFailed(ctx, err)
			return
		}
	}
	for range min(purgeBatch, len(w.victims)) {
		if ctx.Err() != nil {
			return
		}
		if err := w.delete(ctx, w.victims[0]); err != nil {
			w.victims = nil // the next purge starts over
			w.purgeFailed(ctx, err)
			return
		}
		w.victims = w.victims[1:]
		w.beat()
	}
	if len(w.victims) == 0 {
		w.nextPurge = w.opt.Now().Add(w.opt.PurgeEvery)
		if w.opt.Purge != PurgeOff {
			w.m.LastSuccess.WithLabelValues("purge").Set(unix(w.opt.Now()))
		}
	}
}

func (w *Worker) purgeFailed(ctx context.Context, err error) {
	if ctx.Err() == nil {
		w.log.Error("check failed", "check", "purge", "error", err)
	}
}

// planPurge lists the older archive and decides what goes. A dry run ends here.
func (w *Worker) planPurge(ctx context.Context) error {
	var oldFiles []archive.File
	if w.opt.Legacy != nil {
		var err error
		oldFiles, err = w.opt.Legacy.List(ctx)
		w.beat()
		if err != nil {
			return fmt.Errorf("the older archive: %w", err)
		}
		w.publishLegacy(oldFiles)
	}
	if w.opt.Purge == PurgeOff {
		return nil
	}
	// A wrong clock would make every clip look old.
	theirs := w.src.ServerTime()
	if theirs.IsZero() {
		return errors.New("Protect has not told the time, so our clock cannot be checked")
	}
	if off := w.opt.Now().Sub(theirs); off.Abs() > clockLimit {
		return fmt.Errorf("our clock and Protect's differ by %v", off.Round(time.Second))
	}

	w.mu.Lock()
	var newFiles []archive.File
	for _, files := range w.saved {
		for p, f := range files {
			newFiles = append(newFiles, archive.File{Path: p, Size: f.size})
		}
	}
	w.mu.Unlock()
	victims, skipped := planPurge(newFiles, oldFiles, w.opt.Now(), w.opt.KeepDays, w.opt.PurgeMax)
	w.log.Info("purge", "mode", w.opt.Purge, "files", len(victims), "limit", w.opt.PurgeMax, "names_without_a_date", skipped)
	if w.opt.Purge == PurgeOn {
		w.victims = victims
		return nil
	}
	for _, v := range victims {
		w.log.Info("would delete", "folder", v.folder, "path", v.Path)
	}
	return nil
}

func (w *Worker) publishLegacy(files []archive.File) {
	size, oldest := int64(0), time.Time{}
	for _, f := range files {
		size += f.Size
		if m := dated.FindStringSubmatch(f.Path); m != nil {
			if date, err := time.Parse(time.DateOnly, m[1]); err == nil && (oldest.IsZero() || date.Before(oldest)) {
				oldest = date
			}
		}
	}
	w.m.ArchiveFiles.WithLabelValues(oldFolder).Set(float64(len(files)))
	w.m.ArchiveBytes.WithLabelValues(oldFolder).Set(float64(size))
	if !oldest.IsZero() {
		w.m.ArchiveOldest.WithLabelValues(oldFolder).Set(unix(oldest))
	}
}

func (w *Worker) delete(ctx context.Context, v victim) error {
	if v.folder == oldFolder {
		if err := w.opt.Legacy.Delete(ctx, v.Path); err != nil {
			return err
		}
		w.m.ArchiveFiles.WithLabelValues(oldFolder).Dec()
		w.m.ArchiveBytes.WithLabelValues(oldFolder).Sub(float64(v.Size))
	} else {
		if err := w.store.Delete(ctx, v.Path); err != nil {
			return err
		}
		w.mu.Lock()
		w.dropFile(v.id, v.Path)
		w.mu.Unlock()
	}
	w.m.Purged.WithLabelValues(v.folder).Inc()
	w.log.Info("deleted", "folder", v.folder, "path", v.Path)
	return nil
}
