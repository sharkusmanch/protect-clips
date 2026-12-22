// Package archive keeps clips on a remote through the rclone program.
//
// A clip is uploaded to incoming/, its size is checked there, and only then is it moved to its
// final name. So a file with a final name is a complete clip.
package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/clipname"
)

// An upload, its check and its move together must stay below the 10 minutes after which /livez
// reports the service as stuck.
const (
	listTimeout   = 2 * time.Minute
	uploadTimeout = 7 * time.Minute
	quickTimeout  = time.Minute // stat, move, delete, mkdir

	exitDirNotFound = 3
)

// File is a file in the archive.
type File struct {
	Path string
	Size int64
}

// Rclone is an archive under Root, a folder on an rclone remote.
type Rclone struct{ Bin, Config, Root string }

// StageError says which part of an upload failed: "upload" or "verify".
type StageError struct {
	Stage string
	Err   error
}

func (e StageError) Error() string { return e.Stage + ": " + e.Err.Error() }
func (e StageError) Unwrap() error { return e.Err }

// Init creates the archive's folder, so that List can tell an empty archive from a missing one.
func (r Rclone) Init(ctx context.Context) error {
	_, err := r.run(ctx, quickTimeout, "mkdir", r.at(""))
	return err
}

// List returns every file except those still in incoming/. After an error it returns no files.
func (r Rclone) List(ctx context.Context) ([]File, error) {
	out, err := r.run(ctx, listTimeout, "lsjson", "-R", "--files-only", "--fast-list", "--no-mimetype", "--no-modtime",
		"--exclude", "/"+clipname.Incoming+"/**", r.at(""))
	if err != nil {
		return nil, err
	}
	var files []File
	if err := json.Unmarshal(out, &files); err != nil {
		return nil, fmt.Errorf("rclone lsjson: %w", err)
	}
	if files == nil {
		return nil, errors.New("rclone lsjson: the answer is not a list")
	}
	return files, nil
}

// Put uploads a local file under n's name. That name never holds a partial file.
func (r Rclone) Put(ctx context.Context, local string, n clipname.Name) error {
	final := n.Path()
	incoming := path.Join(clipname.Incoming, n.EventID+path.Ext(final))
	info, err := os.Stat(local)
	if err != nil {
		return StageError{"upload", err}
	}
	if _, err := r.run(ctx, uploadTimeout, "copyto", local, r.at(incoming)); err != nil {
		return StageError{"upload", err}
	}
	if err := r.verify(ctx, incoming, info.Size()); err != nil {
		// The next attempt overwrites this file anyway, so failing to delete it does no harm.
		_ = r.Delete(ctx, incoming)
		return StageError{"verify", err}
	}
	if _, err := r.run(ctx, quickTimeout, "moveto", r.at(incoming), r.at(final)); err != nil {
		return StageError{"upload", err}
	}
	return nil
}

func (r Rclone) verify(ctx context.Context, p string, want int64) error {
	out, err := r.run(ctx, quickTimeout, "lsjson", "--stat", "--no-mimetype", "--no-modtime", r.at(p))
	if err != nil {
		return err
	}
	var f *File
	if err := json.Unmarshal(out, &f); err != nil {
		return fmt.Errorf("rclone lsjson: %w", err)
	}
	if f == nil {
		return errors.New("the uploaded file is not there")
	}
	if f.Size != want {
		return fmt.Errorf("the uploaded file has %d bytes instead of %d", f.Size, want)
	}
	return nil
}

// PutLost records that an event's footage could not be saved, and why.
func (r Rclone) PutLost(ctx context.Context, n clipname.Name, reason string) error {
	n.Lost = true
	body, _ := json.Marshal(map[string]string{ // strings always marshal
		"event_id":    n.EventID,
		"reason":      reason,
		"recorded_at": time.Now().UTC().Format(time.RFC3339),
	})
	dir, err := os.MkdirTemp("", "lost-")
	if err != nil {
		return StageError{"upload", err}
	}
	defer os.RemoveAll(dir)
	local := filepath.Join(dir, "lost.json")
	if err := os.WriteFile(local, body, 0o600); err != nil {
		return StageError{"upload", err}
	}
	return r.Put(ctx, local, n)
}

// Delete deletes one file. p is a path as returned by List.
func (r Rclone) Delete(ctx context.Context, p string) error {
	if p == "." || p != path.Clean(p) || !filepath.IsLocal(p) {
		return fmt.Errorf("refusing to delete %q", p)
	}
	_, err := r.run(ctx, quickTimeout, "deletefile", r.at(p))
	return err
}

// CleanIncoming deletes uploads that were abandoned longer than olderThan ago.
func (r Rclone) CleanIncoming(ctx context.Context, olderThan time.Duration) error {
	_, err := r.run(ctx, quickTimeout, "delete", "--min-age", olderThan.String(), r.at(clipname.Incoming))
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == exitDirNotFound {
		return nil // nothing was ever uploaded
	}
	return err
}

// at returns the remote path of p, which may be empty for the archive itself.
func (r Rclone) at(p string) string {
	if p == "" {
		return r.Root
	}
	if strings.HasSuffix(r.Root, ":") || strings.HasSuffix(r.Root, "/") {
		return r.Root + p
	}
	return r.Root + "/" + p
}

func (r Rclone) run(ctx context.Context, limit time.Duration, command string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args = append([]string{command, "--config", r.Config, "--retries", "1", "--low-level-retries", "3",
		"--contimeout", "30s", "--timeout", "2m"}, args...)
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Env = environment()
	cmd.WaitDelay = 500 * time.Millisecond // a child that keeps the output open must not hold us up
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.Bytes()
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("rclone %s: %w: %s", command, err, strings.TrimSpace(strings.ToValidUTF8(string(msg), "")))
	}
	return stdout.Bytes(), nil
}

// environment leaves out RCLONE_* variables, which rclone would read as options.
func environment() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RCLONE_") {
			out = append(out, kv)
		}
	}
	return out
}
