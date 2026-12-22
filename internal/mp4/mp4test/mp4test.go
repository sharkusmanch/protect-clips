// Package mp4test builds small synthetic MP4 files for tests, so no real footage is needed.
package mp4test

import (
	"encoding/binary"
	"time"
)

// Options describe a file. Width and height belong to the video track; an audio track of size 0x0 comes
// before it, as in Protect's exports.
type Options struct {
	Duration      time.Duration
	Video         time.Duration // of the video track, if it is not Duration
	Width, Height int
	MdatBytes     int
	MoovFirst     bool // moov before mdat; Protect puts it last
	Large         bool // 64-bit mdat size and version 1 headers
	NoVideo       bool
	Timescale     uint32 // 90000 if zero
	ZeroTimescale bool
}

// Build returns a file laid out like a Protect export.
func Build(d time.Duration, w, h, mdatBytes int) []byte {
	return BuildWith(Options{Duration: d, Width: w, Height: h, MdatBytes: mdatBytes})
}

// BuildWith returns a file with the given options.
func BuildWith(o Options) []byte {
	if o.Timescale == 0 && !o.ZeroTimescale {
		o.Timescale = 90000
	}
	if o.Video == 0 {
		o.Video = o.Duration
	}
	units, video := uint64(o.Duration.Seconds()*float64(o.Timescale)), uint64(o.Video.Seconds()*float64(o.Timescale))
	ftyp := Box("ftyp", []byte("mp42\x00\x00\x00\x01mp41mp42isomavc1"))
	moov := Box("moov", mvhd(o, units), track(o, units, 0, 0))
	if !o.NoVideo {
		moov = Box("moov", mvhd(o, units), track(o, units, 0, 0), track(o, video, o.Width, o.Height))
	}
	mdat := Box("mdat", make([]byte, o.MdatBytes))
	if o.Large {
		mdat = append([]byte{0, 0, 0, 1, 'm', 'd', 'a', 't'}, be64(uint64(16+o.MdatBytes))...)
		mdat = append(mdat, make([]byte, o.MdatBytes)...)
	}
	if o.MoovFirst {
		return join(ftyp, moov, mdat)
	}
	return join(ftyp, mdat, moov)
}

// Box returns one box with a 32-bit size.
func Box(kind string, parts ...[]byte) []byte {
	body := join(parts...)
	return join(be32(uint32(8+len(body))), []byte(kind), body)
}

func mvhd(o Options, units uint64) []byte {
	if o.Large {
		return Box("mvhd", []byte{1, 0, 0, 0}, make([]byte, 16), be32(o.Timescale), be64(units), make([]byte, 80))
	}
	return Box("mvhd", make([]byte, 12), be32(o.Timescale), be32(uint32(units)), make([]byte, 80))
}

func track(o Options, units uint64, w, h int) []byte {
	size := join(be32(uint32(w)<<16), be32(uint32(h)<<16))
	// After the duration: reserved(8) layer(2) group(2) volume(2) reserved(2) matrix(36) width height.
	if o.Large {
		return Box("trak", Box("tkhd", []byte{1, 0, 0, 7}, make([]byte, 24), be64(units), make([]byte, 52), size))
	}
	return Box("trak", Box("tkhd", []byte{0, 0, 0, 7}, make([]byte, 16), be32(uint32(units)), make([]byte, 52), size))
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func be64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

func join(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
