package xiaozhi

import (
	"sync"
	"sync/atomic"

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
	suppressSelfControlSpeech.Store(true)
	AlsaCancel()
	if intent == "intent_clock_time" {
		alsaRestoreSystemRX()
	}
	deliver := currentSelfControlDeliverer()
	if deliver == nil {
		log.Println("[Xiaozhi] immediate self-control has no stream yet:", intent)
		return
	}
	if !deliver(intent, params) {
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
	return suppressedSelfControlEndTurn.Load() && SelfControlSpeechSuppressed()
}

func takeSelfControlEndTurn() bool {
	if takeWeatherEndTurn() {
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
}
