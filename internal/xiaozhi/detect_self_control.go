package xiaozhi

import (
	"sync/atomic"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// Detect replies ("xong hành động", face greet, livestream follow-ups) have no
// engine listen stream. A matched action used to sit in the MCP queue until
// finishDetectTurn or the next Hey Vector cleared it. These flags keep the
// reply from running forever and hand the action to the next listen.
var (
	detectTurnActive    atomic.Bool
	detectActionEndTurn atomic.Bool
)

func beginDetectTurn() {
	detectActionEndTurn.Store(false)
	detectTurnActive.Store(true)
}

func endDetectTurn() {
	detectTurnActive.Store(false)
	detectActionEndTurn.Store(false)
}

// detectActionShouldRun is false for stop/quiet. Those calls during
// "xong hành động" must not cut the completion sentence or run afterwards.
func detectActionShouldRun(intent string) bool {
	switch intent {
	case "", "intent_imperative_quiet", "intent_imperative_shutup":
		return false
	default:
		return true
	}
}

// maybeStartDetectSelfControl handles immediate mode when no listen stream is
// installed. It does not send the intent yet: the detect turn has no streamer.
// finishDetectTurn starts the action after this reply stops.
func maybeStartDetectSelfControl(intent string) bool {
	if !detectTurnActive.Load() || !detectActionShouldRun(intent) {
		return false
	}
	suppressSelfControlSpeech.Store(true)
	AlsaCancel()
	detectActionEndTurn.Store(true)
	log.Println("[Xiaozhi] immediate self-control during detect — stop reply, then run:", intent)
	return true
}

// noteDetectActionQueued ends a non-immediate detect reply once a real action
// is matched. Livestream TTS can otherwise continue for minutes and the queued
// action never starts. Immediate mode already ends the reply above.
func noteDetectActionQueued(intent string) {
	if !detectTurnActive.Load() || !detectActionShouldRun(intent) {
		return
	}
	if LoadConfig().SelfControlImmediate {
		return
	}
	detectActionEndTurn.Store(true)
	log.Println("[Xiaozhi] detect reply queued action; ending reply so the action can run:", intent)
}

// startQueuedDetectAction hands a detect-turn action to the next listen.
// The listen stream delivers it before Xiaozhi opens the mic.
func startQueuedDetectAction() bool {
	intent, params, ok := PeekMCPIntentQueued()
	if !ok || !detectActionShouldRun(intent) {
		return false
	}
	if MCPAlreadyDeliveredOnSameStream(intent) {
		ClearPendingMCPIntent("detect done, already delivered")
		return true
	}
	SetDeferredIntent(intent, params)
	ClearPendingMCPIntent("detect done, run action")
	if err := TriggerRelisten(); err != nil {
		log.Println("[Xiaozhi] detect action relisten:", intent, err)
		return true
	}
	log.Println("[Xiaozhi] detect reply done — starting queued action:", intent)
	return true
}
