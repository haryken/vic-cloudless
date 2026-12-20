package xiaozhi

import "testing"

func TestHoldImmediateConfirmationOnlyWhileToolInFlight(t *testing.T) {
	globalCfgMu.Lock()
	prev := globalCfg
	globalCfg.Enabled = true
	globalCfg.SelfControlImmediate = true
	globalCfgMu.Unlock()
	defer func() {
		globalCfgMu.Lock()
		globalCfg = prev
		globalCfgMu.Unlock()
		ClearSelfControlSpeechSuppress()
		for mcpToolCallInFlight() {
			endMCPToolCall()
		}
	}()

	ClearSelfControlSpeechSuppress()
	if HoldImmediateConfirmation("") {
		t.Fatal("chat with no tool call must play immediately")
	}
	if HoldImmediateConfirmation("xong hành động") {
		t.Fatal("detect reply must not hold")
	}

	beginMCPToolCall()
	if !HoldImmediateConfirmation("") {
		t.Fatal("audio during an open tool call must hold")
	}
	if HoldImmediateConfirmation("xong hành động") {
		t.Fatal("detect reply must not hold during a tool call")
	}
	endMCPToolCall()
	if HoldImmediateConfirmation("") {
		t.Fatal("tool call finished, hold must release")
	}

	beginMCPToolCall()
	suppressSelfControlSpeech.Store(true)
	if HoldImmediateConfirmation("") {
		t.Fatal("matched action already suppresses speech, do not keep holding")
	}
}
