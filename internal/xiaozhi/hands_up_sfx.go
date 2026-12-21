package xiaozhi

import (
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

const handsUpSFXTag = "[HandsUp]"

// Hands-up / dodge-gun EMO clips (16 kHz mono s16le), deployed next to cloudless.
var handsUpSFXSearchDirs = []string{
	"/anki/data/assets/cozmo_resources/cloudless/sfx/hands_up",
	"/anki/data/assets/cozmo_resources/wireos-sfx/hands_up",
	"/anki/data/assets/cozmo_resources/cloudless/wireos-sfx/hands_up",
	"wireos-sfx/hands_up",
	"build/sfx/hands_up",
}

const (
	handsUpClipStart = "hands_up_start.pcm"
	handsUpClipStay  = "hands_up_stay.pcm"
	handsUpClipBang  = "hands_up_bang.pcm"
	handsUpClipDodge = "hands_up_dodge.pcm"
)

var (
	handsUpSFXBusy  atomic.Bool
	handsUpSFXArmed atomic.Bool
)

const handsUpRoundFlagPath = "/run/vic-cloud/hands-up-round"

// HandsUpRoundActive is true from hands-up intent until dodge-gun fully finishes.
// Anim uses the flag to ignore wake-word so a bang cannot open the Xiaozhi mic.
func HandsUpRoundActive() bool {
	if handsUpSFXArmed.Load() || DodgeGunBusy() {
		return true
	}
	_, err := os.Stat(handsUpRoundFlagPath)
	return err == nil
}

func setHandsUpRoundFlag(on bool) {
	if on {
		_ = os.MkdirAll("/run/vic-cloud", 0775)
		_ = os.WriteFile(handsUpRoundFlagPath, []byte("1"), 0644)
		return
	}
	_ = os.Remove(handsUpRoundFlagPath)
}

func findHandsUpClip(name string) (string, bool) {
	for _, dir := range handsUpSFXSearchDirs {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p, true
		}
	}
	return "", false
}

// PlayHandsUpSFX plays the EMO hands-up start clip (then stay) over ALSA / ExternalAudio.
// Safe to call from Vosk or Xiaozhi MCP; runs async so the lift anim can start immediately.
func PlayHandsUpSFX() {
	go playHandsUpSFXAsync()
}

func HandsUpSFXPlaying() bool {
	return handsUpSFXBusy.Load()
}

