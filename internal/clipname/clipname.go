// Package clipname turns a clip into its path in the archive and back. The paths are the service's only
// state: a clip is saved when a file with its event ID exists under its final name. Changing the format
// means every clip already saved is no longer recognised.
package clipname

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sharkusmanch/protect-clips/internal/event"
)

// Incoming is the folder uploads go to before they are checked. No camera folder can have this name.
const Incoming = "incoming"

const (
	dayFormat  = "2006-01-02"
	timeFormat = "2006-01-02T15-04-05Z0700" // Z for UTC, otherwise such as -0800
)

// Name is everything a path records. Seconds is the event's length, not the clip's.
type Name struct {
	Camera  string
	StartMS int64
	Offset  int // seconds east of UTC in which the path shows the start
	Seconds int
	Kind    string
	EventID string
	Short   bool // the footage is shorter than the event
	LowRes  bool // the footage has a lower resolution than the camera
	Lost    bool // a record that no footage could be saved
}

var pattern = regexp.MustCompile(
	`^([^/]+)/(\d{4}-\d{2}-\d{2})/(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}(?:Z|[+-]\d{4})) (\d+)s ([^/]+?)( short)?( lowres)? \[([0-9A-Za-z_-]+)\]\.(mp4|lost\.json)$`)

// In returns n with the start shown in another time zone.
func (n Name) In(zone *time.Location) Name {
	_, n.Offset = time.UnixMilli(n.StartMS).In(zone).Zone()
	return n
}

// Path is the clip's path below the archive root.
func (n Name) Path() string {
	start := time.UnixMilli(n.StartMS).In(time.FixedZone("", n.Offset))
	flags, ext := "", "mp4"
	if n.Short {
		flags += " short"
	}
	if n.LowRes {
		flags += " lowres"
	}
	if n.Lost {
		ext = "lost.json"
	}
	return fmt.Sprintf("%s/%s/%s %ds %s%s [%s].%s", Folder(n.Camera), start.Format(dayFormat),
		start.Format(timeFormat), n.Seconds, n.Kind, flags, n.EventID, ext)
}

// Parse is the inverse of Path, to the second. Anything not written by Path is an error.
func Parse(path string) (Name, error) {
	m := pattern.FindStringSubmatch(path)
	if m == nil {
		return Name{}, fmt.Errorf("not a clip name: %q", path)
	}
	start, err := time.Parse(timeFormat, m[3])
	if err != nil {
		return Name{}, fmt.Errorf("clip name %q: %w", path, err)
	}
	if m[2] != start.Format(dayFormat) {
		return Name{}, fmt.Errorf("clip name %q: folder and time disagree", path)
	}
	seconds, err := strconv.Atoi(m[4])
	if err != nil {
		return Name{}, fmt.Errorf("clip name %q: %w", path, err)
	}
	_, offset := start.Zone()
	return Name{
		Camera: m[1], StartMS: start.UnixMilli(), Offset: offset, Seconds: seconds, Kind: m[5], EventID: m[8],
		Short: m[6] != "", LowRes: m[7] != "", Lost: m[9] != "mp4",
	}, nil
}

// These keep a whole file name within 143 bytes, the most that rclone's crypt remote can store in a file
// name of 255.
const (
	maxType = 30
	maxKind = 49
)

// Kind describes what was detected, such as "smartDetectZone (person vehicle)". What does not fit
// becomes "more".
func Kind(e event.Event) string {
	kind := token(e.Type)
	kind = kind[:min(len(kind), maxType)]
	if len(e.Detections) == 0 {
		return kind
	}
	kind += " ("
	for i, d := range e.Detections {
		word, rest := token(d), len(")")
		if i < len(e.Detections)-1 {
			rest = len(" more)")
		}
		if len(kind)+len(word)+rest > maxKind {
			return kind + "more)"
		}
		kind += word + " "
	}
	return strings.TrimSuffix(kind, " ") + ")"
}

// token keeps a word from Protect from breaking the format.
func token(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '_'
	}, s)
	if s == "" {
		return "unknown"
	}
	return s
}

// Folder makes a camera name safe as a single folder name, keeping it readable.
func Folder(camera string) string {
	s := strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || unicode.IsControl(r) || r == unicode.ReplacementChar {
			return '_'
		}
		return r
	}, camera))
	switch {
	case s == "":
		return "unknown"
	case strings.Trim(s, ".") == "":
		return "_"
	case strings.EqualFold(s, Incoming):
		return "_" + s
	}
	return s
}
