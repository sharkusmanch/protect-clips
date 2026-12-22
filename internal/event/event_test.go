package event

import "testing"

func set(ss ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range ss {
		m[s] = true
	}
	return m
}

func testPolicy() Policy {
	return Policy{
		Approved:           set("A"),
		Ignored:            set("B"),
		ExcludedTypes:      set(DefaultExcludedTypes...),
		ExcludedDetections: set(DefaultExcludedDetections...),
		KnownTypes:         set(DefaultKnownTypes...),
	}
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name string
		e    Event
		want Decision
	}{
		{"person", Event{CameraID: "A", Type: "smartDetectZone", Detections: []string{"person"}}, Want},
		{"only speech", Event{CameraID: "A", Type: "smartAudioDetect", Detections: []string{"alrmSpeak"}}, ExcludedDetection},
		{"speech and smoke", Event{CameraID: "A", Type: "smartAudioDetect", Detections: []string{"alrmSpeak", "alrmSmoke"}}, Want},
		{"plain motion", Event{CameraID: "A", Type: "motion"}, Want},
		{"new type", Event{CameraID: "A", Type: "somethingNew"}, Want},
		{"door sensor linked to a camera", Event{CameraID: "A", Type: "sensorOpened"}, ExcludedType},
		{"footage without a camera", Event{Type: "motion"}, NoCamera},
		{"sensor without a camera", Event{Type: "sensorOpened"}, ExcludedType},
		{"new type without a camera", Event{Type: "somethingNew"}, ExcludedType},
		{"ignored camera", Event{CameraID: "B", Type: "smartDetectZone", Detections: []string{"person"}}, ExcludedCamera},
		{"ignored camera, excluded type", Event{CameraID: "B", Type: "sensorOpened"}, ExcludedCamera},
		{"unknown camera", Event{CameraID: "C", Type: "smartDetectZone", Detections: []string{"person"}}, Held},
		{"unknown camera, excluded sound", Event{CameraID: "C", Type: "smartAudioDetect", Detections: []string{"alrmBabyCry"}}, ExcludedDetection},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := testPolicy().Decide(tt.e); got != tt.want {
				t.Errorf("Decide() = %q, want %q", got, tt.want)
			}
		})
	}
}

// An ID in both lists is refused at start; if it ever got this far, excluding must win.
func TestIgnoredBeatsApproved(t *testing.T) {
	p := testPolicy()
	p.Approved["B"] = true
	if got := p.Decide(Event{CameraID: "B", Type: "motion"}); got != ExcludedCamera {
		t.Errorf("Decide() = %q, want %q", got, ExcludedCamera)
	}
}

func TestUnknown(t *testing.T) {
	p := testPolicy()
	if !p.Unknown(Event{Type: "somethingNew"}) {
		t.Error("somethingNew should be unknown")
	}
	for _, typ := range []string{"motion", "smartDetectZone", "sensorOpened"} {
		if p.Unknown(Event{Type: typ}) {
			t.Errorf("%s should be known", typ)
		}
	}
}

func TestSecondsRoundsUp(t *testing.T) {
	for ms, want := range map[int64]int{14990: 15, 15000: 15, 15001: 16, 0: 0, 1: 1} {
		if got := (Event{StartMS: 1000, EndMS: 1000 + ms}).Seconds(); got != want {
			t.Errorf("%d ms: Seconds() = %d, want %d", ms, got, want)
		}
	}
	if got := (Event{StartMS: 1000}).Seconds(); got != 0 {
		t.Errorf("open event: Seconds() = %d, want 0", got)
	}
}
