package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
	"github.com/sharkusmanch/protect-clips/internal/worker"
)

const (
	yard = "0123456789abcdef01234567"
	bed  = "89abcdef0123456789abcdef"
	shed = "aaaaaaaaaaaaaaaaaaaaaaaa"
)

// console is a fake Protect with three cameras.
type console struct {
	*httptest.Server
	mu      sync.Mutex
	events  []map[string]any
	exports []string // camera IDs
	broken  string   // events whose export fails: their start
	video   []byte   // instead of a good clip
	down    bool     // event queries fail
}

func newConsole(t *testing.T) *console {
	c := &console{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: "x", Path: "/"})
	})
	mux.HandleFunc("GET /proxy/protect/api/cameras", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `[{"id":%q,"name":"Yard","channels":[{"id":0,"width":1920,"height":1080}]},
			{"id":%q,"name":"Bedroom","channels":[]},{"id":%q,"name":"Shed","channels":[]}]`, yard, bed, shed)
	})
	mux.HandleFunc("GET /proxy/protect/api/events", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		from, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		to, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		if c.down {
			http.Error(w, "restarting", http.StatusBadGateway)
			return
		}
		out := []map[string]any{}
		for _, e := range c.events {
			if s := e["start"].(int64); s >= from && s <= to {
				out = append(out, e)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /proxy/protect/api/video/export", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.exports = append(c.exports, r.FormValue("camera"))
		if r.FormValue("start") == c.broken {
			http.Error(w, "no footage", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		if c.video != nil {
			_, _ = w.Write(c.video)
			return
		}
		_, _ = w.Write(mp4test.Build(16*time.Second, 1920, 1080, 1000))
	})
	c.Server = httptest.NewUnstartedServer(mux)
	c.Config.ErrorLog = log.New(io.Discard, "", 0)
	c.StartTLS()
	t.Cleanup(c.Close)
	return c
}

func (c *console) add(id, camera string, ago time.Duration) int64 {
	start := time.Now().Add(-ago).UnixMilli()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, map[string]any{"id": id, "type": "motion", "camera": camera, "start": start, "end": start + 15000})
	return start
}

// change alters the event that was added last.
func (c *console) change(field string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events[len(c.events)-1][field] = value
}

type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(p) }
func (o *output) String() string              { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type fixture struct {
	app      app
	out, err *output
	root     string
	vars     map[string]string
}

func setup(t *testing.T, c *console) *fixture {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("rclone is not on PATH")
		}
		t.Skip("rclone is not on PATH")
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	conf := filepath.Join(dir, "source.conf")
	if err := os.WriteFile(conf, []byte("[clips]\ntype = alias\nremote = "+filepath.Join(dir, "store")+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(c.Certificate().Raw)
	f := &fixture{out: &output{}, err: &output{}, root: filepath.Join(dir, "store", "root"), vars: map[string]string{
		"UFP_ADDRESS": c.URL, "UFP_USERNAME": "user", "UFP_PASSWORD": "hunter2", "UFP_CERT_SHA256": hex.EncodeToString(pin[:]),
		"CAMERAS": yard, "IGNORE_CAMERAS": bed, "RCLONE_ROOT": "clips:/root", "RCLONE_CONFIG_SOURCE": conf,
	}}
	f.app = app{
		getenv: func(k string) string { return f.vars[k] }, stdout: f.out, stderr: f.err,
		public: freeAddr(t), private: freeAddr(t),
		tune: func(o *worker.Options) {
			o.FullDays, o.ExportEvery, o.FastEvery = 1, time.Millisecond, 100*time.Millisecond
		},
	}
	return f
}

func (f *fixture) run(t *testing.T, args ...string) int { return f.app.run(t.Context(), args) }

func (f *fixture) clips(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(f.root, "*", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("still not: %s", what)
}

func httpGet(addr, path string) string {
	resp, err := http.Get("http://" + addr + path)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

// Old clips in both archives are deleted, by the real rclone.
func TestServicePurges(t *testing.T) {
	for mode, done := range map[string]func(metrics, log string) bool{
		"on": func(m, _ string) bool {
			return purged(m) && strings.Contains(m, `protect_clips_archive_files{folder="old"} 3`)
		},
		"dry-run": func(m, _ string) bool { return purged(m) },
		"off":     func(m, _ string) bool { return strings.Contains(m, `protect_clips_archive_files{folder="old"} 4`) },
	} {
		t.Run(mode, func(t *testing.T) { servicePurges(t, mode, done) })
	}
}

func purged(metrics string) bool {
	return strings.Contains(metrics, `{check="purge"}`) && !strings.Contains(metrics, `{check="purge"} 0`)
}

func servicePurges(t *testing.T, mode string, done func(metrics, log string) bool) {
	c := newConsole(t)
	f := setup(t, c)
	c.add("wanted", yard, time.Minute)
	older := filepath.Join(filepath.Dir(f.root), "older")
	f.vars["PURGE"], f.vars["RETENTION_DAYS"], f.vars["RCLONE_LEGACY_ROOT"] = mode, "1000", "clips:/older"
	f.vars["TZ"] = "Asia/Kolkata"
	today, before := time.Now().UTC().Format(time.DateOnly), time.Now().AddDate(0, 0, -900).UTC().Format(time.DateOnly)
	gone := []string{filepath.Join(f.root, "Yard/2020-01-01/2020-01-01T00-00-00Z 15s motion [ancient].mp4"), filepath.Join(older, "Yard/2020-01-01/a b.mp4")}
	stays := []string{filepath.Join(f.root, "Yard/2020-01-01/notes.txt"), filepath.Join(older, "Yard", today, "a.mp4"), filepath.Join(older, "Yard", before, "a.mp4"), filepath.Join(older, "2020-01-01/a.mp4")}
	for _, p := range append(gone, stays...) {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	code := make(chan int, 1)
	go func() { code <- f.app.run(ctx, nil) }()
	eventually(t, "purged", func() bool {
		m := httpGet(f.app.public, "/metrics")
		return done(m, f.err.String()) && strings.Contains(m, `protect_clips_verified_total{camera="Yard"} 1`)
	})
	// Another round, in which a wrong mode would delete.
	time.Sleep(200 * time.Millisecond)
	m := httpGet(f.app.public, "/metrics")
	if n := map[string]string{"on": "1", "dry-run": "0", "off": "0"}[mode]; !strings.Contains(m, `protect_clips_purged_total{folder="new"} `+n) ||
		!strings.Contains(m, `protect_clips_purged_total{folder="old"} `+n) {
		t.Errorf("not %s of each are deleted: %s", n, f.err)
	}
	stop()
	if got := <-code; got != 0 {
		t.Errorf("exit code %d: %s", got, f.err)
	}
	if saved, _ := filepath.Glob(filepath.Join(f.root, "Yard/*/*+0530 15s motion [[]wanted].mp4")); len(saved) != 1 {
		t.Errorf("the name has no local time: %v", f.clips(t))
	}
	if mode != "on" {
		gone, stays = nil, append(gone, stays...)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	for _, p := range stays {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// The whole program: a fake console, the real rclone and the real ports.
func TestService(t *testing.T) {
	c := newConsole(t)
	f := setup(t, c)
	c.add("wanted", yard, time.Minute)
	c.add("private", bed, time.Minute)
	c.add("undecided", shed, time.Minute)
	c.broken = strconv.FormatInt(c.add("gone", yard, 2*time.Minute), 10)
	c.add("speech", yard, 50*time.Second)
	c.change("smartDetectTypes", []string{"alrmSpeak"})
	c.add("baby", yard, 50*time.Second)
	c.change("smartDetectTypes", []string{"alrmBabyCry"})
	c.add("door", yard, 50*time.Second)
	c.change("type", "sensorOpened")
	f.vars["MAX_EVENT_LENGTH"] = "30s"
	c.change("end", c.add("long", yard, 50*time.Second)+31_000)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	code := make(chan int, 1)
	go func() { code <- f.app.run(ctx, nil) }()

	eventually(t, "clip saved", func() bool { return len(f.clips(t)) == 1 })
	if p := f.clips(t)[0]; !strings.HasSuffix(p, " 15s motion [wanted].mp4") || filepath.Base(filepath.Dir(filepath.Dir(p))) != "Yard" {
		t.Errorf("saved %q", p)
	}
	eventually(t, "metrics", func() bool {
		m := httpGet(f.app.public, "/metrics")
		return strings.Contains(m, `protect_clips_missing{camera="Yard",reason="download"} 1`) &&
			strings.Contains(m, `protect_clips_missing{camera="Shed",reason="camera_held"} 1`) &&
			strings.Contains(m, `protect_clips_missing{camera="Yard",reason="too_long"} 1`) &&
			strings.Contains(m, `protect_clips_events_excluded_total{reason="detection_type"} 2`) &&
			strings.Contains(m, `protect_clips_events_excluded_total{reason="event_type"} 1`) &&
			!strings.Contains(m, "protect_clips_unknown_type_total") &&
			strings.Contains(m, `protect_clips_protect_requests_total{call="export",code="404"} 1`) &&
			strings.Contains(m, `protect_clips_verified_total{camera="Yard"} 1`)
	})
	if got := httpGet(f.app.public, "/livez"); got != "ok\n" {
		t.Errorf("/livez = %q", got)
	}
	if got := httpGet(f.app.public, "/status"); !strings.Contains(got, `"event_id":"gone"`) || strings.Contains(got, "Bedroom") {
		t.Errorf("/status = %s", got)
	}

	if got := f.run(t, "accept", "nope", "--reason", "x"); got != 1 || !strings.Contains(f.err.String(), "nope is not missing") {
		t.Errorf("accept of an unknown event = %d, %s", got, f.err)
	}
	cli := f.app
	cli.stdout = &output{}
	if got := cli.run(t.Context(), []string{"accept", "gone", "--reason", "camera was offline"}); got != 0 {
		t.Errorf("accept = %d, %s", got, f.err)
	}
	if n := len(f.clips(t)); n != 2 {
		t.Errorf("%d files, want the clip and the record", n)
	}
	stop()
	select {
	case got := <-code:
		if got != 0 {
			t.Errorf("exit code %d: %s", got, f.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
	if got := fmt.Sprint(c.exports); got != fmt.Sprint([]string{yard, yard}) {
		t.Errorf("exports = %v, want only the wanted clip and the broken one", got)
	}
	if left, _ := os.ReadDir(os.TempDir()); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	for name, text := range map[string]string{"stdout": f.out.String(), "stderr": f.err.String()} {
		if strings.Contains(text, "hunter2") {
			t.Errorf("the password is in %s", name)
		}
	}
	for line := range strings.Lines(f.out.String()) {
		if !json.Valid([]byte(line)) {
			t.Errorf("log line is not JSON: %s", line)
		}
	}
}

func TestCheckChangesNothing(t *testing.T) {
	c := newConsole(t)
	f := setup(t, c)
	c.add("older", yard, 3*time.Hour)
	c.add("wanted", yard, 26*time.Hour)
	c.add("private", bed, time.Minute)
	f.vars["CAMERAS"] += " bbbbbbbbbbbbbbbbbbbbbbbb"
	if err := os.MkdirAll(f.root, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := f.run(t, "check"); got != 0 {
		t.Fatalf("check = %d\n%s%s", got, f.out, f.err)
	}
	for _, want := range []string{"approved  " + yard + "  Yard  1920x1080", "excluded  " + bed, "held      " + shed + "  Shed", "missing   bbbbbbbbbbbbbbbbbbbbbbbb", "older", "16s, 1920x1080", "0 files"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("no %q in\n%s", want, f.out)
		}
	}
	if strings.Contains(f.out.String(), "Bedroom") {
		t.Error("named an excluded camera")
	}
	if len(c.exports) != 1 || c.exports[0] != yard {
		t.Errorf("exports = %v", c.exports)
	}
	if left, _ := filepath.Glob(filepath.Join(f.root, "*")); len(left) != 0 {
		t.Errorf("wrote %q", left)
	}
	if left, _ := os.ReadDir(os.TempDir()); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestCheckShowsTheOlderArchive(t *testing.T) {
	c := newConsole(t)
	f := setup(t, c)
	c.add("wanted", yard, time.Hour)
	older := filepath.Join(filepath.Dir(f.root), "older")
	f.vars["RCLONE_LEGACY_ROOT"] = "clips:/older"
	for _, p := range []string{f.root, older} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string) {
		p = filepath.Join(older, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	write("clips/Yard/2025-01-01/a.mp4")
	if got := f.run(t, "check"); got != 1 || !strings.Contains(f.err.String(), "RCLONE_LEGACY_ROOT") {
		t.Errorf("a folder without camera/YYYY-MM-DD/file: check = %d, %s", got, f.err)
	}
	write("Yard/2025-01-01/a.mp4")
	if got := f.run(t, "check"); got != 0 || !strings.Contains(f.out.String(), "older archive: 2 files, 1 of them without a date") {
		t.Errorf("check = %d\n%s%s", got, f.out, f.err)
	}
	f.vars["RCLONE_LEGACY_ROOT"] = "clips:/typo"
	if got := f.run(t, "check"); got != 1 || !strings.Contains(f.err.String(), "directory not found") {
		t.Errorf("a folder that does not exist: check = %d, %s", got, f.err)
	}
}

func TestCheckFails(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*fixture, *console)
		want   string
	}{
		"wrong certificate": {func(f *fixture, _ *console) { f.vars["UFP_CERT_SHA256"] = strings.Repeat("ab", 32) }, "certificate"},
		"bad setting":       {func(f *fixture, _ *console) { f.vars["CAMERAS"] = "" }, "CAMERAS"},
		"events fail":       {func(_ *fixture, c *console) { c.down = true }, "502"},
		"bad video":         {func(_ *fixture, c *console) { c.video = []byte("not a video, really") }, "mp4"},
		"no archive folder": {func(*fixture, *console) {}, "directory not found"},
		"no event": {func(f *fixture, c *console) {
			_ = os.MkdirAll(f.root, 0o700)
			c.events = nil
		}, "no wanted event"},
		"export fails": {func(f *fixture, c *console) {
			_ = os.MkdirAll(f.root, 0o700)
			c.broken = strconv.FormatInt(c.events[0]["start"].(int64), 10)
		}, "404"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newConsole(t)
			f := setup(t, c)
			c.add("a", yard, time.Hour)
			tt.change(f, c)
			if got := f.run(t, "check"); got != 1 || !strings.Contains(f.err.String(), tt.want) {
				t.Errorf("check = %d, %s, want %q", got, f.err, tt.want)
			}
		})
	}
}

func TestStartFails(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for name, tt := range map[string]struct {
		change func(*fixture)
		want   string
	}{
		"bad setting":       {func(f *fixture) { f.vars["CAMERAS"] = "" }, "CAMERAS"},
		"bad pin":           {func(f *fixture) { f.vars["UFP_CERT_SHA256"] = "abcd" }, "SHA-256"},
		"no rclone config":  {func(f *fixture) { f.vars["RCLONE_CONFIG_SOURCE"] = "/nonexistent" }, "/nonexistent"},
		"public port used":  {func(f *fixture) { f.app.public = busy.Addr().String() }, "address already in use"},
		"private port used": {func(f *fixture) { f.app.private = busy.Addr().String() }, "address already in use"},
		"no temp folder":    {func(*fixture) { t.Setenv("TMPDIR", "/nonexistent") }, "/nonexistent"},
		"no rclone":         {func(*fixture) { t.Setenv("PATH", "/nonexistent") }, "rclone"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, newConsole(t))
			path, tmp := os.Getenv("PATH"), os.Getenv("TMPDIR")
			tt.change(f)
			got := f.run(t)
			os.Setenv("PATH", path)
			os.Setenv("TMPDIR", tmp)
			if got != 1 || !strings.Contains(f.err.String(), tt.want) {
				t.Errorf("exit code %d, %s, want %q", got, f.err, tt.want)
			}
		})
	}
}

func TestCommandLine(t *testing.T) {
	f := &fixture{out: &output{}, err: &output{}}
	f.app = app{getenv: func(string) string { return "" }, stdout: f.out, stderr: f.err, private: "127.0.0.1:1"}
	if got := f.run(t, "version"); got != 0 || f.out.String() != "dev\n" {
		t.Errorf("version = %d, %q", got, f.out)
	}
	for _, args := range [][]string{{"help"}, {"accept"}, {"accept", "abc"}, {"accept", "abc", "--reason", " "}, {"accept", "--reason", "x"},
		{"accept", "abc", "--reason", "x", "y"}, {"accept", "abc", "--nope"}, {"version", "x"}, {"check", "x"}} {
		if got := f.run(t, args...); got != 2 {
			t.Errorf("%q = %d, want 2", args, got)
		}
	}
	if !strings.Contains(f.err.String(), "usage") {
		t.Errorf("no usage in %s", f.err)
	}
	if got := f.run(t, "accept", "abc", "--reason", "x"); got != 1 || !strings.Contains(f.err.String(), "refused") {
		t.Errorf("accept without a running service = %d, %s", got, f.err)
	}
}
