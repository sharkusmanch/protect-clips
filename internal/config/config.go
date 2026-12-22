// Package config reads the service's settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the image has no time zones
)

// Config is a complete, checked configuration.
type Config struct {
	URL, Username, Password, CertSHA256 string

	Cameras       map[string]bool // IDs whose clips are saved
	IgnoreCameras map[string]bool // IDs whose clips are never saved

	RcloneRoot         string // the archive's folder, such as remote:/clips
	RcloneConfigSource string // may be read-only
	MaxEventLength     time.Duration
	Zone               *time.Location // of the times in file names

	Purge            string // "off", "dry-run" or "on"
	RetentionDays    int
	RcloneLegacyRoot string // an older archive to purge as well; may be empty
}

// The full check looks back 31 days. With less than that, it would save a purged clip again.
const minRetention, maxRetention = 32, 36500

// maxEventLength keeps events well inside the 6 hours the fast check looks back, and a clip inside
// the 5 minutes an export may take.
const maxEventLength = time.Hour

// Protect uses the first form for cameras, and the second one for newer objects of other kinds.
var cameraID = regexp.MustCompile(`^([0-9a-f]{24}|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

// Load reads and checks all settings. The error lists every mistake, and never shows a value of a
// secret.
func Load(getenv func(string) string) (Config, error) {
	var errs []error
	fail := func(name, format string, args ...any) {
		errs = append(errs, fmt.Errorf(name+": "+format, args...))
	}
	required := func(name string) string {
		if strings.TrimSpace(getenv(name)) == "" {
			fail(name, "is required")
		}
		return getenv(name)
	}
	or := func(name, value string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return value
	}
	ids := func(name string) map[string]bool {
		out := map[string]bool{}
		for _, id := range strings.FieldsFunc(getenv(name), func(r rune) bool { return strings.ContainsRune(", ;\t\r\n", r) }) {
			if !cameraID.MatchString(id) {
				fail(name, "%q is not a camera ID (24 hex characters or a UUID)", id)
			}
			out[id] = true
		}
		return out
	}

	c := Config{
		Username: required("UFP_USERNAME"), Password: required("UFP_PASSWORD"),
		CertSHA256: strings.TrimSpace(required("UFP_CERT_SHA256")),
		Cameras:    ids("CAMERAS"), IgnoreCameras: ids("IGNORE_CAMERAS"),
		RcloneRoot:         strings.TrimSpace(required("RCLONE_ROOT")),
		RcloneLegacyRoot:   strings.TrimSpace(getenv("RCLONE_LEGACY_ROOT")),
		Purge:              or("PURGE", "off"),
		RcloneConfigSource: or("RCLONE_CONFIG_SOURCE", "/etc/rclone/rclone.conf"),
	}
	if addr := strings.TrimSpace(required("UFP_ADDRESS")); addr != "" {
		u, err := consoleURL(addr)
		if err != nil {
			fail("UFP_ADDRESS", "%w", err)
		}
		c.URL = u
	}
	if len(c.Cameras) == 0 {
		fail("CAMERAS", "names no camera")
	}
	for id := range c.IgnoreCameras {
		if c.Cameras[id] {
			fail("IGNORE_CAMERAS", "%s is in CAMERAS too", id)
		}
	}
	remote, folder := split(c.RcloneRoot)
	if c.RcloneRoot != "" && folder == "/" {
		fail("RCLONE_ROOT", "must be a folder, not a whole remote")
	}
	if c.RcloneLegacyRoot != "" {
		switch r, f := split(c.RcloneLegacyRoot); {
		case f == "/":
			fail("RCLONE_LEGACY_ROOT", "must be a folder, not a whole remote")
		case r == remote && (strings.HasPrefix(f+"/", folder+"/") || strings.HasPrefix(folder+"/", f+"/")):
			fail("RCLONE_LEGACY_ROOT", "must be outside RCLONE_ROOT, and the other way round")
		}
	}
	switch c.Purge {
	case "off", "dry-run", "on":
	default:
		fail("PURGE", "must be off, dry-run or on")
	}
	var err error
	zone := strings.TrimSpace(getenv("TZ"))
	if c.Zone, err = time.LoadLocation(zone); err != nil || zone == "Local" {
		fail("TZ", "%q is not a time zone such as Europe/Berlin", zone)
	}
	if c.RetentionDays, err = strconv.Atoi(or("RETENTION_DAYS", "365")); err != nil || c.RetentionDays < minRetention || c.RetentionDays > maxRetention {
		fail("RETENTION_DAYS", "must be a number of days from %d to %d", minRetention, maxRetention)
	}
	if c.MaxEventLength, err = time.ParseDuration(or("MAX_EVENT_LENGTH", "15m")); err != nil || c.MaxEventLength <= 0 || c.MaxEventLength > maxEventLength {
		fail("MAX_EVENT_LENGTH", "must be a duration such as 15m, up to %v", maxEventLength)
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

// split splits an rclone path into its remote and a folder that starts with a slash.
func split(root string) (remote, folder string) {
	i := strings.LastIndex(root, ":") + 1
	return root[:i], path.Clean("/" + root[i:])
}

func consoleURL(addr string) (string, error) {
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" {
		return "", errors.New("must be a host name or address, with an optional port") // no value: it may hold a password
	}
	return "https://" + u.Host, nil
}
