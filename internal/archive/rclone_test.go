package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/clipname"
)

const id = "0190a0b0-c0d0-7e00-8f00-000000000001"

func clip() clipname.Name {
	return clipname.Name{Camera: "Yard 🐶", StartMS: 1766340263000, Seconds: 15, Kind: "smartDetectZone (person)", EventID: id}
}

// real returns an archive in a local folder, driven by the real rclone.
func real(t *testing.T) Rclone {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("rclone is not on PATH")
		}
		t.Skip("rclone is not on PATH")
	}
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := Rclone{Bin: bin, Config: conf, Root: filepath.Join(t.TempDir(), "root")}
	if err := r.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r
}

// wrap puts a shell script in front of the real rclone; "$@" are rclone's arguments and $REAL its path.
func wrap(t *testing.T, r Rclone, script string) Rclone {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rclone")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nREAL="+r.Bin+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Bin = path
	return r
}

func local(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPutThenList(t *testing.T) {
	t.Parallel()
	r := real(t)
	if files, err := r.List(t.Context()); err != nil || len(files) != 0 {
		t.Fatalf("new archive: List() = %v, %v", files, err)
	}
	if err := r.Put(t.Context(), local(t, "footage"), clip()); err != nil {
		t.Fatal(err)
	}
	// A leftover upload is not a clip.
	if err := os.WriteFile(filepath.Join(r.Root, "incoming", "x.mp4"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := r.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != clip().Path() || files[0].Size != 7 {
		t.Errorf("List() = %+v, want only %q with 7 bytes", files, clip().Path())
	}
}

func TestPutReplacesAnOlderCopy(t *testing.T) {
	t.Parallel()
	r := real(t)
	for _, content := range []string{"first", "second one"} {
		if err := r.Put(t.Context(), local(t, content), clip()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(r.Root, clip().Path()))
	if err != nil || string(got) != "second one" {
		t.Errorf("content = %q, %v", got, err)
	}
	if files := filesUnder(t, r.Root); len(files) != 1 {
		t.Errorf("files = %q, want one", files)
	}
}

func stage(t *testing.T, err error) string {
	t.Helper()
	var se StageError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a StageError", err)
	}
	return se.Stage
}

func TestPutSizeMismatch(t *testing.T) {
	t.Parallel()
	r := real(t)
	short := wrap(t, r, `case "$*" in *--stat*) "$REAL" "$@" | sed 's/"Size": *7/"Size":6/' ;; *) exec "$REAL" "$@" ;; esac`)
	if got := stage(t, short.Put(t.Context(), local(t, "footage"), clip())); got != "verify" {
		t.Errorf("stage = %q, want verify", got)
	}
	if files := filesUnder(t, r.Root); len(files) != 0 {
		t.Errorf("left behind: %q", files)
	}
}

func TestPutUploadFails(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"copyto", "moveto"} {
		r := real(t)
		broken := wrap(t, r, `case "$*" in *`+command+`*) echo "quota exceeded" >&2; exit 1 ;; *) exec "$REAL" "$@" ;; esac`)
		err := broken.Put(t.Context(), local(t, "footage"), clip())
		if got := stage(t, err); got != "upload" {
			t.Errorf("%s: stage = %q, want upload", command, got)
		}
		if !strings.Contains(err.Error(), "quota exceeded") {
			t.Errorf("%s: the error hides rclone's message: %v", command, err)
		}
		if files, err := r.List(t.Context()); err != nil || len(files) != 0 {
			t.Errorf("%s: List() = %v, %v, want nothing saved", command, files, err)
		}
	}
}

func TestListErrors(t *testing.T) {
	t.Parallel()
	missing := real(t)
	if err := os.RemoveAll(missing.Root); err != nil {
		t.Fatal(err)
	}
	r := real(t)
	for name, a := range map[string]Rclone{
		"missing root":     missing,
		"fails part way":   wrap(t, r, `echo '[{"Path":"a","Size":1}'; echo boom >&2; exit 1`),
		"fails at the end": wrap(t, r, `echo '[{"Path":"a","Size":1}]'; exit 6`),
		"cut off":          wrap(t, r, `echo '[{"Path":"a","Size":1}'`),
		"no output":        wrap(t, r, `exit 0`),
		"null":             wrap(t, r, `echo null`),
	} {
		t.Run(name, func(t *testing.T) {
			if files, err := a.List(t.Context()); err == nil || files != nil {
				t.Errorf("List() = %v, %v, want an error and no files", files, err)
			}
		})
	}
}

func TestPutLost(t *testing.T) {
	t.Parallel()
	r := real(t)
	n := clip()
	if err := r.PutLost(t.Context(), n, "camera was offline"); err != nil {
		t.Fatal(err)
	}
	n.Lost = true
	raw, err := os.ReadFile(filepath.Join(r.Root, n.Path()))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["event_id"] != id || got["reason"] != "camera was offline" || len(got) != 3 {
		t.Errorf("record = %v", got)
	}
	if at, err := time.Parse(time.RFC3339, got["recorded_at"]); err != nil || time.Since(at) > time.Minute {
		t.Errorf("recorded_at = %q", got["recorded_at"])
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	r := real(t)
	if err := r.Put(t.Context(), local(t, "footage"), clip()); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(r.Root), "keep.mp4")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", ".", "../keep.mp4", "a/../../keep.mp4", "/keep.mp4", "Yard 🐶", "./" + clip().Path(), "Yard/../" + clip().Path()} {
		if err := r.Delete(t.Context(), p); err == nil {
			t.Errorf("Delete(%q) should fail", p)
		}
	}
	if files := filesUnder(t, filepath.Dir(r.Root)); len(files) != 2 {
		t.Errorf("files = %q, want both kept", files)
	}
	if err := r.Delete(t.Context(), clip().Path()); err != nil {
		t.Error(err)
	}
	if files, err := r.List(t.Context()); err != nil || len(files) != 0 {
		t.Errorf("after Delete: %v, %v", files, err)
	}
}

func TestCleanIncoming(t *testing.T) {
	t.Parallel()
	r := real(t)
	if err := r.CleanIncoming(t.Context(), 24*time.Hour); err != nil {
		t.Errorf("without an incoming folder: %v", err)
	}
	dir := filepath.Join(r.Root, "incoming")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{"old.mp4": 25 * time.Hour, "new.mp4": time.Hour} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, time.Now(), time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.CleanIncoming(t.Context(), 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(filesUnder(t, r.Root)); got != "[incoming/new.mp4]" {
		t.Errorf("left: %s", got)
	}
}

func TestTimeoutKillsRclone(t *testing.T) {
	t.Parallel()
	r := wrap(t, real(t), `sleep 30`)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := r.List(ctx); err == nil {
		t.Error("List() should fail")
	}
	if took := time.Since(start); took > 1100*time.Millisecond {
		t.Errorf("took %v", took)
	}
}

// rclone reads RCLONE_* variables as options, and our own settings start with RCLONE_ too.
func TestEnvironmentDoesNotReachRclone(t *testing.T) {
	r := real(t)
	t.Setenv("RCLONE_DRY_RUN", "true")
	t.Setenv("RCLONE_CONFIG", "/nonexistent")
	if err := r.Put(t.Context(), local(t, "footage"), clip()); err != nil {
		t.Fatal(err)
	}
	if files, err := r.List(t.Context()); err != nil || len(files) != 1 {
		t.Errorf("List() = %v, %v", files, err)
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()
	for root, want := range map[string]string{"remote:": "remote:a/b", "remote:/x": "remote:/x/a/b", "remote:x/": "remote:x/a/b", "/tmp/r": "/tmp/r/a/b"} {
		if got := (Rclone{Root: root}).at("a/b"); got != want {
			t.Errorf("root %q: %q, want %q", root, got, want)
		}
	}
}

func TestPutWithoutLocalFile(t *testing.T) {
	t.Parallel()
	err := real(t).Put(t.Context(), filepath.Join(t.TempDir(), "gone.mp4"), clip())
	if stage(t, err) != "upload" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v", err)
	}
}

// Only a size that was read back counts as verified.
func TestPutCannotVerify(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"rclone fails":  `echo boom >&2; exit 1`,
		"not JSON":      `echo oops`,
		"file is gone":  `echo null`,
		"empty answer":  `exit 0`,
		"other content": `echo '{}'`,
	} {
		t.Run(name, func(t *testing.T) {
			r := real(t)
			broken := wrap(t, r, `case "$*" in *--stat*) `+answer+` ;; *) exec "$REAL" "$@" ;; esac`)
			if got := stage(t, broken.Put(t.Context(), local(t, "footage"), clip())); got != "verify" {
				t.Errorf("stage = %q, want verify", got)
			}
			if files := filesUnder(t, r.Root); len(files) != 0 {
				t.Errorf("left behind: %q", files)
			}
		})
	}
}

func TestPutLostWithoutTempFolder(t *testing.T) {
	r := real(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "gone"))
	if got := stage(t, r.PutLost(t.Context(), clip(), "x")); got != "upload" {
		t.Errorf("stage = %q, want upload", got)
	}
}

func TestErrorKeepsTheEndOfTheMessage(t *testing.T) {
	t.Parallel()
	r := wrap(t, real(t), `i=0; while [ $i -lt 300 ]; do echo "line $i"; i=$((i+1)); done >&2; echo "the reason" >&2; exit 1`)
	_, err := r.List(t.Context())
	if err == nil || !strings.HasSuffix(err.Error(), "the reason") || len(err.Error()) > 600 {
		t.Errorf("err = %v", err)
	}
}
