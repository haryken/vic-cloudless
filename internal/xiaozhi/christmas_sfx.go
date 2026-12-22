package xiaozhi

import (
	"log"
	"os"
	"sync/atomic"
	"time"
)

const christmasIntent = "intent_play_merry_christmas"
const christmasAudioFlag = "/run/vic-anim/christmas-audio"
const christmasRoundFlag = "/run/vic-cloud/christmas-round"

var christmasShowArmed atomic.Bool
var christmasFacePlaying atomic.Bool

func christmasAudioPlaying() bool {
	_, err := os.Stat(christmasAudioFlag)
	return err == nil
}

// ChristmasSFXPlaying is true while vic-anim still has the Christmas clip on the speaker.
func ChristmasSFXPlaying() bool {
	return christmasAudioPlaying()
}

// ChristmasShowActive covers the gap between delivering the intent and vic-anim
// starting the clip, and stays true until the clip and overlay stop.
func ChristmasShowActive() bool {
	return christmasShowArmed.Load() || christmasAudioPlaying() || christmasFacePlaying.Load()
}

// WaitChristmasSFXIdle blocks until the Christmas animation audio flag is gone.
func WaitChristmasSFXIdle(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for ChristmasShowActive() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
}

func armChristmasRound() {
	if err := os.MkdirAll("/run/vic-cloud", 0775); err != nil {
		log.Println("[Christmas] round dir:", err)
		return
	}
	if err := os.WriteFile(christmasRoundFlag, []byte("1\n"), 0644); err != nil {
		log.Println("[Christmas] round flag:", err)
	}
}

func clearChristmasRound() {
	_ = os.Remove(christmasRoundFlag)
	_ = os.Remove(faceFxOverlayPath)
	_ = os.Remove(faceFxPosePath)
}

// MaybePlayChristmasSFX marks the Christmas show active. vic-anim plays the PCM
// when anim_voice_merry_christmas_01 starts, and stops it when that animation
// ends or is aborted. Cloud streams the hybrid FX overlay against that flag.
func MaybePlayChristmasSFX(intent string) {
	if intent != christmasIntent {
		return
	}
	if !christmasShowArmed.CompareAndSwap(false, true) {
		return
	}
	armChristmasRound()
	// Body and PCM start with the animation. Hold delivery until FX is cached
	// so the eye overlay does not begin ~10s after the song.
	go preloadChristmasFx()
	if !waitChristmasFxReady(12 * time.Second) {
		log.Println("[Christmas] FX cache not ready — show will load from disk")
	}
	go watchChristmasShow()
}

// ResetChristmasSFXGate allows the next Christmas round to arm again.
func ResetChristmasSFXGate() {
	christmasShowArmed.Store(false)
	christmasFacePlaying.Store(false)
	clearChristmasRound()
}

func watchChristmasShow() {
	go preloadChristmasFx()

	deadline := time.Now().Add(8 * time.Second)
	for !christmasAudioPlaying() && christmasShowArmed.Load() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
	if !christmasAudioPlaying() {
		log.Println("[Christmas] animation audio did not start")
		ResetChristmasSFXGate()
		return
	}

	christmasFacePlaying.Store(true)
	playChristmasFace()
	christmasFacePlaying.Store(false)

	for christmasAudioPlaying() && christmasShowArmed.Load() {
		time.Sleep(40 * time.Millisecond)
	}
	ResetChristmasSFXGate()
}
