package core

import (
	"encoding/binary"
	"time"

	"bnema.dev/nefervox/internal/domain"
)

// TranscriptionTimeout allows longer recordings enough time to finish. Audio
// from files may omit Duration; for WAV files it is derived from the chunks.
func TranscriptionTimeout(base time.Duration, audio domain.Audio) time.Duration {
	duration := audio.Duration
	b := audio.Data
	if duration == 0 && len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WAVE" {
		var rate uint32
		var size uint64
		for off := 12; off <= len(b)-8; {
			n := uint64(binary.LittleEndian.Uint32(b[off+4 : off+8]))
			start := off + 8
			if n > uint64(len(b)-start) {
				break
			}
			switch string(b[off : off+4]) {
			case "fmt ":
				if n >= 16 {
					rate = binary.LittleEndian.Uint32(b[start+8 : start+12])
				}
			case "data":
				size += n
			}
			off = start + int(n) + int(n%2)
		}
		if rate > 0 {
			duration = time.Duration(size) * time.Second / time.Duration(rate)
		}
	}
	return max(base, duration/2+40*time.Second)
}
