// Protect-clips copies the clips of a UniFi Protect console to an rclone remote, checks each one and
// reports any that are missing. See the README.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/archive"
	"github.com/sharkusmanch/protect-clips/internal/config"
	"github.com/sharkusmanch/protect-clips/internal/event"
	"github.com/sharkusmanch/protect-clips/internal/metrics"
	"github.com/sharkusmanch/protect-clips/internal/mp4"
	"github.com/sharkusmanch/protect-clips/internal/protect"
	"github.com/sharkusmanch/protect-clips/internal/web"
	"github.com/sharkusmanch/protect-clips/internal/worker"
)

var version = "dev" // set by the release build

const usage = `usage:
  protect-clips                                  run the service
  protect-clips check                            test the settings; saves nothing
  protect-clips accept <event id> --reason "..." give up on a missing clip
  protect-clips version
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := app{getenv: os.Getenv, stdout: os.Stdout, stderr: os.Stderr, public: ":8080", private: "127.0.0.1:8081"}
	os.Exit(a.run(ctx, os.Args[1:]))
}

// app is the program and its surroundings.
type app struct {
	getenv          func(string) string
	stdout, stderr  io.Writer
	public, private string                // listen addresses; private must be a loopback one
	tune            func(*worker.Options) // for tests; may be nil
}

var errUsage = errors.New("wrong arguments")

// run returns the exit code: 0, 1 for a failure or 2 for wrong arguments.
func (a app) run(ctx context.Context, args []string) int {
	err := errUsage
	switch {
	case len(args) == 0:
		err = a.serve(ctx)
	case args[0] == "accept":
		err = a.accept(ctx, args[1:])
	case args[0] == "check" && len(args) == 1:
		err = a.check(ctx)
	case args[0] == "version" && len(args) == 1:
		_, err = fmt.Fprintln(a.stdout, version)
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(a.stderr, usage)
		return 2
	}
	fmt.Fprintln(a.stderr, "protect-clips:", err)
	return 1
}

// parts is what serve and check share.
type parts struct {
	cfg    config.Config
	policy event.Policy
	client *protect.Client
	store  archive.Rclone
	legacy *archive.Rclone // nil without one
}

// build prepares everything. cleanup removes the copy of the rclone configuration.
func (a app) build(m *metrics.Metrics) (p parts, cleanup func(), err error) {
	cfg, err := config.Load(a.getenv)
	if err != nil {
		return p, nil, err
	}
	client, err := protect.New(protect.Config{
		BaseURL: cfg.URL, Username: cfg.Username, Password: cfg.Password, CertSHA256: cfg.CertSHA256,
		OnRequest: func(call string, code int) { m.ProtectRequests.WithLabelValues(call, fmt.Sprint(code)).Inc() },
	})
	if err != nil {
		return p, nil, err
	}
	bin, err := exec.LookPath("rclone")
	if err != nil {
		return p, nil, err
	}
	// rclone wants to write to its configuration, and a mounted secret is read-only.
	conf, err := os.ReadFile(cfg.RcloneConfigSource)
	if err != nil {
		return p, nil, err
	}
	dir, err := os.MkdirTemp("", "rclone-")
	if err != nil {
		return p, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "rclone.conf")
	if err := os.WriteFile(path, conf, 0o600); err != nil {
		cleanup()
		return p, nil, err
	}
	set := func(list []string) map[string]bool {
		out := map[string]bool{}
		for _, s := range list {
			out[s] = true
		}
		return out
	}
	store := archive.Rclone{Bin: bin, Config: path, Root: cfg.RcloneRoot}
	var legacy *archive.Rclone
	if cfg.RcloneLegacyRoot != "" {
		legacy = &archive.Rclone{Bin: bin, Config: path, Root: cfg.RcloneLegacyRoot}
	}
	return parts{
		cfg: cfg, client: client, store: store, legacy: legacy,
		policy: event.Policy{
			Approved: cfg.Cameras, Ignored: cfg.IgnoreCameras,
			ExcludedTypes: set(event.DefaultExcludedTypes), ExcludedDetections: set(event.DefaultExcludedDetections),
			KnownTypes: set(event.DefaultKnownTypes),
		},
	}, cleanup, nil
}

func (a app) serve(ctx context.Context) error {
	log := slog.New(slog.NewJSONHandler(a.stdout, nil))
	m := metrics.New()
	p, cleanup, err := a.build(m)
	if err != nil {
		return err
	}
	defer cleanup()
	opt := worker.DefaultOptions()
	opt.Policy, opt.MaxLength, opt.Zone = p.policy, p.cfg.MaxEventLength, p.cfg.Zone
	opt.Purge, opt.KeepDays = p.cfg.Purge, p.cfg.RetentionDays
	if p.legacy != nil {
		opt.Legacy = p.legacy
	}
	if a.tune != nil {
		a.tune(&opt)
	}
	heart := &web.Heart{}
	w := worker.New(p.client, p.store, m, heart, log, opt)

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	failed := make(chan error, 2)
	for addr, h := range map[string]http.Handler{a.public: web.Public(m, heart, w.Status, time.Now), a.private: web.Private(w.Accept)} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		defer srv.Close()
		go func() {
			failed <- srv.Serve(l)
			stop()
		}()
	}
	log.Info("started", "version", version, "cameras", len(p.cfg.Cameras), "ignored_cameras", len(p.cfg.IgnoreCameras),
		"time_zone", p.cfg.Zone.String(), "purge", p.cfg.Purge, "retention_days", p.cfg.RetentionDays)
	_ = w.Run(ctx) // it only ever ends with the context
	select {
	case err := <-failed:
		return fmt.Errorf("web server: %w", err)
	default:
		log.Info("stopped")
		return nil
	}
}

// check tries every step but the upload.
func (a app) check(ctx context.Context) error {
	p, cleanup, err := a.build(metrics.New())
	if err != nil {
		return err
	}
	defer cleanup()
	cameras, err := p.client.Cameras(ctx)
	if err != nil {
		return err
	}
	unlisted := maps.Clone(p.cfg.Cameras)
	for _, c := range cameras {
		delete(unlisted, c.ID)
		switch {
		case p.policy.Ignored[c.ID]:
			fmt.Fprintf(a.stdout, "excluded  %s\n", c.ID)
		case p.policy.Approved[c.ID]:
			fmt.Fprintf(a.stdout, "approved  %s  %s  %dx%d\n", c.ID, c.Name, c.Width, c.Height)
		default:
			fmt.Fprintf(a.stdout, "held      %s  %s\n", c.ID, c.Name)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(unlisted)) {
		fmt.Fprintf(a.stdout, "missing   %s  (approved, but Protect does not list it)\n", id)
	}
	fmt.Fprintf(a.stdout, "certificate valid until %s\n", p.client.CertificateExpiry().Format(time.DateOnly))

	e, err := a.newestWanted(ctx, p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "check-*.mp4")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := p.client.Export(ctx, e.CameraID, e.StartMS, e.EndMS, tmp)
	if err != nil {
		return err
	}
	info, err := mp4.Probe(tmp)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "downloaded %s (%d s): %v, %dx%d, %d bytes\n", e.ID, e.Seconds(), info.Duration.Round(time.Second), info.Width, info.Height, size)

	files, err := p.store.List(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "archive: %d files\n", len(files))
	if p.legacy != nil {
		if err := a.checkLegacy(ctx, p.legacy); err != nil {
			return fmt.Errorf("RCLONE_LEGACY_ROOT: %w", err)
		}
	}
	fmt.Fprintln(a.stdout, "nothing was uploaded")
	return nil
}

func (a app) checkLegacy(ctx context.Context, legacy worker.Legacy) error {
	files, err := legacy.List(ctx)
	if err != nil {
		return err
	}
	undated := 0
	for _, f := range files {
		if _, ok := worker.LegacyDate(f.Path); !ok {
			undated++
		}
	}
	if undated > 0 && undated == len(files) {
		return worker.ErrNoDates
	}
	fmt.Fprintf(a.stdout, "older archive: %d files, %d of them without a date\n", len(files), undated)
	return nil
}

// newestWanted prints the last day's events and returns the newest one we would save.
func (a app) newestWanted(ctx context.Context, p parts) (event.Event, error) {
	const day = 24 * time.Hour
	now := time.Now()
	for i := range time.Duration(7) {
		events, err := p.client.Events(ctx, now.Add(-(i+1)*day), now.Add(-i*day))
		if err != nil {
			return event.Event{}, err
		}
		var newest event.Event
		decisions := map[event.Decision]int{}
		for _, e := range events {
			d := p.policy.Decide(e)
			decisions[d]++
			if d == event.Want && e.EndMS > 0 && e.StartMS > newest.StartMS && now.Sub(time.UnixMilli(e.EndMS)) > time.Minute {
				newest = e
			}
		}
		fmt.Fprintf(a.stdout, "events %d to %d days ago: %v\n", i, i+1, decisions)
		if newest.ID != "" {
			return newest, nil
		}
	}
	return event.Event{}, errors.New("no wanted event in the last 7 days")
}

// accept asks the running service, which is the only one to write to the archive.
func (a app) accept(ctx context.Context, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errUsage
	}
	f := flag.NewFlagSet("accept", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	reason := f.String("reason", "", "")
	if err := f.Parse(args[1:]); err != nil || f.NArg() > 0 || strings.TrimSpace(*reason) == "" {
		return errUsage
	}
	body := url.Values{"event_id": {args[0]}, "reason": {*reason}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+a.private+"/accept", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("is the service running? %w", err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(answer)))
	}
	fmt.Fprintln(a.stdout, "recorded as lost")
	return nil
}
