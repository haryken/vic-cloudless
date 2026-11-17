package xiaozhi

import (
	"strconv"
	"strings"
	"sync/atomic"
)

// Chat TTS RX ceiling modes (shared DAC with system volume).
// Isolated from system Mute→High mapping and from tts_gain_pct (PCM).
const (
	TTSRXModeFixed84 = "fixed84" // legacy: always open RX 84 during TTS
	TTSRXModeCustom  = "custom"  // user RX 0–124 during TTS
	ttsRXMin         = 0
	ttsRXMax         = 124
	ttsRXDefault     = 84
)

// chatRXGain is the RX Digital Volume used while ALSA TTS is playing.
var chatRXGain atomic.Int32

func init() {
	chatRXGain.Store(ttsRXDefault)
}

// SetChatTTSRX updates the in-memory chat RX ceiling from config.
// Safe to call from LoadConfig every turn.
func SetChatTTSRX(mode string, gain int) {
	chatRXGain.Store(int32(resolveChatTTSRX(mode, gain)))
}

// ChatTTSRX returns the RX value to open for the current TTS turn.
func ChatTTSRX() int {
	v := int(chatRXGain.Load())
	if v < ttsRXMin {
		return ttsRXMin
	}
	if v > ttsRXMax {
		return ttsRXMax
	}
	return v
}

func resolveChatTTSRX(mode string, gain int) int {
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case TTSRXModeFixed84, "fixed", "old", "legacy":
		return ttsRXDefault
	case TTSRXModeCustom, "new", "":
		// Empty mode → custom (new FW default).
		return clampTTSRX(gain)
	default:
		return ttsRXDefault
	}
}

func clampTTSRX(gain int) int {
	if gain < ttsRXMin {
		return ttsRXDefault // unset / invalid → same headroom as fixed84
	}
	if gain > ttsRXMax {
		return ttsRXMax
	}
	return gain
}

func chatTTSRXString() string {
	return strconv.Itoa(ChatTTSRX())
}
