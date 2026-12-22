package mp4

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/mp4/mp4test"
)

const length = 15917 * time.Millisecond

func checkGood(t *testing.T, file []byte) {
	t.Helper()
	got, err := Probe(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if diff := (got.Duration - length).Abs(); diff > time.Millisecond {
		t.Errorf("Duration = %v, want %v", got.Duration, length)
	}
	if got.Width != 1920 || got.Height != 1080 {
		t.Errorf("size = %dx%d, want 1920x1080", got.Width, got.Height)
	}
}

func TestProbe(t *testing.T) { checkGood(t, mp4test.Build(length, 1920, 1080, 1000)) }

func TestProbeMoovFirst(t *testing.T) {
	checkGood(t, mp4test.BuildWith(mp4test.Options{Duration: length, Width: 1920, Height: 1080, MdatBytes: 1000, MoovFirst: true}))
}

func TestProbe64BitSizes(t *testing.T) {
	checkGood(t, mp4test.BuildWith(mp4test.Options{Duration: length, Width: 1920, Height: 1080, MdatBytes: 1000, Large: true}))
}

// A clip is hundreds of megabytes: the footage itself must be skipped, not read.
func TestProbeDoesNotReadFootage(t *testing.T) {
	file := mp4test.Build(length, 1920, 1080, 5_000_000)
	r := &countingReader{ReadSeeker: bytes.NewReader(file)}
	if _, err := Probe(r); err != nil {
		t.Fatal(err)
	}
	if r.n > 10_000 {
		t.Errorf("read %d bytes of a %d byte file", r.n, len(file))
	}
}

type countingReader struct {
	io.ReadSeeker
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.ReadSeeker.Read(p)
	c.n += n
	return n, err
}

func badFiles() map[string][]byte {
	good := mp4test.Build(length, 1920, 1080, 1000)
	moovFirst := mp4test.BuildWith(mp4test.Options{Duration: length, Width: 1920, Height: 1080, MdatBytes: 1000, MoovFirst: true})
	ftyp := mp4test.Box("ftyp", []byte("mp42"))
	return map[string][]byte{
		"empty":                            {},
		"cut in the footage":               good[:500],
		"cut in the footage, header first": moovFirst[:len(moovFirst)-10],
		"cut in the header":                good[:len(good)-10],
		"no moov":                          append(ftyp, mp4test.Box("mdat", make([]byte, 100))...),
		"empty moov":                       append(ftyp, mp4test.Box("moov")...),
		"zero timescale":                   mp4test.BuildWith(mp4test.Options{Duration: length, Width: 1920, Height: 1080, ZeroTimescale: true}),
		"zero duration":                    mp4test.Build(0, 1920, 1080, 1000),
		"no video":                         mp4test.BuildWith(mp4test.Options{Duration: length, NoVideo: true}),
		"box size 4":                       append(append([]byte{}, ftyp...), 0, 0, 0, 4, 'm', 'o', 'o', 'v'),
		"large size too small":             append(append([]byte{}, ftyp...), 0, 0, 0, 1, 'm', 'o', 'o', 'v', 0, 0, 0, 0, 0, 0, 0, 3),
		"huge large size":                  append(append([]byte{}, ftyp...), 0, 0, 0, 1, 'm', 'o', 'o', 'v', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff),
		"trailing junk":                    append(append([]byte{}, good...), 1, 2, 3),
		"html":                             []byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>"),
	}
}

func TestProbeErrors(t *testing.T) {
	for name, file := range badFiles() {
		t.Run(name, func(t *testing.T) {
			if got, err := Probe(bytes.NewReader(file)); err == nil {
				t.Errorf("Probe() = %+v, want an error", got)
			}
		})
	}
}

func FuzzProbe(f *testing.F) {
	f.Add(mp4test.Build(length, 1920, 1080, 100))
	f.Add(mp4test.BuildWith(mp4test.Options{Duration: length, Width: 640, Height: 360, Large: true}))
	for _, file := range badFiles() {
		f.Add(file)
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		info, err := Probe(bytes.NewReader(file))
		if err == nil && (info.Duration <= 0 || info.Width <= 0 || info.Height <= 0) {
			t.Errorf("no error, but %+v", info)
		}
	})
}
