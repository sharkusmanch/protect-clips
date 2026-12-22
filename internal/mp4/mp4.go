// Package mp4 reads the length and resolution of an MP4 file from its headers, without decoding it.
package mp4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

// Info is what the headers say about a file.
type Info struct {
	Duration      time.Duration // of the picture
	Width, Height int
}

const (
	maxMoov     = 64 << 20 // a real one is a few hundred KB
	maxDuration = 24 * time.Hour
)

// Probe reads a complete, unfragmented MP4 file. A file that is cut short, has no video or has no
// length is an error: the caller uses this to decide whether a download is a usable clip.
func Probe(r io.ReadSeeker) (Info, error) {
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return Info{}, err
	}
	var moov []byte
	for pos := int64(0); pos < end; {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return Info{}, err
		}
		head := make([]byte, min(16, end-pos))
		if _, err := io.ReadFull(r, head); err != nil {
			return Info{}, err
		}
		kind, header, size, err := boxHeader(head, uint64(end-pos))
		if err != nil {
			return Info{}, fmt.Errorf("mp4: at byte %d: %w", pos, err)
		}
		if kind == "moov" && moov == nil {
			if size > maxMoov {
				return Info{}, fmt.Errorf("mp4: moov of %d bytes", size)
			}
			moov = make([]byte, size-header)
			if _, err := r.Seek(pos+int64(header), io.SeekStart); err != nil {
				return Info{}, err
			}
			if _, err := io.ReadFull(r, moov); err != nil {
				return Info{}, err
			}
		}
		pos += int64(size)
	}
	if moov == nil {
		return Info{}, errors.New("mp4: no moov box")
	}
	return parseMoov(moov)
}

// boxHeader decodes the header at the start of b. left is the number of bytes the box may use, and the
// returned size includes the header.
func boxHeader(b []byte, left uint64) (kind string, header, size uint64, err error) {
	if len(b) < 8 {
		return "", 0, 0, errors.New("cut off box header")
	}
	kind, header, size = string(b[4:8]), 8, uint64(binary.BigEndian.Uint32(b))
	switch size {
	case 0: // the box runs to the end
		size = left
	case 1:
		if len(b) < 16 {
			return "", 0, 0, errors.New("cut off box header")
		}
		header, size = 16, binary.BigEndian.Uint64(b[8:])
	}
	if size < header || size > left {
		return "", 0, 0, fmt.Errorf("box %q of %d bytes does not fit in the %d left", kind, size, left)
	}
	return kind, header, size, nil
}

func eachBox(b []byte, f func(kind string, body []byte) error) error {
	for len(b) > 0 {
		kind, header, size, err := boxHeader(b, uint64(len(b)))
		if err != nil {
			return fmt.Errorf("mp4: %w", err)
		}
		if err := f(kind, b[header:size]); err != nil {
			return err
		}
		b = b[size:]
	}
	return nil
}

func parseMoov(moov []byte) (Info, error) {
	var info Info
	var timescale uint32
	var movie, video uint64 // lengths in units of the timescale
	err := eachBox(moov, func(kind string, body []byte) (err error) {
		switch kind {
		case "mvhd":
			timescale, movie, err = movieHeader(body)
			return err
		case "trak":
			return eachBox(body, func(kind string, body []byte) error {
				if kind != "tkhd" || len(body) < 8 {
					return nil
				}
				// Width and height are the last two fields, as 16.16 fixed point, in both versions.
				w := int(binary.BigEndian.Uint16(body[len(body)-8:]))
				h := int(binary.BigEndian.Uint16(body[len(body)-4:]))
				if w*h <= info.Width*info.Height {
					return nil
				}
				info.Width, info.Height = w, h
				video, err = duration(body, 20, 28)
				return err
			})
		}
		return nil
	})
	switch {
	case err != nil:
		return Info{}, err
	case info.Width == 0:
		return Info{}, errors.New("mp4: no video track")
	case timescale == 0:
		return Info{}, errors.New("mp4: no timescale")
	}
	// The movie is as long as its longest track, which may be the sound.
	seconds := float64(min(movie, video)) / float64(timescale)
	if seconds > maxDuration.Seconds() {
		return Info{}, fmt.Errorf("mp4: duration of %.0f s", seconds)
	}
	if info.Duration = time.Duration(seconds * float64(time.Second)); info.Duration <= 0 {
		return Info{}, errors.New("mp4: no duration")
	}
	return info, nil
}

func movieHeader(mvhd []byte) (timescale uint32, units uint64, err error) {
	if units, err = duration(mvhd, 16, 24); err != nil {
		return 0, 0, err
	}
	at := 12
	if mvhd[0] == 1 {
		at = 20
	}
	return binary.BigEndian.Uint32(mvhd[at:]), units, nil
}

// duration reads the field of a header that starts at byte short in version 0, and in version 1, which
// has 64-bit times, at byte long. All ones mean that the length is not known.
func duration(header []byte, short, long int) (uint64, error) {
	if len(header) > 0 && header[0] == 1 {
		if len(header) < long+8 {
			return 0, errors.New("mp4: cut off header")
		}
		if v := binary.BigEndian.Uint64(header[long:]); v != math.MaxUint64 {
			return v, nil
		}
	} else {
		if len(header) < short+4 {
			return 0, errors.New("mp4: cut off header")
		}
		if v := binary.BigEndian.Uint32(header[short:]); v != math.MaxUint32 {
			return uint64(v), nil
		}
	}
	return 0, errors.New("mp4: unknown duration")
}
