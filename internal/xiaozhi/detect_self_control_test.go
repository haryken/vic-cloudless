package xiaozhi

import "testing"

func TestDetectActionShouldRunSkipsStop(t *testing.T) {
	if detectActionShouldRun("intent_imperative_quiet") {
		t.Fatal("stop during xong hành động must stay dropped")
	}
	if detectActionShouldRun("intent_imperative_shutup") {
		t.Fatal("shut up during a detect reply must stay dropped")
	}
	if !detectActionShouldRun("intent_imperative_forward") {
		t.Fatal("forward matched during a detect reply must run")
	}
}

func TestDetectSelfControlEndsReplyWithoutStream(t *testing.T) {
	beginDetectTurn()
	defer endDetectTurn()
	ClearSelfControlSpeechSuppress()
	defer ClearSelfControlSpeechSuppress()

	if maybeStartDetectSelfControl("intent_imperative_quiet") {
		t.Fatal("stop must not cancel the completion sentence")
	}
	if detectActionEndTurn.Load() {
		t.Fatal("stop must not end the detect reply")
	}
	if !maybeStartDetectSelfControl("intent_imperative_forward") {
		t.Fatal("forward during detect must stop the reply")
	}
	if !detectActionEndTurn.Load() || !SelfControlSpeechSuppressed() {
		t.Fatal("forward must end the detect reply")
	}
	if !selfControlTurnShouldEnd() {
		t.Fatal("detect turn must notice the queued action")
	}
	if !takeSelfControlEndTurn() {
		t.Fatal("detect turn must consume the end request")
	}
}
