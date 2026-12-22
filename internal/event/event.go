// Package event holds a Protect event and the rules for which ones we back up.
package event

import "slices"

// Event is one Protect event. Times are the epoch milliseconds Protect sent and are never converted:
// they go unchanged into the export request.
type Event struct {
	ID, CameraID, Type string
	Detections         []string
	StartMS            int64
	EndMS              int64 // 0 while the event is still open
}

// Seconds is the event's length rounded up, or 0 while it is open.
func (e Event) Seconds() int {
	if e.EndMS <= e.StartMS {
		return 0
	}
	return int((e.EndMS - e.StartMS + 999) / 1000)
}

// Decision says what to do with an event. The values double as metric labels.
type Decision string

// The possible decisions.
const (
	Want              Decision = "want"
	Held              Decision = "camera_held"
	ExcludedCamera    Decision = "camera"
	ExcludedType      Decision = "event_type"
	ExcludedDetection Decision = "detection_type"
	NoCamera          Decision = "no_camera" // footage that names no camera: Protect's API has changed
)

// Defaults. Everything here is subtractive: a type nobody listed is backed up, so a new Protect
// version cannot make us drop footage without a trace.
var (
	DefaultExcludedTypes = []string{
		"sensorOpened", "sensorClosed", "sensorButtonPressed", "access", "adminActivity", "update",
		"cameraConnected", "cameraDisconnected", "disconnect", "lowMemory", "deviceConnected",
		"deviceDisconnected", "applicationUpdate", "applicationUpdatable", "off",
	}
	DefaultExcludedDetections = []string{"alrmSpeak", "alrmBabyCry"}
	DefaultKnownTypes         = append(append([]string{"fingerprintIdentified", "nfcCardScanned"}, footageTypes...), DefaultExcludedTypes...)

	footageTypes = []string{"motion", "ring", "smartDetectZone", "smartDetectLine", "smartAudioDetect"}
)

// Policy is the set of rules. Cameras are matched by ID.
type Policy struct {
	Approved, Ignored                             map[string]bool
	ExcludedTypes, ExcludedDetections, KnownTypes map[string]bool
}

// Decide applies the rules. An ignored camera always loses, whatever else is configured.
func (p Policy) Decide(e Event) Decision {
	switch {
	case e.CameraID == "" && slices.Contains(footageTypes, e.Type):
		return NoCamera
	case e.CameraID == "":
		return ExcludedType
	case p.Ignored[e.CameraID]:
		return ExcludedCamera
	case p.ExcludedTypes[e.Type]:
		return ExcludedType
	case p.onlyExcludedDetections(e):
		return ExcludedDetection
	case !p.Approved[e.CameraID]:
		return Held
	}
	return Want
}

// Unknown reports a type we have never seen.
func (p Policy) Unknown(e Event) bool { return !p.KnownTypes[e.Type] }

func (p Policy) onlyExcludedDetections(e Event) bool {
	for _, d := range e.Detections {
		if !p.ExcludedDetections[d] {
			return false
		}
	}
	return len(e.Detections) > 0
}
