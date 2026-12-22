package xiaozhi

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// AI self-control completion → detect "xong hành động" (same pattern as face
// greet / music end). Only armed when cloud delivers a voice self-control
// intent with config self_control_resume; UI actions never arm pending.
// Paths are vars so tests can redirect to a temp dir.
var (
	AISelfControlPendingPath = "/run/vic-cloud/ai-self-control-pending"
	IntentDonePath           = "/run/vic-cloud/intent-done"
)

const (
	// IntentDoneDetectText is sent as listen/detect so the AI speaks then
	// finishDetectTurn reopens the mic like a face greeting.
	IntentDoneDetectText = "xong hành động"
	intentDoneTag        = "[Xiaozhi][IntentDone]"
	intentDonePoll       = 250 * time.Millisecond
	// Drop a pending arm that never finished (behavior never deactivated).
	intentDonePendingMaxAge = 10 * time.Minute
)

var intentDoneOnce sync.Once

var (
	armedSelfControlMu     sync.Mutex
	armedSelfControlIntent string
)

func rememberArmedSelfControl(intent string) {
	armedSelfControlMu.Lock()
	armedSelfControlIntent = strings.TrimSpace(intent)
	armedSelfControlMu.Unlock()
}

func currentArmedSelfControl() string {
	if data, err := os.ReadFile(AISelfControlPendingPath); err == nil {
		if intent := strings.TrimSpace(string(data)); intent != "" {
			return intent
		}
	}
	armedSelfControlMu.Lock()
	defer armedSelfControlMu.Unlock()
	return armedSelfControlIntent
}

func clearArmedSelfControl() {
	armedSelfControlMu.Lock()
	armedSelfControlIntent = ""
	armedSelfControlMu.Unlock()
}

// StartIntentDoneWatcher polls the engine intent-done flag.
func StartIntentDoneWatcher() {
	intentDoneOnce.Do(func() {
		if err := os.MkdirAll(filepath.Dir(IntentDonePath), 0775); err != nil {
			log.Println(intentDoneTag, "mkdir:", err)
		}
		go watchIntentDone()
	})
}

// ArmAISelfControlDone marks that the next engine DeactivateUserIntent should
// raise intent-done. No-op when the resume feature is off (old behavior).
func ArmAISelfControlDone(intent string) {
	cfg := LoadConfig()
	if !cfg.Enabled || !cfg.SelfControlResume {
		return
	}
	intent = strings.TrimSpace(intent)
	if intent == "" {
		intent = "self_control"
	}
	if err := os.MkdirAll(filepath.Dir(AISelfControlPendingPath), 0775); err != nil {
		log.Println(intentDoneTag, "mkdir pending:", err)
		return
	}
	if err := os.WriteFile(AISelfControlPendingPath, []byte(intent), 0644); err != nil {
		log.Println(intentDoneTag, "arm pending:", err)
		return
	}
	rememberArmedSelfControl(intent)
	noteClockWatch(intent)
	log.Println(intentDoneTag, "armed for", intent)
}

// DisarmAISelfControlDone clears pending/done flags (feature toggled off).
func DisarmAISelfControlDone() {
	_ = os.Remove(AISelfControlPendingPath)
	_ = os.Remove(IntentDonePath)
	clearClockWatch()
	clearArmedSelfControl()
}

func watchIntentDone() {
	t := time.NewTicker(intentDonePoll)
	defer t.Stop()
	for range t.C {
		expireStaleSelfControlPending()
		data, err := os.ReadFile(IntentDonePath)
		if err != nil {
			continue
		}
		_ = os.Remove(IntentDonePath)
		tag := strings.TrimSpace(string(data))
		// Silence can deactivate while the matched action is still running.
		// Keep the pending arm so the real action can still finish, and do
		// not start the follow-up speech over that action.
		if tag == "silence" {
			if intent := currentArmedSelfControl(); intent != "" || clockWatchActive() || weatherWaitActive() {
				if intent == "" {
					intent = "self_control"
				}
				_ = os.WriteFile(AISelfControlPendingPath, []byte(intent), 0644)
			}
			log.Printf("%s ignore silence while self-control is still running", intentDoneTag)
			continue
		}
		if clockWatchActive() && tag != "show_clock" {
			log.Printf("%s clock still running — ignore unrelated done %q", intentDoneTag, tag)
			_ = os.WriteFile(AISelfControlPendingPath, []byte("intent_clock_time"), 0644)
			continue
		}
		if tag == "show_clock" {
			clearClockWatch()
		}
		if weatherWaitActive() {
			if tag != "weather_response" {
				log.Printf("%s weather still running — ignore unrelated done %q", intentDoneTag, tag)
				_ = os.WriteFile(AISelfControlPendingPath, []byte("intent_weather_extend"), 0644)
				continue
			}
			log.Printf("%s weather animation finished %q", intentDoneTag, tag)
			notifyWeatherWait()
			continue
		}
		cfg := LoadConfig()
		if !cfg.Enabled || !cfg.SelfControlResume {
			if tag == "hands_up_complete" {
				ResetHandsUpSFXGate()
			}
			ResetLionDanceSFXGate()
			ResetChristmasSFXGate()
			log.Printf("%s got done %q — feature off, ignore", intentDoneTag, tag)
			continue
		}
		armed := currentArmedSelfControl()
		// Hands-up READY is not the end of the action. Await bang + FX first.
		// The real completion flag is hands_up_complete, then "xong hành động".
		if tag == "hands_up_complete" {
			ResetHandsUpSFXGate()
		} else if NoteHandsUpReadyDone(armed, tag) || DodgeGunBusy() {
			clearArmedSelfControl()
			continue
		}
		clearArmedSelfControl()
		// vic-anim stops the lion clip with the animation. Wait only for that
		// stop to land before "xong hành động".
		if armed == lionDanceIntent {
			go func(doneTag string) {
				WaitLionDanceSFXIdle(3 * time.Second)
				ResetLionDanceSFXGate()
				log.Printf("%s engine finished %q — detect %q", intentDoneTag, doneTag, IntentDoneDetectText)
				runWakeDetect(intentDoneTag, IntentDoneDetectText)
			}(tag)
			continue
		}
		if armed == christmasIntent {
			go func(doneTag string) {
				WaitChristmasSFXIdle(8 * time.Second)
				ResetChristmasSFXGate()
				log.Printf("%s engine finished %q — detect %q", intentDoneTag, doneTag, IntentDoneDetectText)
				runWakeDetect(intentDoneTag, IntentDoneDetectText)
			}(tag)
			continue
		}
		log.Printf("%s engine finished %q — detect %q", intentDoneTag, tag, IntentDoneDetectText)
		go runWakeDetect(intentDoneTag, IntentDoneDetectText)
	}
}

func expireStaleSelfControlPending() {
	info, err := os.Stat(AISelfControlPendingPath)
	if err != nil {
		return
	}
	if time.Since(info.ModTime()) < intentDonePendingMaxAge {
		return
	}
	log.Println(intentDoneTag, "expire stale pending")
	_ = os.Remove(AISelfControlPendingPath)
	clearClockWatch()
	clearArmedSelfControl()
}
