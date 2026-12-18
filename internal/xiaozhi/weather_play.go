package xiaozhi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// weatherEndTurn asks the current weather turn to stop once the tool result
// has been sent. The suppressed weather sentences must not delay "xong hành động".
var weatherEndTurn atomic.Bool

type weatherFollowup struct {
	active  bool
	resume  bool
	summary string
}

var (
	weatherFollowMu sync.Mutex
	weatherFollow   weatherFollowup
)

func weatherSummaryFromResult(text string) string {
	var payload struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal([]byte(text), &payload) == nil && payload.Summary != "" {
		return payload.Summary
	}
	return text
}

func noteWeatherFollowup(resume bool, summary string) {
	weatherFollowMu.Lock()
	weatherFollow = weatherFollowup{active: true, resume: resume, summary: summary}
	weatherFollowMu.Unlock()
}

func takeWeatherFollowup() weatherFollowup {
	weatherFollowMu.Lock()
	defer weatherFollowMu.Unlock()
	follow := weatherFollow
	weatherFollow = weatherFollowup{}
	weatherEndTurn.Store(false)
	return follow
}

func weatherFollowupShouldEndTurn() bool {
	weatherFollowMu.Lock()
	defer weatherFollowMu.Unlock()
	return weatherFollow.active && weatherFollow.resume
}

// noteWeatherToolResultSent lets the weather turn end after the tool result
// is already with the AI. Resume off keeps the current finish behavior.
func noteWeatherToolResultSent() {
	if weatherFollowupShouldEndTurn() {
		weatherEndTurn.Store(true)
		log.Println("[Weather] tool result sent; ending suppressed weather turn")
	}
}

func takeWeatherEndTurn() bool {
	if !weatherEndTurn.Load() {
		return false
	}
	if !SelfControlSpeechSuppressed() || !weatherFollowupShouldEndTurn() {
		weatherEndTurn.Store(false)
		return false
	}
	weatherEndTurn.Store(false)
	return true
}

func clearWeatherEndTurn() {
	weatherEndTurn.Store(false)
}

// PrepareWeatherToolResult records how this weather action should finish.
// Resume on: stay quiet now; "xong hành động" will make the AI speak next.
// Resume off: return the weather summary so it is reported once, then stop.
func PrepareWeatherToolResult(text string) string {
	resume := LoadConfig().SelfControlResume
	summary := weatherSummaryFromResult(text)
	noteWeatherFollowup(resume, summary)
	if resume {
		log.Println("[Weather] sau self-control đang bật — sẽ gửi xong hành động để AI nói tiếp")
		return `{"status":"ok","animation":"finished","speak_now":false,"next":"wait for xong hành động"}`
	}
	log.Println("[Weather] sau self-control đang tắt — báo thời tiết xong thì dừng")
	return text
}

// StartWeatherFollowupAfterTurn finishes a weather action according to
// Sau self-control. handled means the caller must not reopen the mic itself.
func StartWeatherFollowupAfterTurn() (handled bool, resume bool) {
	follow := takeWeatherFollowup()
	if !follow.active {
		return false, false
	}
	if !follow.resume {
		log.Println("[Weather] weather report finished — mic closed until Hey Vector / button")
		return true, false
	}
	go func() {
		deadline := time.Now().Add(12 * time.Second)
		for IsBusy() && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		log.Println("[Weather] sending", IntentDoneDetectText, "so AI speaks next")
		runWakeDetect("[Weather]", IntentDoneDetectText)
	}()
	return true, true
}

// WeatherIntentDeliverer sends the weather intent to the engine on the current
// voice stream. The stream layer registers it for the duration of a turn.
type WeatherIntentDeliverer func(intent string, params map[string]string) bool

var (
	weatherDeliverMu sync.Mutex
	weatherDeliver   WeatherIntentDeliverer

	weatherWaitMu sync.Mutex
	weatherWaitCh chan struct{}
)

// SetWeatherIntentDeliverer registers how the current turn delivers an intent.
// Pass nil when the turn ends.
func SetWeatherIntentDeliverer(fn WeatherIntentDeliverer) {
	weatherDeliverMu.Lock()
	weatherDeliver = fn
	weatherDeliverMu.Unlock()
}

func currentWeatherDeliverer() WeatherIntentDeliverer {
	weatherDeliverMu.Lock()
	defer weatherDeliverMu.Unlock()
	return weatherDeliver
}

func weatherWaitActive() bool {
	weatherWaitMu.Lock()
	defer weatherWaitMu.Unlock()
	return weatherWaitCh != nil
}

func beginWeatherWait() chan struct{} {
	ch := make(chan struct{}, 1)
	weatherWaitMu.Lock()
	weatherWaitCh = ch
	weatherWaitMu.Unlock()
	return ch
}

func endWeatherWait() {
	weatherWaitMu.Lock()
	weatherWaitCh = nil
	weatherWaitMu.Unlock()
}

func notifyWeatherWait() {
	weatherWaitMu.Lock()
	ch := weatherWaitCh
	weatherWaitMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// playWeatherIntentAndWait shows the weather animation with the fetched data
// and waits until that action finishes. The caller then returns the tool
// result to the AI. false means the animation was not started here.
func playWeatherIntentAndWait(intent string, params map[string]string) bool {
	deliver := currentWeatherDeliverer()
	if deliver == nil || intent == "" {
		return false
	}
	// Weather animation and its spoken forecast are system audio. Keep RX on
	// the system volume so they follow master_volume like other self-controls.
	alsaRestoreSystemRX()
	// Like the other self-controls, the weather action itself does not add an
	// AI sentence. The forecast is spoken later, after "xong hành động".
	suppressSelfControlSpeech.Store(true)
	AlsaCancel()
	done := beginWeatherWait()
	defer endWeatherWait()

	_ = os.MkdirAll(filepath.Dir(AISelfControlPendingPath), 0775)
	_ = os.Remove(IntentDonePath)
	if err := os.WriteFile(AISelfControlPendingPath, []byte(intent), 0644); err != nil {
		log.Println("[Weather] could not arm animation completion:", err)
		return false
	}
	rememberArmedSelfControl(intent)
	if !deliver(intent, params) {
		_ = os.Remove(AISelfControlPendingPath)
		log.Println("[Weather] animation was not delivered")
		return false
	}
	log.Println("[Weather] animation started; waiting for it to finish before answering the AI")
	select {
	case <-done:
		log.Println("[Weather] animation finished; sending action completion to AI")
	case <-time.After(35 * time.Second):
		log.Println("[Weather] animation wait timed out; sending weather result to AI")
		_ = os.Remove(AISelfControlPendingPath)
		_ = os.Remove(IntentDonePath)
	}
	return true
}
