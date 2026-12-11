package xiaozhi

import (
	"fmt"
	"log"
	"time"
)

// Direct AI playback profiles — isolated from Xiaozhi's default 30720B (~960ms)
// prefill and 48000B soft queue cap in alsa_player.go so Xiaozhi TTS is untouched.
//
// Two Direct AI specifics:
//  1. Vector's tinyplay has a 128ms HW ring (no xiaozhi-play), so prefill ~960ms
//     is required to absorb Wi-Fi jitter without stuttering/crackling.
//  2. Gemini Live bursts audio faster than 1x realtime AND begins vocalizing at
//     sample 0: we need a large soft cap (so bursts never drop head bytes) plus
//     ~256ms leading silence so Vector's QDSP6 MM2 DAC/amp wakes up before the
//     first syllable.
const (
	oaiGeminiPrefillBytes = 30720 // ~960 ms of speech before playback starts
	oaiGeminiPrefillWait  = 3 * time.Second
	oaiHeadPadBytes       = 0               // no head pad: it ate into the 960 ms jitter buffer and delayed the first word
	oaiMaxSoftBytes       = 2 * 1024 * 1024 // ~64 s @ 16kHz — never chop bursty Gemini replies
)

// oaiArmStream arms playback for Direct AI turns with an optional custom ALSA
// smooth prefill. Zero values fall back to alsa_player defaults (Xiaozhi).
func oaiArmStream(prefillBytes int, prefillWait time.Duration) (primeBytes int, err error) {
	if UseAlsaPlayback() {
		clearStreamFlags()
		ClearCancelFlags()
		DisarmRelistenPending()
		if err := alsaStartWithOpts(prefillBytes, prefillWait, oaiMaxSoftBytes); err != nil {
			return 0, err
		}
		padLen := SilencePrimeChunkBytes
		if alsaSmoothMode.Load() {
			padLen = oaiHeadPadBytes
		}
		if padLen > 0 {
			silence := make([]byte, padLen)
			if _, err := alsaWrite(silence); err != nil {
				AlsaCancel()
				return primeBytes, fmt.Errorf("alsa head pad: %w", err)
			}
			primeBytes += padLen
		}
		log.Printf("[Xiaozhi][ALSA] armed (prime=%dB, mode=%s, prefill=%dB, maxSoft=%dB) — ExternalAudio skipped",
			primeBytes, TTSPlaybackMode(), prefillBytes, oaiMaxSoftBytes)
		return primeBytes, nil
	}
	return ArmStreamWithSilencePrime()
}
