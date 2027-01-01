package audio

import (
	_ "embed"
	"time"
)

// DefaultAnnouncement は既定の案内音声（文言と音声モデルのライセンスは announcement/README.md）。
//
//go:embed announcement/default.wav
var DefaultAnnouncement []byte

// Duration は Convert が返す形式（8kHz・モノラル・16bit、ヘッダー44バイト）の WAV の長さ。
func Duration(wav []byte) time.Duration {
	return time.Duration(max(len(wav)-44, 0)/2) * time.Second / SampleRate
}
