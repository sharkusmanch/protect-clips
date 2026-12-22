package config

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	idA = "0123456789abcdef01234567"
	idB = "89abcdef0123456789abcdef"
	idC = "aaaaaaaaaaaaaaaaaaaaaaaa"
)

func env(change map[string]string) func(string) string {
	vars := map[string]string{
		"UFP_ADDRESS": "192.0.2.1", "UFP_USERNAME": "user", "UFP_PASSWORD": "hunter2 secret",
		"UFP_CERT_SHA256": strings.Repeat("ab", 32), "CAMERAS": idA, "RCLONE_ROOT": "remote:/clips",
	}
	maps.Copy(vars, change)
	return func(k string) string { return vars[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.URL != "https://192.0.2.1" || c.Username != "user" || c.Password != "hunter2 secret" || c.CertSHA256 != strings.Repeat("ab", 32) ||
		c.RcloneRoot != "remote:/clips" || c.RcloneConfigSource != "/etc/rclone/rclone.conf" || c.MaxEventLength != 15*time.Minute ||
		fmt.Sprint(c.Cameras) != "map["+idA+":true]" || len(c.IgnoreCameras) != 0 ||
		c.Zone != time.UTC || c.Purge != "off" || c.RetentionDays != 365 || c.RcloneLegacyRoot != "" {
		t.Errorf("config = %+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, err := Load(env(map[string]string{"RCLONE_CONFIG_SOURCE": "/x", "MAX_EVENT_LENGTH": "20m", "UFP_ADDRESS": " https://udm.example:8443/ "}))
	if err != nil || c.RcloneConfigSource != "/x" || c.MaxEventLength != 20*time.Minute || c.URL != "https://udm.example:8443" {
		t.Errorf("config = %+v, %v", c, err)
	}
}

func TestTimeZone(t *testing.T) {
	for _, tz := range []string{"America/Los_Angeles", " Europe/Berlin ", "UTC"} {
		c, err := Load(env(map[string]string{"TZ": tz}))
		if err != nil || c.Zone.String() != strings.TrimSpace(tz) {
			t.Errorf("TZ=%q: %v, %v", tz, c.Zone, err)
		}
	}
}

func TestPurgeSettings(t *testing.T) {
	for _, mode := range []string{"off", "dry-run", "on"} {
		c, err := Load(env(map[string]string{"PURGE": mode, "RETENTION_DAYS": "32", "RCLONE_LEGACY_ROOT": " remote:/old "}))
		if err != nil || c.Purge != mode || c.RetentionDays != 32 || c.RcloneLegacyRoot != "remote:/old" {
			t.Errorf("config = %+v, %v", c, err)
		}
	}
}

// One archive inside the other would be purged by the other's rule.
func TestArchivesMustNotOverlap(t *testing.T) {
	for _, tt := range []struct {
		root, legacy string
		ok           bool
	}{
		{"remote:/clips", "remote:/clips", false}, {"remote:/clips", "remote:clips/", false}, {"remote:/clips", "remote:/clips//", false},
		{"remote:/clips", "remote:/clips/old", false}, {"remote:/clips/new", "remote:/clips", false}, {"/data/clips", "/data", false},
		{"remote:/a/../clips", "remote:/clips", false},
		{"remote:/clips", "remote:/clips-old", true}, {"remote:/clips", "other:/clips", true}, {"remote:/clips", "/clips", true},
	} {
		_, err := Load(env(map[string]string{"RCLONE_ROOT": tt.root, "RCLONE_LEGACY_ROOT": tt.legacy}))
		if (err == nil) != tt.ok || err != nil && !strings.Contains(err.Error(), "RCLONE_LEGACY_ROOT") {
			t.Errorf("%s and %s: %v", tt.root, tt.legacy, err)
		}
	}
}

// The old tool once ignored a comma-separated list and backed up every camera.
func TestIDLists(t *testing.T) {
	want := fmt.Sprint(map[string]bool{idA: true, idB: true})
	for _, list := range []string{idA + "," + idB, idA + " " + idB, idA + ", " + idB + "\n", "\n" + idA + "\n" + idB, idA + ",," + idB + "," + idA, idA + ";" + idB} {
		c, err := Load(env(map[string]string{"CAMERAS": list, "IGNORE_CAMERAS": idC}))
		if err != nil {
			t.Errorf("%q: %v", list, err)
			continue
		}
		if got := fmt.Sprint(c.Cameras); got != want {
			t.Errorf("%q: %s, want %s", list, got, want)
		}
		if !c.IgnoreCameras[idC] || len(c.IgnoreCameras) != 1 {
			t.Errorf("ignored = %v", c.IgnoreCameras)
		}
	}
}

// Protect gives new events such IDs already.
func TestUUIDCameraID(t *testing.T) {
	const uuid = "0190a0b0-c0d0-7e00-8f00-000000000001"
	c, err := Load(env(map[string]string{"CAMERAS": idA + "," + uuid}))
	if err != nil || !c.Cameras[uuid] || len(c.Cameras) != 2 {
		t.Errorf("cameras = %v, %v", c.Cameras, err)
	}
	if _, err := Load(env(map[string]string{"CAMERAS": uuid[1:]})); err == nil {
		t.Error("a cut-off ID was accepted")
	}
}

func TestLoadRejects(t *testing.T) {
	for _, tt := range []struct{ name, value string }{
		{"UFP_ADDRESS", ""}, {"UFP_ADDRESS", "http://192.0.2.1"}, {"UFP_ADDRESS", "bad host"}, {"UFP_ADDRESS", "https://"},
		{"UFP_ADDRESS", "192.0.2.1/path"}, {"UFP_ADDRESS", "user:x@192.0.2.1"},
		{"UFP_USERNAME", ""}, {"UFP_PASSWORD", " "}, {"UFP_CERT_SHA256", ""},
		{"RCLONE_ROOT", ""}, {"RCLONE_ROOT", "remote:"}, {"RCLONE_ROOT", "remote:/"}, {"RCLONE_ROOT", "/"},
		{"CAMERAS", ""}, {"CAMERAS", " , "}, {"CAMERAS", "Yard"}, {"CAMERAS", idA + "," + idB[1:]}, {"CAMERAS", idA + idB}, {"CAMERAS", strings.ToUpper(idA)},
		{"IGNORE_CAMERAS", "Yard"}, {"IGNORE_CAMERAS", idA},
		{"TZ", "Amerika/Los_Angeles"}, {"TZ", "Local"}, {"TZ", "PST"}, {"TZ", "../etc/passwd"},
		{"PURGE", "yes"}, {"PURGE", "ON"}, {"PURGE", "true"},
		{"RETENTION_DAYS", "31"}, {"RETENTION_DAYS", "0"}, {"RETENTION_DAYS", "-365"}, {"RETENTION_DAYS", "1y"}, {"RETENTION_DAYS", "36501"},
		{"RCLONE_LEGACY_ROOT", "remote:"}, {"RCLONE_LEGACY_ROOT", "remote:/"}, {"RCLONE_LEGACY_ROOT", "/"},
		{"MAX_EVENT_LENGTH", "15"}, {"MAX_EVENT_LENGTH", "-1m"}, {"MAX_EVENT_LENGTH", "2h"},
	} {
		_, err := Load(env(map[string]string{tt.name: tt.value}))
		if err == nil {
			t.Errorf("%s=%q was accepted", tt.name, tt.value)
			continue
		}
		if !strings.Contains(err.Error(), tt.name) {
			t.Errorf("%s=%q: the message does not name it: %v", tt.name, tt.value, err)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the message shows the password: %v", err)
		}
	}
}

// All mistakes at once, not one per restart.
func TestAllMistakesAreReported(t *testing.T) {
	_, err := Load(func(string) string { return "" })
	for _, name := range []string{"UFP_ADDRESS", "UFP_USERNAME", "UFP_PASSWORD", "UFP_CERT_SHA256", "CAMERAS", "RCLONE_ROOT"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s is not in %v", name, err)
		}
	}
}

// The reference lists exactly the settings that are read.
func TestSettingsAreDocumented(t *testing.T) {
	read := map[string]bool{}
	good := env(nil)
	if _, err := Load(func(name string) string { read[name] = true; return good(name) }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../docs/reference/settings.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([A-Z0-9_]+)` \\|").FindAllStringSubmatch(string(raw), -1) {
		documented[row[1]] = true
	}
	if !maps.Equal(read, documented) {
		t.Errorf("documented %v\n     read %v", documented, read)
	}
}
