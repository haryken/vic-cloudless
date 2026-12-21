package xiaozhi

import (
	"log"
	"os"
	"sync/atomic"
	"time"
)

const lionDanceIntent = "intent_play_lion_dance"
const lionDanceAudioFlag = "/run/vic-anim/lion-dance-audio"

var lionDanceShowArmed atomic.Bool

func lionDanceAudioPlaying() bool {
	_, err := os.Stat(lionDanceAudioFlag)
	return err == nil
}

// LionDanceSFXPlaying is true while vic-anim still has the lion clip on the speaker.
func LionDanceSFXPlaying() bool {
	return lionDanceAudioPlaying()
}

// LionDanceShowActive covers the gap between delivering the intent and vic-anim
// starting the clip, and stays true until that clip stops with the animation.
func LionDanceShowActive() bool {
	return lionDanceShowArmed.Load() || lionDanceAudioPlaying()
}

// WaitLionDanceSFXIdle blocks until the lion animation audio flag is gone.
func WaitLionDanceSFXIdle(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for LionDanceShowActive() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
}

// MaybePlayLionDanceSFX marks the lion show active. vic-anim plays the PCM when
// anim_voice_lion_dance_01 starts, and stops it when that animation ends or is aborted.
func MaybePlayLionDanceSFX(intent string) {
	if intent != lionDanceIntent {
		return
	}
	if !lionDanceShowArmed.CompareAndSwap(false, true) {
		return
	}
	go watchLionDanceShow()
}

// ResetLionDanceSFXGate allows the next lion-dance round to arm again.
func ResetLionDanceSFXGate() {
	lionDanceShowArmed.Store(false)
}

func watchLionDanceShow() {
	deadline := time.Now().Add(8 * time.Second)
	for !lionDanceAudioPlaying() && lionDanceShowArmed.Load() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
	if !lionDanceAudioPlaying() {
		log.Println("[LionDance] animation audio did not start")
		ResetLionDanceSFXGate()
		return
	}
	for lionDanceAudioPlaying() && lionDanceShowArmed.Load() {
		time.Sleep(40 * time.Millisecond)
	}
	ResetLionDanceSFXGate()
}
