package mp4

import (
	"bytes"
	"encoding/binary"
	"errors"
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

// The movie's length is that of its longest track, which can be the sound.
func TestProbeMeasuresThePicture(t *testing.T) {
	for _, large := range []bool{false, true} {
		got, err := Probe(bytes.NewReader(mp4test.BuildWith(mp4test.Options{Duration: length, Video: 3 * time.Second, Width: 1920, Height: 1080, Large: large})))
		if err != nil || got.Duration != 3*time.Second {
			t.Errorf("Probe() = %v, %v, want 3 s", got.Duration, err)
		}
	}
	// A picture that claims more than the movie does not count for more.
	got, err := Probe(bytes.NewReader(mp4test.BuildWith(mp4test.Options{Duration: 3 * time.Second, Video: length, Width: 1920, Height: 1080})))
	if err != nil || got.Duration != 3*time.Second {
		t.Errorf("Probe() = %v, %v, want 3 s", got.Duration, err)
	}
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
	inMoov := func(parts ...[]byte) []byte {
		return append(append([]byte{}, ftyp...), mp4test.Box("moov", parts...)...)
	}
	unknown, unknown64 := mp4test.Build(length, 1920, 1080, 1000), mp4test.BuildWith(mp4test.Options{Duration: length, Width: 1920, Height: 1080, Large: true})
	copy(unknown[bytes.Index(unknown, []byte("mvhd"))+4+16:], bytes.Repeat([]byte{0xff}, 4))
	copy(unknown64[bytes.Index(unknown64, []byte("mvhd"))+4+24:], bytes.Repeat([]byte{0xff}, 8))
	return map[string][]byte{
		"unknown duration":                 unknown, // all ones says so
		"unknown 64-bit duration":          unknown64,
		"no picture":                       mp4test.BuildWith(mp4test.Options{Duration: length, Video: time.Nanosecond, Width: 1920, Height: 1080}),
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
		"cut off large size":               append(append([]byte{}, ftyp...), 0, 0, 0, 1, 'm', 'o', 'o', 'v', 0, 0),
		"junk in moov":                     inMoov([]byte{1, 2, 3}),
		"junk in a track":                  inMoov(mp4test.Box("trak", []byte{1, 2, 3})),
		"short track header":               inMoov(mp4test.Box("mvhd", make([]byte, 12), []byte{0, 0, 0, 1, 0, 0, 0, 5}), mp4test.Box("trak", mp4test.Box("tkhd", make([]byte, 7)))),
		"short movie header":               inMoov(mp4test.Box("mvhd", make([]byte, 19))),
		"short 64-bit movie header":        inMoov(mp4test.Box("mvhd", []byte{1}, make([]byte, 30))),
		"longer than a day":                mp4test.BuildWith(mp4test.Options{Duration: 25 * time.Hour, Width: 1920, Height: 1080, Timescale: 1000}),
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

// The headers are read into memory, so their size must have a limit.
func TestProbeHugeHeaders(t *testing.T) {
	file := make([]byte, 65<<20)
	binary.BigEndian.PutUint32(file, uint32(len(file)))
	copy(file[4:], "moov")
	r := &countingReader{ReadSeeker: bytes.NewReader(file)}
	if _, err := Probe(r); err == nil || r.n > 100 {
		t.Errorf("err = %v after reading %d bytes, want an error at once", err, r.n)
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

// failingReader fails its nth call, as a broken disk would.
type failingReader struct {
	io.ReadSeeker
	left int
}

var errDisk = errors.New("disk error")

func (f *failingReader) next() error {
	if f.left--; f.left < 0 {
		return errDisk
	}
	return nil
}

func (f *failingReader) Read(p []byte) (int, error) {
	if err := f.next(); err != nil {
		return 0, err
	}
	return f.ReadSeeker.Read(p)
}

func (f *failingReader) Seek(offset int64, whence int) (int64, error) {
	if err := f.next(); err != nil {
		return 0, err
	}
	return f.ReadSeeker.Seek(offset, whence)
}

func TestProbeReadErrors(t *testing.T) {
	file := mp4test.Build(length, 1920, 1080, 1000)
	failed := 0
	for n := 0; ; n++ {
		_, err := Probe(&failingReader{bytes.NewReader(file), n})
		if err == nil {
			break
		}
		if !errors.Is(err, errDisk) {
			t.Errorf("call %d: err = %v, want the disk error", n, err)
		}
		failed++
	}
	if failed < 9 { // one seek for the size, a seek and a read per box, and again for moov
		t.Errorf("only %d calls failed", failed)
	}
}

// A last box of size 0 runs to the end of the file, and boxes we don't know are skipped.
func TestProbeOpenEndedAndUnknownBoxes(t *testing.T) {
	moov := mp4test.Box("moov",
		mp4test.Box("udta", []byte("anything")),
		mp4test.Box("mvhd", make([]byte, 12), []byte{0, 0, 0x03, 0xe8}, []byte{0, 0, 0x3e, 0x2d}, make([]byte, 80)),
		mp4test.Box("trak", mp4test.Box("mdia", []byte("anything")),
			mp4test.Box("tkhd", make([]byte, 20), []byte{0, 0, 0x3e, 0x2d}, make([]byte, 52), []byte{0x07, 0x80, 0, 0}, []byte{0x04, 0x38, 0, 0})))
	checkGood(t, append(moov, 0, 0, 0, 0, 'm', 'd', 'a', 't', 1, 2, 3))
}