// WaitHandsUpSFXStarted blocks until the dodge/bang player has opened.
func WaitHandsUpSFXStarted(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if AlsaActive() {
			// Short SFX prefill is 200ms. Give the first period time to leave the FIFO.
			time.Sleep(220 * time.Millisecond)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// WaitHandsUpSFXIdle blocks until start/stay SFX finishes (or timeout).
func WaitHandsUpSFXIdle(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for handsUpSFXBusy.Load() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
}

func playHandsUpSFXAsync() {
	handsUpSFXBusy.Store(true)
	defer handsUpSFXBusy.Store(false)

	startPath, ok := findHandsUpClip(handsUpClipStart)
	if !ok {
		log.Println(handsUpSFXTag, "SFX missing — deploy cloudless/sfx/hands_up/*.pcm")
		return
	}
	stayPath, _ := findHandsUpClip(handsUpClipStay)

	pcm, err := os.ReadFile(startPath)
	if err != nil {
		log.Println(handsUpSFXTag, "read start SFX:", err)
		return
	}
	if stayPath != "" {
		if stay, err2 := os.ReadFile(stayPath); err2 == nil {
			pcm = append(pcm, stay...)
		}
	}
	log.Printf("%s playing EMO SFX (%d bytes, ~%.1fs)", handsUpSFXTag, len(pcm), float64(len(pcm))/(16000*2))
	if err := playOneShotPCM16k(pcm); err != nil {
		log.Println(handsUpSFXTag, "play SFX:", err)
	}
}

// PlayHandsUpClip plays one named hands_up PCM and waits until it finishes.
func PlayHandsUpClip(name string) error {
	path, ok := findHandsUpClip(name)
	if !ok {
		log.Println(handsUpSFXTag, "clip missing:", name)
		return os.ErrNotExist
	}
	pcm, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	log.Printf("%s playing %s (%d bytes)", handsUpSFXTag, name, len(pcm))
	return playOneShotPCM16k(pcm)
}

// PlayHandsUpClipAsync starts gun/dodge SFX without blocking the OLED timeline.
func PlayHandsUpClipAsync(name string) {
	go func() {
		if err := PlayHandsUpClip(name); err != nil {
			log.Println(handsUpSFXTag, "async play:", name, err)
		}
	}()
}

// playOneShotPCM16k plays a complete 16 kHz mono s16le buffer without Xiaozhi TTS framing.
func playOneShotPCM16k(pcm []byte) error {
	return playOneShotPCM16kTagged(pcm, handsUpSFXTag)
}

// playOneShotPCM16kTagged plays a complete 16 kHz mono s16le buffer without Xiaozhi TTS framing.
func playOneShotPCM16kTagged(pcm []byte, tag string) error {
	if len(pcm) == 0 {
		return nil
	}
	// MM2 skips Wwise, so bake the same Robot_Vic_Volume curve other SFX use.
	vol := readMasterVolume()
	scale := masterVolumeSFXScale()
	log.Printf("%s SFX master_volume=%d scale=%.3f", tag, vol, scale)
	if scale <= 0 {
		return nil
	}
	pcm = scalePCM16(pcm, scale)
	if UseAlsaPlayback() {
		// Wait out TTS / prior ALSA so StreamStart is not a no-op race
		// ("alsa not started" right after tinyplay finished).
		deadline := time.Now().Add(8 * time.Second)
		for AlsaActive() && time.Now().Before(deadline) {
			time.Sleep(40 * time.Millisecond)
		}
		if AlsaActive() {
			AlsaCancel()
			time.Sleep(80 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)
		var err error
		for attempt := 0; attempt < 4; attempt++ {
			err = StreamStartSystemSFX()
			if err == nil {
				break
			}
			time.Sleep(time.Duration(80*(attempt+1)) * time.Millisecond)
		}
		if err != nil {
			return err
		}
		gen := AlsaGeneration()
		const chunk = 3200 // 100 ms
		for i := 0; i < len(pcm); i += chunk {
			end := i + chunk
			if end > len(pcm) {
				end = len(pcm)
			}
			if _, err := StreamAppend(pcm[i:end]); err != nil {
				_ = StreamEndOwned(gen)
				return err
			}
		}
		return StreamEndOwned(gen)
	}
	if err := WritePCMFile(pcm); err != nil {
		return err
	}
	if err := RequestExternalAudioPlay(); err != nil {
		return err
	}
	ms := (len(pcm) * 1000) / (16000 * 2)
	time.Sleep(time.Duration(ms+200) * time.Millisecond)
	return nil
}

// MaybePlayHandsUpSFX triggers EMO audio when the hands-up intent is selected.
// Safe to call more than once — only the first call in a round starts SFX.
func MaybePlayHandsUpSFX(intent string) {
	if intent != "intent_play_hands_up" {
		return
	}
	if !handsUpSFXArmed.CompareAndSwap(false, true) {
		return
	}
	setHandsUpRoundFlag(true)
	PlayHandsUpSFX()
	// Decode hybrid during READY so bang is not blocked on PNG load.
	PreloadHandsUpHybrid()
	// Fallback if IntentDone never arrives (resume off / missed tag).
	ArmDodgeGunAfterReadyFallback()
}

// ResetHandsUpSFXGate allows the next hands-up round to play start/stay again.
func ResetHandsUpSFXGate() {
	handsUpSFXArmed.Store(false)
	setHandsUpRoundFlag(false)
}
