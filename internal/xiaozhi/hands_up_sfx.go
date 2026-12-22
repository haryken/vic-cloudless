package xiaozhi

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const handsUpSFXTag = "[HandsUp]"

const (
	handsUpAudioReqPath    = "/run/vic-cloud/hands-up-audio-req"
	handsUpAudioStatusPath = "/run/vic-anim/hands-up-audio"
)

var (
	handsUpSFXArmed atomic.Bool
	handsUpAudioSeq atomic.Int64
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

func handsUpAudioStatus() (seq int, state, clip, playing string) {
	data, err := os.ReadFile(handsUpAudioStatusPath)
	if err != nil {
		return 0, "", "", ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, "seq="):
			fmt.Sscanf(strings.TrimPrefix(line, "seq="), "%d", &seq)
		case strings.HasPrefix(line, "state="):
			state = strings.TrimPrefix(line, "state=")
		case strings.HasPrefix(line, "clip="):
			clip = strings.TrimPrefix(line, "clip=")
		case strings.HasPrefix(line, "playing="):
			playing = strings.TrimPrefix(line, "playing=")
		}
	}
	return seq, state, clip, playing
}

// HandsUpSFXPlaying is true while vic-anim still has a hands-up clip on the speaker.
func HandsUpSFXPlaying() bool {
	_, state, _, playing := handsUpAudioStatus()
	return state == "playing" || playing != ""
}

func writeHandsUpAudioReq(op, clip string) int {
	seq := int(handsUpAudioSeq.Add(1))
	_ = os.MkdirAll("/run/vic-cloud", 0775)
	body := fmt.Sprintf("seq=%d\nop=%s\nclip=%s\n", seq, op, clip)
	tmp := handsUpAudioReqPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0644); err != nil {
		log.Println(handsUpSFXTag, "audio req:", err)
		return seq
	}
	if err := os.Rename(tmp, handsUpAudioReqPath); err != nil {
		log.Println(handsUpSFXTag, "audio req rename:", err)
	}
	return seq
}

func waitHandsUpAudio(seq int, state, clip string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		gotSeq, gotState, gotClip, _ := handsUpAudioStatus()
		if gotSeq == seq && gotState == state && (clip == "" || gotClip == clip) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	log.Printf("%s audio wait timeout seq=%d state=%s clip=%s", handsUpSFXTag, seq, state, clip)
	return false
}

// prepareHandsUpAnimAudio asks vic-anim to scale and stage one clip before the visual starts.
func prepareHandsUpAnimAudio(clip string) {
	seq := writeHandsUpAudioReq("prepare", clip)
	_ = waitHandsUpAudio(seq, "ready", clip, 3*time.Second)
}

// startHandsUpAnimAudio starts the prepared clip and waits until xiaozhi-play is running.
func startHandsUpAnimAudio(clip string) {
	seq := writeHandsUpAudioReq("start", clip)
	_ = waitHandsUpAudio(seq, "playing", clip, 3*time.Second)
}

// kickHandsUpAnimAudio starts the prepared clip without waiting for the speaker.
// Used on bang so OLED FX can begin in the same tick.
func kickHandsUpAnimAudio(clip string) {
	_ = writeHandsUpAudioReq("start", clip)
}

// stopHandsUpAnimAudio stops the clip vic-anim is playing for this round.
func stopHandsUpAnimAudio() {
	seq := writeHandsUpAudioReq("stop", "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(handsUpAudioStatusPath); err != nil {
			return
		}
		gotSeq, _, _, _ := handsUpAudioStatus()
		if gotSeq == seq && !HandsUpSFXPlaying() {
			return
		}
		if !HandsUpSFXPlaying() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// MaybePlayHandsUpSFX marks the hands-up round. vic-anim plays start/stay when
// anim_voice_hands_up_01 starts, and plays dodge/bang with the FX frames.
func MaybePlayHandsUpSFX(intent string) {
	if intent != "intent_play_hands_up" {
		return
	}
	if !handsUpSFXArmed.CompareAndSwap(false, true) {
		return
	}
	setHandsUpRoundFlag(true)
	// Decode hybrid + roll hit/miss + stage dodge PCM during READY.
	PreloadHandsUpHybrid()
	preselectDodgeGunOutcome()
	// Fallback if IntentDone never arrives (resume off / missed tag).
	ArmDodgeGunAfterReadyFallback()
}

// ResetHandsUpSFXGate allows the next hands-up round to arm again.
func ResetHandsUpSFXGate() {
	stopHandsUpAnimAudio()
	handsUpSFXArmed.Store(false)
	dodgeGunOutcomeSet.Store(false)
	dodgeGunDodgeReady.Store(false)
	setHandsUpRoundFlag(false)
	_ = os.Remove(handsUpAudioReqPath)
}
