package gateway

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
)

// AudioDurationSeconds inspects WAV, MP3, OGG Vorbis, or MP4/M4A container headers
// to determine audio clip duration in seconds without decoding samples.
func AudioDurationSeconds(data []byte, contentType, filename string) float64 {
	if len(data) < 8 {
		return 0
	}
	hint := strings.ToLower(contentType + " " + filename)
	var parsers []func([]byte) float64
	switch {
	case strings.Contains(hint, "wav"):
		parsers = []func([]byte) float64{wavDuration}
	case strings.Contains(hint, "mpeg") || strings.Contains(hint, "mp3"):
		parsers = []func([]byte) float64{mp3Duration}
	case strings.Contains(hint, "ogg"):
		parsers = []func([]byte) float64{oggDuration}
	case strings.Contains(hint, "mp4") || strings.Contains(hint, "m4a"):
		parsers = []func([]byte) float64{mp4Duration}
	default:
		parsers = []func([]byte) float64{wavDuration, mp3Duration, oggDuration, mp4Duration}
	}
	for _, fn := range parsers {
		if d := fn(data); d > 0 && !math.IsNaN(d) && !math.IsInf(d, 0) {
			return d
		}
	}
	return 0
}

func wavDuration(data []byte) float64 {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0
	}
	offset := 12
	var byteRate uint32
	var dataSize uint32
	for offset+8 <= len(data) {
		chunkType := string(data[offset : offset+4])
		size := binary.LittleEndian.Uint32(data[offset+4 : offset+8])
		if chunkType == "fmt " && offset+20 <= len(data) {
			byteRate = binary.LittleEndian.Uint32(data[offset+16 : offset+20])
		}
		if chunkType == "data" {
			remaining := uint32(max(0, len(data)-offset-8))
			if size == 0 || size == 0xffffffff {
				dataSize += remaining
				break
			}
			if size < remaining {
				dataSize += size
			} else {
				dataSize += remaining
			}
		}
		step := 8 + int(size) + int(size%2)
		if step <= 8 {
			break
		}
		offset += step
	}
	if byteRate > 0 && dataSize > 0 {
		return float64(dataSize) / float64(byteRate)
	}
	return 0
}

func mp3Duration(data []byte) float64 {
	offset := 0
	if len(data) >= 10 && string(data[0:3]) == "ID3" {
		offset = 10 + (int(data[6]&0x7f) << 21) + (int(data[7]&0x7f) << 14) + (int(data[8]&0x7f) << 7) + int(data[9]&0x7f)
	}
	if offset < 0 {
		offset = 0
	}
	var seconds float64
	mpeg1Rates := [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mpeg2Rates := [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	sampleRates := [4]int{44100, 48000, 32000, 0}

	for offset+4 <= len(data) {
		h := binary.BigEndian.Uint32(data[offset : offset+4])
		if (h & 0xffe00000) != 0xffe00000 {
			offset++
			continue
		}
		versionBits := (h >> 19) & 3
		layerBits := (h >> 17) & 3
		bitrateIdx := (h >> 12) & 15
		sampleIdx := (h >> 10) & 3
		if versionBits == 1 || layerBits != 1 || bitrateIdx == 0 || bitrateIdx == 15 || sampleIdx == 3 {
			offset++
			continue
		}
		mpeg1 := versionBits == 3
		sr := sampleRates[sampleIdx]
		if !mpeg1 {
			if versionBits == 2 {
				sr /= 2
			} else {
				sr /= 4
			}
		}
		var br int
		if mpeg1 {
			br = mpeg1Rates[bitrateIdx] * 1000
		} else {
			br = mpeg2Rates[bitrateIdx] * 1000
		}
		padding := int((h >> 9) & 1)
		factor := 72
		samplesPerFrame := 576
		if mpeg1 {
			factor = 144
			samplesPerFrame = 1152
		}
		frameLen := (factor*br)/sr + padding
		if frameLen <= 4 || offset+frameLen > len(data) {
			break
		}
		seconds += float64(samplesPerFrame) / float64(sr)
		offset += frameLen
	}
	return seconds
}

func oggDuration(data []byte) float64 {
	if len(data) < 28 || string(data[0:4]) != "OggS" {
		return 0
	}
	vorbisHeader := []byte{1, 'v', 'o', 'r', 'b', 'i', 's'}
	idx := bytes.Index(data, vorbisHeader)
	if idx < 0 || idx+16 > len(data) {
		return 0
	}
	sampleRate := binary.LittleEndian.Uint32(data[idx+12 : idx+16])
	if sampleRate == 0 {
		return 0
	}
	var maxGranule uint64
	for i := 0; i+14 <= len(data); i++ {
		if string(data[i:i+4]) == "OggS" {
			g := binary.LittleEndian.Uint64(data[i+6 : i+14])
			if g != math.MaxUint64 && g > maxGranule {
				maxGranule = g
			}
		}
	}
	if maxGranule == 0 {
		return 0
	}
	return float64(maxGranule) / float64(sampleRate)
}

func mp4Duration(data []byte) float64 {
	for i := 4; i+20 <= len(data); i++ {
		box := string(data[i : i+4])
		if box != "mvhd" && box != "mdhd" {
			continue
		}
		version := data[i+4]
		base := i + 16
		if version == 1 {
			base = i + 24
			if base+12 > len(data) {
				continue
			}
			timescale := binary.BigEndian.Uint32(data[base : base+4])
			dur := binary.BigEndian.Uint64(data[base+4 : base+12])
			if timescale > 0 && dur > 0 {
				return float64(dur) / float64(timescale)
			}
		} else {
			if base+8 > len(data) {
				continue
			}
			timescale := binary.BigEndian.Uint32(data[base : base+4])
			dur := binary.BigEndian.Uint32(data[base+4 : base+8])
			if timescale > 0 && dur > 0 {
				return float64(dur) / float64(timescale)
			}
		}
	}
	return 0
}
