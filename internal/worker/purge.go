package worker

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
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
	purgeRetry    = time.Hour
	purgeSlice    = 20 * time.Second // then comes another round, so that a purge never holds up a clip
	purgeFailures = 10               // then a purge gives up
	clockLimit    = time.Hour        // how far our clock may be from the console's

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

// plan is what a purge would do.
type plan struct {
	victims []victim // the oldest first, at most the limit
	tooOld  int      // all files that are too old
	newest  string   // the newest of them
	undated int      // files left alone because their names do not say how old they are
}

// firstYear is before any clip. A recorder whose clock was reset dates new footage 1970 or so.
const firstYear = 2012

var dated = regexp.MustCompile(`^[^/]+/(\d{4}-\d{2}-\d{2})/[^/]+$`)

// LegacyDate returns the date in the path of a file of an older archive.
func LegacyDate(p string) (date time.Time, ok bool) {
	m := dated.FindStringSubmatch(p)
	if m == nil || p != path.Clean(p) || path.Dir(path.Dir(p)) == ".." {
		return date, false
	}
	date, err := time.Parse(time.DateOnly, m[1])
	return date, err == nil && date.Year() >= firstYear
}

// planPurge finds the files older than keepDays.
func planPurge(newFiles, oldFiles []archive.File, now time.Time, keepDays, limit int) (p plan) {
	keep := time.Duration(keepDays) * 24 * time.Hour
	add := func(v victim) {
		if now.Sub(v.time) > keep {
			p.victims = append(p.victims, v)
		}
	}
	for _, f := range newFiles {
		n, err := clipname.Parse(f.Path)
		if at := time.UnixMilli(n.StartMS); err != nil || at.Year() < firstYear {
			p.undated++
		} else {
			add(victim{f, folder, n.EventID, at})
		}
	}
	for _, f := range oldFiles {
		if date, ok := LegacyDate(f.Path); ok {
			add(victim{f, oldFolder, "", date.Add(24*time.Hour + lastZone)})
		} else {
			p.undated++
		}
	}
	sort.Slice(p.victims, func(i, j int) bool {
		a, b := p.victims[i], p.victims[j]
		return a.time.Before(b.time) || a.time.Equal(b.time) && a.Path < b.Path
	})
	if p.tooOld = len(p.victims); p.tooOld > 0 {
		p.newest = p.victims[p.tooOld-1].Path
	}
	p.victims = p.victims[:min(p.tooOld, limit)]
	return p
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

// canPurge is false while anything is in doubt. The full check also notices when both clocks are wrong: there
// are no events then. With the purge off, the older archive is still listed.
func (w *Worker) canPurge() bool {
	return w.listed && w.listOK && w.protectOK && w.fullOK && (w.opt.Purge != PurgeOff || w.opt.Legacy != nil)
}

// purge deletes files of the running purge for a while, or starts one if it is due.
func (w *Worker) purge(ctx context.Context) {
	if len(w.victims) == 0 {
		if !w.due(w.nextPurge) {
			return
		}
		w.purged, w.purgeErrors, w.purgeBehind, w.purgeStuck = 0, 0, false, false
		if err := w.startPurge(ctx); err != nil {
			w.purgeFailed(ctx, err)
			w.purgeStuck = true
		}
	}
	for end := w.opt.Now().Add(purgeSlice); len(w.victims) > 0 && w.opt.Now().Before(end); {
		v := w.victims[0]
		err := w.delete(ctx, v)
		w.beat()
		if ctx.Err() != nil {
			return
		}
		w.victims = w.victims[1:]
		if err == nil {
			w.purged++
		} else if w.purgeFailed(ctx, fmt.Errorf("%s: %w", v.Path, err)); w.purgeErrors >= purgeFailures {
			w.victims, w.purgeStuck = nil, true
		}
	}
	if len(w.victims) > 0 || ctx.Err() != nil {
		return
	}
	// One purge a day, unless this one was stuck before it deleted anything.
	w.nextPurge = w.opt.Now().Add(w.opt.PurgeEvery)
	if w.purgeStuck && w.purged == 0 {
		w.nextPurge = w.opt.Now().Add(purgeRetry)
	}
	if w.purgeErrors == 0 && !w.purgeBehind && w.opt.Purge != PurgeOff {
		w.m.LastSuccess.WithLabelValues("purge").Set(unix(w.opt.Now()))
	}
}

func (w *Worker) purgeFailed(ctx context.Context, err error) {
	if ctx.Err() == nil {
		w.purgeErrors++
		w.log.Error("check failed", "check", "purge", "error", err)
	}
}

// startPurge lists the older archive and decides what goes. A dry run ends here.
func (w *Worker) startPurge(ctx context.Context) error {
	oldFiles, err := w.listLegacy(ctx)
	if err != nil {
		w.purgeFailed(ctx, fmt.Errorf("the older archive: %w", err))
		w.purgeStuck = true // but our own clips can go
	}
	if w.opt.Purge == PurgeOff || ctx.Err() != nil {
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
	now := w.opt.Now()
	plan := planPurge(newFiles, oldFiles, now, w.opt.KeepDays, w.opt.PurgeMax)
	w.log.Info("purge", "mode", w.opt.Purge, "before", now.AddDate(0, 0, -w.opt.KeepDays).In(w.opt.Zone).Format(time.RFC3339),
		"too_old", plan.tooOld, "newest", plan.newest, "files", len(plan.victims), "names_without_a_date", plan.undated)
	if w.opt.Purge == PurgeOn {
		w.victims, w.purgeBehind = plan.victims, plan.tooOld > len(plan.victims)
		return nil
	}
	for _, v := range plan.victims {
		w.log.Info("would delete", "folder", v.folder, "path", v.Path)
	}
	return nil
}

func (w *Worker) listLegacy(ctx context.Context) ([]archive.File, error) {
	if w.opt.Legacy == nil {
		return nil, nil
	}
	files, err := w.opt.Legacy.List(ctx)
	w.beat()
	if err != nil {
		return nil, err
	}
	w.publishLegacy(files)
	hasDate := func(f archive.File) bool { _, ok := LegacyDate(f.Path); return ok }
	if len(files) > 0 && !slices.ContainsFunc(files, hasDate) {
		return nil, ErrNoDates
	}
	return files, nil
}

// ErrNoDates means that an older archive's folder is probably the wrong one.
var ErrNoDates = errors.New("not one file is named camera/YYYY-MM-DD/file")

func (w *Worker) publishLegacy(files []archive.File) {
	size, oldest := int64(0), time.Time{}
	for _, f := range files {
		size += f.Size
		if date, ok := LegacyDate(f.Path); ok && (oldest.IsZero() || date.Before(oldest)) {
			oldest = date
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
