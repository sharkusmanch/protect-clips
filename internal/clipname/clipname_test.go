package clipname

import (
	"strings"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/event"
)

const (
	longID  = "0190a0b0-c0d0-7e00-8f00-000000000001"
	shortID = "0123456789abcdef01234567"
)

func example() Name {
	return Name{Camera: "Front", StartMS: 1766340263123, Seconds: 15, Kind: "smartDetectZone (person)", EventID: longID}
}

func TestPath(t *testing.T) {
	base := "Front/2025-12-21/2025-12-21T18-04-23Z 15s smartDetectZone (person)"
	flagged, lost := example(), example()
	flagged.Short, flagged.LowRes = true, true
	lost.Lost = true
	for _, tt := range []struct {
		n    Name
		want string
	}{
		{example(), base + " [" + longID + "].mp4"},
		{flagged, base + " short lowres [" + longID + "].mp4"},
		{lost, base + " [" + longID + "].lost.json"},
	} {
		if got := tt.n.Path(); got != tt.want {
			t.Errorf("Path() = %q\n     want %q", got, tt.want)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	for _, id := range []string{longID, shortID} {
		for flags := 0; flags < 8; flags++ {
			for _, kind := range []string{"motion", "smartDetectZone (person vehicle)"} {
				n := example()
				n.EventID, n.Kind = id, kind
				n.Short, n.LowRes, n.Lost = flags&1 != 0, flags&2 != 0, flags&4 != 0
				got, err := Parse(n.Path())
				if err != nil {
					t.Fatalf("Parse(%q): %v", n.Path(), err)
				}
				want := n
				want.StartMS = 1766340263000
				if got != want {
					t.Errorf("Parse(%q)\n got %+v\nwant %+v", n.Path(), got, want)
				}
			}
		}
	}
}

func TestPathIgnoresLocalZone(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	want := example().Path()
	for _, zone := range []string{"America/Los_Angeles", "Asia/Tokyo"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		time.Local = loc
		if got := example().Path(); got != want {
			t.Errorf("in %s: Path() = %q, want %q", zone, got, want)
		}
		n, err := Parse(want)
		if err != nil || n.StartMS != 1766340263000 {
			t.Errorf("in %s: Parse gave start %d, %v", zone, n.StartMS, err)
		}
	}
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// 18:04 UTC is another day in Tokyo.
func TestPathInAZone(t *testing.T) {
	for name, want := range map[string]string{
		"UTC":                 "Front/2025-12-21/2025-12-21T18-04-23Z 15s ",
		"America/Los_Angeles": "Front/2025-12-21/2025-12-21T10-04-23-0800 15s ",
		"Asia/Tokyo":          "Front/2025-12-22/2025-12-22T03-04-23+0900 15s ",
		"Asia/Kolkata":        "Front/2025-12-21/2025-12-21T23-34-23+0530 15s ",
	} {
		n := example().In(zone(t, name))
		if got := n.Path(); !strings.HasPrefix(got, want) {
			t.Errorf("in %s: Path() = %q, want %q...", name, got, want)
		}
		n.StartMS = 1766340263000
		if got, err := Parse(n.Path()); err != nil || got != n {
			t.Errorf("in %s: Parse gave %+v, %v, want %+v", name, got, err, n)
		}
	}
}

// When the clocks go back, 01:30 comes twice.
func TestClocksGoBack(t *testing.T) {
	first := example()
	first.StartMS = time.Date(2025, 11, 2, 8, 30, 0, 0, time.UTC).UnixMilli()
	second := first
	second.StartMS += time.Hour.Milliseconds()
	la := zone(t, "America/Los_Angeles")
	a, b := first.In(la).Path(), second.In(la).Path()
	if !strings.Contains(a, "T01-30-00-0700 ") || !strings.Contains(b, "T01-30-00-0800 ") {
		t.Errorf("names are %q and %q", a, b)
	}
}

func TestOddCameraNames(t *testing.T) {
	for in, want := range map[string]string{
		"a/b":        "a_b",
		`a\b:c`:      "a_b_c",
		"Yard 🐶":     "Yard 🐶",
		"Side ":      "Side",
		"Incoming":   "_Incoming",
		"":           "unknown",
		"..":         "_",
		"tab\there":  "tab_here",
		"Gate [new]": "Gate [new]",
	} {
		n := example()
		n.Camera = in
		p := n.Path()
		if got := strings.Count(p, "/"); got != 2 {
			t.Errorf("camera %q: %d slashes in %q", in, got, p)
		}
		got, err := Parse(p)
		if err != nil {
			t.Errorf("camera %q: Parse(%q): %v", in, p, err)
			continue
		}
		if got.Camera != want || got.EventID != longID {
			t.Errorf("camera %q became %q (event %q), want %q", in, got.Camera, got.EventID, want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	good := example().Path()
	for _, p := range []string{
		"",
		"incoming/" + longID + ".mp4",
		"Front/2026-03-06/2026-03-06T18-07-07 smartDetectZone (person).mp4", // the old tool's names
		strings.TrimSuffix(good, ".mp4") + ".txt",
		"x/" + good,
		strings.Replace(good, "/2025-12-21/", "/2025-12-22/", 1), // folder and name disagree
		strings.Replace(good, "T18-04", "T28-04", 1),
		strings.Replace(good, "Z 15s", " 15s", 1), // no zone
		strings.Replace(good, "Z 15s", "-9900 15s", 1),
		strings.Replace(good, "Z 15s", "-08 15s", 1),
		strings.Replace(good, "Z 15s", "Z 99999999999999999999s", 1),
	} {
		if n, err := Parse(p); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", p, n)
		}
	}
}

func TestKind(t *testing.T) {
	if got := Kind(event.Event{}); got != "unknown" {
		t.Errorf("Kind = %q", got)
	}
	if got := Kind(event.Event{Type: "motion"}); got != "motion" {
		t.Errorf("Kind = %q", got)
	}
	if got := Kind(event.Event{Type: "smartDetectZone", Detections: []string{"person", "vehicle"}}); got != "smartDetectZone (person vehicle)" {
		t.Errorf("Kind = %q", got)
	}
	if got := Kind(event.Event{Type: "smartDetectZone", Detections: strings.Fields("person vehicle animal package face")}); got != "smartDetectZone (person vehicle animal more)" {
		t.Errorf("Kind = %q", got)
	}
	// Types come from the UDM: one we have never seen must not break the name format.
	n := example()
	n.Kind = Kind(event.Event{Type: "odd/type [x] short", Detections: []string{"a/b"}})
	if got, err := Parse(n.Path()); err != nil || got.EventID != longID || got.Short {
		t.Errorf("Parse(%q) = %+v, %v", n.Path(), got, err)
	}
}

// rclone's crypt remote takes names of up to 143 bytes where a file name may have 255.
func TestNamesStayShort(t *testing.T) {
	long := strings.Repeat("x", 60)
	events := []event.Event{
		{Type: "smartDetectZone", Detections: strings.Fields("person vehicle animal package licensePlate face alrmSmoke")},
		{Type: "smartDetectZone", Detections: []string{long}},
		{Type: long, Detections: []string{"person"}},
		{Type: long + long},
	}
	for i := range long {
		events = append(events, event.Event{Type: long, Detections: []string{long[:i]}}, event.Event{Type: long[:i]})
	}
	for _, e := range events {
		n := example()
		n.Kind, n.Seconds, n.Short, n.LowRes, n.Lost = Kind(e), 86400, true, true, true
		n = n.In(zone(t, "America/Los_Angeles"))
		p := n.Path()
		if name := p[strings.LastIndex(p, "/")+1:]; len(name) > 143 {
			t.Errorf("%d bytes: %s", len(name), name)
		}
		if got, err := Parse(p); err != nil || got.EventID != longID || got.Kind != n.Kind {
			t.Errorf("Parse(%q) = %+v, %v", p, got, err)
		}
	}
}
