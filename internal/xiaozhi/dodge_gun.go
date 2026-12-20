package xiaozhi

import (
	"log"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Dodge-gun Phase 2: after hands-up READY finishes, await a loud bang (or 5s
// timeout), then RNG 50/50 hit/miss with hybrid OLED + EMO bang/dodge SFX.
//
// Bang threshold (16 kHz s16le RMS, same units as Xiaozhi VAD peak= logs):
//   - Ambient / quiet room on .45 ≈ peak 200–400
//   - Normal speech ≈ 1500–4000
//   - Bang / clap / "bằng" ≈ brief spike ≥ BangAbsRMS (default 2400)
// A frame must also clear max(floor*BangFloorRatio, BangMinRMS). Need
// BangHotFrames consecutive hot frames (~40–60ms) so speech does not always
// count, but a clap does.

const (
	dodgeGunTag = "[DodgeGun]"

	DodgeGunAwaitTimeout = 5 * time.Second
	// Short settle after READY so lift-motor thump is not counted as a bang.
	DodgeGunMuteHead = 180 * time.Millisecond
	// Speaker SFX / leftover TTS bleed is loud but a clap/bang is louder.
	BangAbsRMSDuringSFX = 5200.0

	// BangAbsRMS: lowered so a normal "bằng" is easier to catch.
	// vic-anim uses the same gate. Speech can also cross it.
	BangAbsRMS     = 2400.0
	BangMinRMS     = 2200.0
	BangFloorRatio = 6.0
	BangHotFrames  = 2 // 2×20ms ≈ 40ms spike
	bangFrameBytes = 16000 / 50 * 2
)

type dodgeGunPhase int32

const (
	dodgeGunIdle dodgeGunPhase = iota
	dodgeGunAwaitBang
	dodgeGunResolving
)

var (
	dodgeGunMu    sync.Mutex
	dodgeGunState dodgeGunPhase

	dodgeGunPlayAnimFn func(name string) error
	dodgeGunFaceFn     func(rgb565 []byte, durationMs uint32) error

	bangListenOn atomic.Bool
)

const (
	dodgeGunAwaitBangPath = "/run/vic-cloud/dodge-gun-await-bang"
	dodgeGunBangPath      = "/run/vic-cloud/dodge-gun-bang"
	dodgeGunRMSPath       = "/run/vic-cloud/dodge-gun-rms"
	handsUpCompleteTag    = "hands_up_complete"
)

// BangListenActive is true while dodge-gun is waiting for the anim bang flag.
func BangListenActive() bool {
	return bangListenOn.Load()
}

// SetDodgeGunPlayAnim registers OVERRIDE PlayAnimation (from cloud main).
func SetDodgeGunPlayAnim(fn func(name string) error) {
	dodgeGunMu.Lock()
	dodgeGunPlayAnimFn = fn
	dodgeGunMu.Unlock()
}

// SetDodgeGunDisplayFace registers DisplayFaceImageRGB chunk writer.
func SetDodgeGunDisplayFace(fn func(rgb565 []byte, durationMs uint32) error) {
	dodgeGunMu.Lock()
	dodgeGunFaceFn = fn
	dodgeGunMu.Unlock()
}

func setDodgeGunPhase(p dodgeGunPhase) {
	atomic.StoreInt32((*int32)(&dodgeGunState), int32(p))
}

func getDodgeGunPhase() dodgeGunPhase {
	return dodgeGunPhase(atomic.LoadInt32((*int32)(&dodgeGunState)))
}

// DodgeGunAwaitingBang is true while the next mic open should run bang listen
// instead of a Xiaozhi conversation turn.
func DodgeGunAwaitingBang() bool {
	return getDodgeGunPhase() == dodgeGunAwaitBang
}

// DodgeGunResolving is true while hit/miss OLED+SFX is playing — no AI mic.
func DodgeGunResolving() bool {
	return getDodgeGunPhase() == dodgeGunResolving
}

// DodgeGunBusy is true during await-bang or hit/miss resolve — suppress "xong hành động".
func DodgeGunBusy() bool {
	p := getDodgeGunPhase()
	return p == dodgeGunAwaitBang || p == dodgeGunResolving
}

// ArmDodgeGunAfterReadyFallback starts await-bang if IntentDone never arrived.
// Wait past typical READY (~5s) so IntentDone wins the race with the timer.
func ArmDodgeGunAfterReadyFallback() {
	go func() {
		time.Sleep(8 * time.Second)
		if getDodgeGunPhase() != dodgeGunIdle {
			return
		}
		_ = NoteHandsUpReadyDone("intent_play_hands_up", "fallback_timer")
	}()
}

// NoteHandsUpReadyDone Phase 2: READY finished → await bang (not "xong hành động").
// Returns true when IntentDone must NOT speak "xong hành động".
func NoteHandsUpReadyDone(armedIntent, doneTag string) bool {
	// Already in Phase 2 (fallback beat IntentDone): still suppress "xong".
	if DodgeGunBusy() {
		log.Printf("%s suppress xong — already phase=%v (tag=%q)", dodgeGunTag, getDodgeGunPhase(), doneTag)
		return true
	}
	if armedIntent != "intent_play_hands_up" {
		return false
	}
	if doneTag == "" || doneTag == handsUpCompleteTag {
		return false
	}
	log.Printf("%s READY done (%q) — await bang (timeout %v, absRMS≥%.0f)",
		dodgeGunTag, doneTag, DodgeGunAwaitTimeout, BangAbsRMS)
	setDodgeGunPhase(dodgeGunAwaitBang)
	_ = os.Remove(AISelfControlPendingPath)
	clearArmedSelfControl()
	ClearPendingMCPIntent("hands-up await bang")
	DisarmRelistenPending()
	StopEngineMic()
	_ = os.MkdirAll("/run/vic-cloud", 0775)
	_ = os.Remove(dodgeGunBangPath)
	_ = os.WriteFile(dodgeGunAwaitBangPath, []byte("1"), 0644)
	// Decode hybrid now so bang → OLED is immediate.
	PreloadHandsUpHybrid()
	// Bang is detected by vic-anim on always-on wake-word PCM. Do not open a
	// Xiaozhi listen / FakeTrigger — that is what flashed the blue mic.
	go startBangFlagWait()
	return true
}

// FeedDodgeGunSamples is unused for bang now: Xiaozhi mic stays closed like
// other action intents. Kept so process.go can still call it harmlessly.
func FeedDodgeGunSamples(samples []int16) {
	_ = samples
}

func startBangFlagWait() {
	if !bangListenOn.CompareAndSwap(false, true) {
		return
	}
	defer bangListenOn.Store(false)
	_ = os.MkdirAll("/run/vic-cloud", 0775)
	_ = os.Remove(dodgeGunBangPath)
	_ = os.WriteFile(dodgeGunAwaitBangPath, []byte("1"), 0644)
	defer os.Remove(dodgeGunAwaitBangPath)
	defer os.Remove(dodgeGunBangPath)
	defer os.Remove(dodgeGunRMSPath)

	log.Printf("%s listening for bang via anim flag (Xiaozhi mic stays closed)", dodgeGunTag)
	RestoreSystemRXForIntent()

	deadline := time.Now().Add(DodgeGunAwaitTimeout)
	muteUntil := time.Now().Add(DodgeGunMuteHead)
	bang := false
	reason := "timeout"
	peak := 0.0
	heardMax := 0.0

	for time.Now().Before(deadline) {
		if getDodgeGunPhase() != dodgeGunAwaitBang {
			return
		}
		// vic-anim only listens while this file exists. Rewrite it so a
		// transient delete cannot leave the rest of the window deaf.
		_ = os.WriteFile(dodgeGunAwaitBangPath, []byte("1"), 0644)
		if data, err := os.ReadFile(dodgeGunRMSPath); err == nil {
			if v, err2 := parseBangMax(string(data)); err2 == nil && v > heardMax {
				heardMax = v
			}
		}
		if time.Now().Before(muteUntil) {
			// Drop lift-motor / residual SFX spikes written during the settle.
			_ = os.Remove(dodgeGunBangPath)
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if data, err := os.ReadFile(dodgeGunBangPath); err == nil {
			bang = true
			reason = "bang"
			if v, err2 := parseBangPeak(string(data)); err2 == nil {
				peak = v
			}
			break
		}
		// Backup: anim writes current rms about every 50ms. A short bang can
		// raise that sample even if the bang file is late.
		if data, err := os.ReadFile(dodgeGunRMSPath); err == nil {
			if v, err2 := parseBangCurrent(string(data)); err2 == nil && v >= BangAbsRMS {
				bang = true
				reason = "bang"
				peak = v
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if peak <= 0 {
		peak = heardMax
	}
	log.Printf("%s listen end reason=%s bang=%v peak=%.0f animMax=%.0f", dodgeGunTag, reason, bang, peak, heardMax)
	DisarmRelistenPending()
	resolveDodgeGun(bang, reason, peak)
}

func parseBangPeak(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	return strconv.ParseFloat(s, 64)
}

// parseBangCurrent reads the latest chunk rms from "rms=.. max=.. ...".
func parseBangCurrent(s string) (float64, error) {
	for _, field := range strings.Fields(s) {
		if strings.HasPrefix(field, "rms=") {
			return strconv.ParseFloat(strings.TrimPrefix(field, "rms="), 64)
		}
	}
	return 0, nil
}

// parseBangMax reads "rms=.. max=.. ..." written by vic-anim during await.
func parseBangMax(s string) (float64, error) {
	for _, field := range strings.Fields(s) {
		if strings.HasPrefix(field, "max=") {
			return strconv.ParseFloat(strings.TrimPrefix(field, "max="), 64)
		}
	}
	return 0, nil
}

// RunDodgeGunBangListen is the old Xiaozhi-stream entry. Drain only — bang
// detection no longer opens a conversation mic.
func RunDodgeGunBangListen(audio <-chan []byte) {
	for range audio {
		if getDodgeGunPhase() != dodgeGunAwaitBang {
			return
		}
	}
}

func resolveDodgeGun(heardBang bool, reason string, peak float64) {
	if !atomic.CompareAndSwapInt32((*int32)(&dodgeGunState), int32(dodgeGunAwaitBang), int32(dodgeGunResolving)) {
		return
	}
	hit := rand.Intn(2) == 0
	log.Printf("%s resolve hit=%v heardBang=%v reason=%s peak=%.0f",
		dodgeGunTag, hit, heardBang, reason, peak)
	// Keep the live eyes on screen from the bang until the FX frames arrive.
	// The first FX PNG is black except the gun; showing it as a full face
	// blanks the eyes until overlay catches up.
	ArmHandsUpFaceFx()
	// Bang window is over — drop the leftover Xiaozhi listen so FX is not
	// covered by a blue mic, and so the next Hey Vector can start clean.
	StopEngineMic()

	// Block bang-listen return until OLED FX finishes so OnIntent(noaudio) cannot
	// FakeTrigger a full Xiaozhi turn (blue backpack) while PNGs were still loading.
	faceDone := make(chan struct{})
	go func() {
		defer setDodgeGunPhase(dodgeGunIdle)
		RestoreSystemRXForIntent()
		DisarmRelistenPending()

		// Bang → dodge1 fly + dodge1 sound. Miss continues dodge1 (hụt).
		// Hit then switches to gesture_gun shatter + bang sound.
		faceKind := "hit"
		if !hit {
			faceKind = "miss"
		}
		// Picture starts now. Waiting for ALSA made the bullet appear about 2s late.
		PlayHandsUpClipAsync(handsUpClipDodge)
		playHybridFace(faceKind)
		close(faceDone)

		if !hit {
			_ = SpeakText("Haha, you miss!")
		}

		playHandsUpLower()

		cfg := LoadConfig()
		if cfg.Enabled && cfg.SelfControlResume {
			// Same completion flag as other action intents. Watcher sends
			// "xong hành động" only after this full dodge-gun round is done.
			// Keep the round flag until the watcher consumes it so wake
			// cannot reopen the mic before that detect.
			setDodgeGunPhase(dodgeGunIdle)
			_ = os.WriteFile(IntentDonePath, []byte(handsUpCompleteTag), 0644)
			log.Printf("%s done — intent-done %q", dodgeGunTag, handsUpCompleteTag)
			return
		}
		ResetHandsUpSFXGate()
	}()
	<-faceDone
}

func playHandsUpLower() {
	dodgeGunMu.Lock()
	fn := dodgeGunPlayAnimFn
	dodgeGunMu.Unlock()
	if fn == nil {
		return
	}
	if err := fn("anim_voice_hands_up_lower_01"); err != nil {
		log.Println(dodgeGunTag, "lower lift:", err)
	}
}

// SpeakText uses the registered engine SayText hook when present.
func SpeakText(text string) error {
	if speakTextFn == nil {
		log.Println(dodgeGunTag, "SpeakText not registered:", text)
		return nil
	}
	return speakTextFn(text)
}
