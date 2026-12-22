package xiaozhi

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// SelfControlIntentDeliverer sends a matched self-control intent on the current voice stream.
type SelfControlIntentDeliverer func(intent string, params map[string]string) bool

var (
	selfControlDeliverMu         sync.Mutex
	selfControlDeliver           SelfControlIntentDeliverer
	selfControlDeliverGen        uint64
	suppressSelfControlSpeech    atomic.Bool
	suppressedSelfControlEndTurn atomic.Bool
	mcpToolCalls                 atomic.Int32
)

func SetSelfControlIntentDeliverer(fn SelfControlIntentDeliverer) uint64 {
	selfControlDeliverMu.Lock()
	defer selfControlDeliverMu.Unlock()
	selfControlDeliverGen++
	selfControlDeliver = fn
	return selfControlDeliverGen
}

// ClearSelfControlIntentDeliverer drops the stream only if this turn still owns it.
// A replaced turn finishing later must not erase the newer turn's deliverer.
func ClearSelfControlIntentDeliverer(gen uint64) {
	selfControlDeliverMu.Lock()
	defer selfControlDeliverMu.Unlock()
	if gen == selfControlDeliverGen {
		selfControlDeliver = nil
	}
}

func currentSelfControlDeliverer() SelfControlIntentDeliverer {
	selfControlDeliverMu.Lock()
	defer selfControlDeliverMu.Unlock()
	return selfControlDeliver
}

// SelfControlSpeechSuppressed reports that this turn matched immediate self-control
// and the descriptive AI audio must not play.
func SelfControlSpeechSuppressed() bool {
	return suppressSelfControlSpeech.Load()
}

func ClearSelfControlSpeechSuppress() {
	suppressSelfControlSpeech.Store(false)
}

// beginMCPToolCall marks a tools/call that may still turn into an engine action.
// Audio that arrives while that call is open is held only until the call returns.
func beginMCPToolCall() {
	mcpToolCalls.Add(1)
}

func endMCPToolCall() {
	for {
		n := mcpToolCalls.Load()
		if n <= 0 {
			return
		}
		if mcpToolCalls.CompareAndSwap(n, n-1) {
			return
		}
	}
}

func mcpToolCallInFlight() bool {
	return mcpToolCalls.Load() > 0
}

// WaitSelfControlDecision waits briefly for a tools/call that arrived as the
// TTS turn was already ending. The 11:19 lion-dance race finished RunTurn
// before maybeStartSelfControlNow, then the acapela fallback reopened the mic
// over the show.
func WaitSelfControlDecision(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for mcpToolCallInFlight() && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
}

// SelfControlOwnsMic is true when a show or an already-delivered action must
// keep the listen mic closed.
func SelfControlOwnsMic() bool {
	if LionDanceShowActive() || ChristmasShowActive() || HandsUpSFXPlaying() || HandsUpRoundActive() || DodgeGunBusy() {
		return true
	}
	if intent, _, ok := PeekMCPIntentQueued(); ok && MCPAlreadyDeliveredOnSameStream(intent) {
		return true
	}
	return false
}

// HoldImmediateConfirmation holds AI speech only while an immediate turn is
// waiting on a tool call that might be an action. Chat with no tool, and
// info tools that already returned, play as soon as audio arrives.
// Xiaozhi can still send a little TTS before tools/call starts; that prefix
// plays, and a matched action then cancels the speaker.
func HoldImmediateConfirmation(detectText string) bool {
	if detectText != "" || !LoadConfig().SelfControlImmediate {
		return false
	}
	if SelfControlSpeechSuppressed() {
		return false
	}
	return mcpToolCallInFlight()
}

func markSelfControlDelivered(intent string) {
	earlyMu.Lock()
	earlyDeliveredIntent = intent
	earlyMu.Unlock()
}

// maybeStartSelfControlNow runs a matched action immediately when the UI option is on.
func maybeStartSelfControlNow(intent string, params map[string]string) {
	if intent == "" || !LoadConfig().SelfControlImmediate {
		return
	}
	// Detect replies such as "xong hành động" have no listen stream. The model
	// may still call self.vector.stop. Cancelling here cuts that sentence and
	// the mic reopens because playback looks idle. A real action is different:
	// stop the detect reply and let finishDetectTurn start it on a fresh listen.
	deliver := currentSelfControlDeliverer()
	if deliver == nil {
		if maybeStartDetectSelfControl(intent) {
			return
		}
		log.Println("[Xiaozhi] immediate self-control has no stream yet:", intent)
		return
	}
	suppressSelfControlSpeech.Store(true)
	AlsaCancel()
	if intent == "intent_clock_time" {
		alsaRestoreSystemRX()
	}
	MaybePlayHandsUpSFX(intent)
	MaybePlayLionDanceSFX(intent)
	MaybePlayChristmasSFX(intent)
	if !deliver(intent, params) {
		if intent == lionDanceIntent {
			ResetLionDanceSFXGate()
		}
		if intent == christmasIntent {
			ResetChristmasSFXGate()
		}
		if intent == "intent_play_hands_up" {
			ResetHandsUpSFXGate()
		}
		log.Println("[Xiaozhi] immediate self-control delivery failed:", intent)
		return
	}
	markSelfControlDelivered(intent)
	ArmAISelfControlDone(intent)
	if intent == "intent_play_blackjack" {
		MaybeEnterBlackjackFromIntent(intent)
	}
	log.Println("[Xiaozhi] immediate self-control started without descriptive audio:", intent)
	noteImmediateSelfControlStarted()
}

// noteImmediateSelfControlStarted asks the current turn to stop waiting for
// the suppressed confirmation audio. The intent keeps running.
func noteImmediateSelfControlStarted() {
	if !LoadConfig().SelfControlImmediate || !suppressSelfControlSpeech.Load() {
		return
	}
	suppressedSelfControlEndTurn.Store(true)
	log.Println("[Xiaozhi] immediate self-control queued; ending suppressed confirmation turn")
}

func selfControlTurnShouldEnd() bool {
	if weatherFollowupShouldEndTurn() {
		return true
	}
	if detectActionEndTurn.Load() {
		return true
	}
	return suppressedSelfControlEndTurn.Load() && SelfControlSpeechSuppressed()
}

func takeSelfControlEndTurn() bool {
	if takeWeatherEndTurn() {
		return true
	}
	if detectActionEndTurn.CompareAndSwap(true, false) {
		return true
	}
	if !suppressedSelfControlEndTurn.Load() {
		return false
	}
	suppressedSelfControlEndTurn.Store(false)
	return SelfControlSpeechSuppressed()
}

func clearSelfControlEndTurn() {
	clearWeatherEndTurn()
	suppressedSelfControlEndTurn.Store(false)
	detectActionEndTurn.Store(false)
}
