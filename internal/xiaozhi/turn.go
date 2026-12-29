package xiaozhi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// TurnResult holds the outcome of a Xiaozhi voice turn.
type TurnResult struct {
	// STTText is the transcribed text from the mic audio.
	STTText string
	// ResponseText is the LLM/TTS sentence text (what the robot should say).
	ResponseText string
	// RobotIntent is the robot intent string from an MCP tool call (may be empty).
	RobotIntent string
	// RobotIntentParams are engine parameters for RobotIntent (JSON object keys).
	RobotIntentParams map[string]string
	// PCMChunks is legacy one-shot PCM (unused when StreamedAudio is set).
	PCMChunks [][]byte
	// StreamedAudio is true when TTS was streamed to the speaker during RunTurn
	// (ESP32-style); caller must not re-trigger playback.
	StreamedAudio bool
	// PCMBytes is total 16kHz s16le PCM appended during streaming (for playback wait).
	PCMBytes int
	// AudioStartedAt is when the first TTS PCM frame was streamed (zero if none).
	AudioStartedAt time.Time
	// EndConversation is true after server goodbye / WSS drop on bye — caller must
	// NOT continuous-relisten (would reopen mic + WebSocket).
	EndConversation bool
}

// RunTurn executes a complete Xiaozhi voice turn:
//  1. Connect to server (or reuse), send hello
//  2. ListenStart, stream audio from audioBuf, ListenStop
//  3. Wait for STT text
//  4. Send text, wait for TTS; decode Opus→PCM and stream to speaker as frames arrive
//
// audioStream is a channel of PCM 16kHz s16le chunks (same as vtr.Process input).
// afterSTT, if non-nil, is called once STT text is available (before TTS wait) so the
// caller can close the Vector listening UI before the engine's ~10s stream timeout.
func RunTurn(ctx context.Context, audioStream <-chan []byte, cfg Config, afterSTT func(stt string)) (*TurnResult, error) {
	return runTurn(ctx, audioStream, cfg, afterSTT, "")
}

// RunDetectTurn opens (or reuses) the session, sends a wake-style
// listen/detect with text instead of mic audio, and streams the reply TTS.
// No engine listen is involved, so the caller handles relisten afterwards.
func RunDetectTurn(cfg Config, text string) (*TurnResult, error) {
	return runTurn(context.Background(), nil, cfg, nil, text)
}

func runTurn(ctx context.Context, audioStream <-chan []byte, cfg Config, afterSTT func(stt string), detectText string) (*TurnResult, error) {
	// Own budget for dial/STT/TTS. Mic end is signalled by audioStream closing
	// (CloseSend→micDone). Barge-in cancels turnCtx via BindTurn only —
	// do NOT tie turnCancel to strm.ctx: afterSTT→OnIntent closes the streamer
	// and would abort TTS before playback (false "barge-in").
	_ = ctx
	// Face greet sends detect text. Do not dial or open the speaker while a
	// YouTube song is playing — that steals MultiMedia2 and cuts the song.
	// Hey Vector (empty detect) still stops the song below.
	if detectText != "" && MusicPlaying() {
		log.Printf("[Xiaozhi] skip detect %q — music playing", detectText)
		return nil, ErrAborted
	}
	// A new user turn must be allowed to speak. The previous self-control
	// turn may still have descriptive audio suppressed.
	ClearSelfControlSpeechSuppress()
	// Detect replies, including "xong hành động", must be spoken. The previous
	// self-control turn may still have descriptive audio suppressed.
	if detectText != "" {
		ClearSelfControlSpeechSuppress()
		// Completion detect stays the short phrase for every AI backend.
		// Xiaozhi drops or times out when listen/detect carries a long sentence.
		if strings.HasPrefix(strings.TrimSpace(detectText), IntentDoneDetectText) {
			detectText = IntentDoneDetectText
		}
	}
	if IsDirectAPIBackend(cfg.Backend) {
		return runOpenAITurn(audioStream, cfg, afterSTT, ExpandSilencePromptDetect(detectText))
	}
	turnCtx, turnCancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer turnCancel()

	keepSession := PersistentSession()
	forceClose := false
	endConversation := false

	var headset *btMic
	if detectText == "" {
		// Any new listen owns the speaker (also covers wakes not seen as hotword).
		StopMusic("new listen")
		headset = beginBTMic()
		defer headset.close()
	}

	// tools/list is answered once per session: drop it if the music source
	// changed so the server sees (or stops seeing) self.music.play.
	if mcp := SessionMCP(); mcp != nil && mcp.ToolsListed() && mcp.MusicToolsListed() != MusicToolsEnabled(cfg) {
		InvalidateSession("music_source_changed")
	}

	// Reuse persistent WSS in continuous mode (ESP32-style same session_id).
	client, err := EnsureConnected(turnCtx, cfg)
	if err != nil {
		return nil, fmt.Errorf("xiaozhi dial: %w", err)
	}
	turnGen := BindTurn(turnCancel)
	defer func() {
		UnbindTurn(turnGen)
		if turnCtx.Err() == context.Canceled {
			// Never wipe PCM/flags on barge-in — BargeIn already stopped anim;
			// CleanupPlaybackFiles races the next turn's StreamStart (silent TTS).
			// MarkActivity is a no-op while the replacement turn is bound/playing,
			// so we cannot re-arm the 30s idle timer under live music.
			if keepSession {
				MarkActivity()
			}
			return
		}
		FinishTurn(turnGen, keepSession, forceClose)
	}()

	log.Println("[Xiaozhi][Mic] listen round; session:", client.SessionID(), "persistent:", keepSession)
	ResetMicUplink()

	// Only abort if a prior turn truncated server TTS. Aborting before every listen
	// confuses tenclass and yields no STT on the next utterance.
	if ConsumePendingServerAbort() {
		if err := client.SendAbortSpeaking("prior_tts_truncated"); err != nil {
			log.Println("[Xiaozhi] abort before listen:", err)
		}
	}
	client.DrainEventChannels()

	// MCP pump runs on the session (started in EnsureConnected). Do not create a
	// second handler that races on mcpCh — that used to drop handshake replies.
	if mcp := SessionMCP(); mcp != nil && !mcp.ToolsListed() {
		log.Println("[Xiaozhi] MCP tools not listed yet — waiting briefly before listen")
		waitMCPHandshake(turnCtx, mcp, 2*time.Second)
	}

	enc, encErr := NewEncoder()
	dec, decErr := NewDecoder()

	var sttText string
	if detectText != "" {
		// Detect turn: the text stands in for the user's utterance.
		sttText = detectText
		if err := client.SendWakeDetect(detectText); err != nil {
			log.Println("[Xiaozhi] listen detect failed, redialing:", err)
			InvalidateSession("listen_detect_failed")
			client, err = EnsureConnected(turnCtx, cfg)
			if err != nil {
				forceClose = true
				return nil, fmt.Errorf("xiaozhi redial: %w", err)
			}
			if err := client.SendWakeDetect(detectText); err != nil {
				forceClose = true
				return nil, fmt.Errorf("listen detect: %w", err)
			}
		}
		log.Printf("[Xiaozhi] listen detect %q sent; session: %s", detectText, client.SessionID())
	} else {
		// --- Phase 1: stream mic audio to server ---
		if err := client.ListenStart(); err != nil {
			log.Println("[Xiaozhi] listen start failed, redialing:", err)
			InvalidateSession("listen_start_failed")
			client, err = EnsureConnected(turnCtx, cfg)
			if err != nil {
				forceClose = true
				return nil, fmt.Errorf("xiaozhi redial: %w", err)
			}
			log.Println("[Xiaozhi] listen round on session:", client.SessionID(), "persistent:", keepSession, "(after redial)")
			if err := client.ListenStart(); err != nil {
				forceClose = true
				return nil, fmt.Errorf("listen start: %w", err)
			}
		}
		log.Println("[Xiaozhi][Mic] ListenStart OK — waiting for anim uplink")

		idleTimeout := time.Duration(cfg.IdleTimeoutSec) * time.Second
		if idleTimeout < 5*time.Second {
			idleTimeout = 5 * time.Second
		}

		var capture micCapture
		var capErr error
		mic, releaseMic := headset.stream(audioStream)
		if VADListenMode(cfg) {
			capture, capErr = captureVAD(turnCtx, client, mic, enc, encErr)
		} else {
			capture, capErr = captureFixed(turnCtx, client, mic, enc, encErr)
		}
		releaseMic()
		if capErr != nil {
			forceClose = capture.forceClose
			return nil, capErr
		}
		audioSendCount := capture.frames

		// Beat engine Intent timeout (NoCloud) as soon as mic closes — Xiaozhi STT
		// continues on WSS independently of the Vector cloud stream.
		if afterSTT != nil {
			afterSTT("")
		}

		// --- Phase 2: wait for STT ---
		// Short utterance / silence after FakeTrigger: don't hang 30s on NoCloud.
		sttTimeout := idleTimeout + 10*time.Second
		if audioSendCount < 150 {
			sttTimeout = 8 * time.Second
		}
		// A listen right after barge-in used to sit through the full STT wait
		// when the aborted session never answered. Fresh session should reply
		// during capture; if it does not, fail fast instead of freezing ~30s.
		if consumeBargeInFreshListen() && sttTimeout > 5*time.Second {
			sttTimeout = 5 * time.Second
		}
		sttTimer := time.NewTimer(sttTimeout)
		defer sttTimer.Stop()
		sttWaitStart := time.Now()
		log.Printf("[Xiaozhi][Mic] waiting for STT (sent %d frames, timeout %v)", audioSendCount, sttTimeout)
	sttWait:
		for {
			select {
			case sttText = <-client.STTCh():
				log.Printf("[Xiaozhi][Mic] STT ok (+%v wait): %q",
					time.Since(sttWaitStart).Round(time.Millisecond), sttText)
				break sttWait
			// Do NOT drain TTS/LLM/Audio while waiting for STT — server may already be
			// streaming the reply (see TRACE: binary #1..N before "waiting for STT").
			case err := <-client.ErrCh():
				return nil, fmt.Errorf("waiting for STT: %w", err)
			case <-sttTimer.C:
				log.Printf("[Xiaozhi][Mic] STT timeout after %v (sent %d frames)",
					time.Since(sttWaitStart).Round(time.Millisecond), audioSendCount)
				return nil, fmt.Errorf("timeout waiting for STT (sent %d frames)", audioSendCount)
			case <-turnCtx.Done():
				if turnCtx.Err() == context.Canceled {
					return nil, ErrAborted
				}
				return nil, turnCtx.Err()
			}
		}

		if sttText == "" {
			log.Println("[Xiaozhi][Mic] STT empty string from server")
			return nil, fmt.Errorf("empty STT result")
		}
	}

	// Self-control is ESP32-style only: STT → LLM → tools/call (self.vector.*).
	// Do NOT keyword-match here — that bypasses the LLM like Vosk, which is not what we want.
	//
	// When tools/call arrives, QUEUE the robot intent and still wait for TTS confirmation
	// ("mình sẽ bắn pháo hoa…"). Returning early here skipped speech and looked like keyword match.

	var pendingRobotIntent string
	var pendingRobotParams map[string]string
	mcpBeforeSendText := false

	// MCP pump may have already queued tools/call (and handshake) during listen/STT.
	if intent, params, ok := PeekMCPIntentQueued(); ok {
		pendingRobotIntent = intent
		pendingRobotParams = params
		mcpBeforeSendText = true
		log.Println("[Xiaozhi] MCP action already queued before SendText:", pendingRobotIntent)
	}

	// NEVER DrainEventChannels after STT. Tenclass already pushed tts/start + Opus
	// before SendText; draining here was deleting the spoken head ("Tao sẽ kể…").
	// Stale prior-turn events were cleared at listen start.

	// Do NOT release listen UI before stream arm — that starts getout ~3s before
	// ExternalAudio is ready and was pairing with "silent speaker" after early-TTS queue.
	listenUIReleased := false
	releaseListenUI := func(reason string) {
		_ = reason
		if afterSTT == nil || listenUIReleased {
			return
		}
		listenUIReleased = true
		afterSTT(sttText)
	}

	// --- Phase 3: send STT text unless server already ran tools for this utterance ---
	if detectText != "" {
		// listen/detect already carries the text.
	} else if mcpBeforeSendText {
		log.Println("[Xiaozhi] skip SendText — server already issued MCP; waiting for TTS")
	} else if err := client.SendText(sttText); err != nil {
		return nil, fmt.Errorf("send text: %w", err)
	}

	doStream := cfg.TTSMode == "xiaozhi"
	var responseText string
	var ttsSentences []string // every sentence_start.text from server (in order)
	var llmFullText strings.Builder
	var allPCM []byte // only used when not streaming (acapela / decode fail path)
	ttsStarted := false
	sawTTSStart := false
	ttsStopped := false
	streamStarted := false
	streamEnded := false
	var streamGen uint64
	var immediateHold []byte
	headPadDone := false // Plan A: one head silence pad per stream before real PCM
	// Soft-cap continuous server TTS. If no Opus for a while the cloud often
	// stalled without TTSStop (listener stuck in silence keepalive).
	// First-audio wait stays generous; after speech has started, end sooner
	// so the mic reopens quickly when TTSStop is late on later turns.
	const ttsIdleGap = 12 * time.Second
	// 1.2s and 8s both aborted a story while the server was only paused
	// between chunks (8s fired mid-sentence, then the rest was discarded).
	// 12s is the gap from before that: long enough for those pauses, still
	// ends a stream that never sends TTSStop.
	const ttsAfterAudioIdle = 12 * time.Second
	// Mid-list / mid-clause (trailing comma) often needs a longer pause before
	// the next Opus chunk — give the cloud more time before we cut.
	const ttsIncompleteIdle = 20 * time.Second
	// 250s cut every "super long" story while Opus was still arriving
	// (log: "TTS absolute deadline reached" at ~4m10s, then the mic reopened).
	// Silence is already ended by ttsAfterAudioIdle. This cap only stops a
	// stream that never goes quiet.
	const ttsAbsoluteMax = 20 * time.Minute
	const ttsSoftCapPCMBytes = 20 * 60 * 16000 * 2 // ~20min of 16kHz s16le
	ttsAbsoluteDeadline := time.After(ttsAbsoluteMax)
	idleTicker := time.NewTicker(1 * time.Second)
	defer idleTicker.Stop()
	clearSelfControlEndTurn()
	weatherEndTicker := time.NewTicker(100 * time.Millisecond)
	defer weatherEndTicker.Stop()
	ttsPhaseStart := time.Now()
	var firstAudioAt time.Time
	lastAudioAt := time.Time{}
	// lastTTSActivity covers Opus + sentence_start + LLM chunks so a pause
	// between announced sentences does not trip idle before more audio arrives.
	lastTTSActivity := time.Time{}
	audioFrames := 0
	audioOpusBytes := 0
	pcmBytesStreamed := 0
	partialTTSAbort := false
	var audioProbe ttsAudioProbe
	bindTTSProbe(&audioProbe)
	defer bindTTSProbe(nil)

	abortServerTTS := func(reason string) {
		MarkPendingServerAbort()
		client.DiscardStaleReply()
		if err := client.SendAbortSpeaking(reason); err != nil {
			log.Println("[Xiaozhi] abort speaking:", err)
		}
		client.DrainEventChannels()
		// Truncating mid-reply then reusing the same WSS lets tenclass mix the
		// aborted generation into the next turn (garbled interleaved text/audio).
		if reason == "idle_timeout" || reason == "max_duration" || reason == "soft_cap" {
			partialTTSAbort = true
		}
	}

	noteTTSActivity := func() {
		lastTTSActivity = time.Now()
	}

	// Trailing comma / ellipsis / no terminal punct → reply likely mid-thought.
	sentenceLooksIncomplete := func(s string) bool {
		s = strings.TrimSpace(s)
		if s == "" {
			return false
		}
		r := []rune(s)
		last := r[len(r)-1]
		switch last {
		case '.', '!', '?', '。', '！', '？', '…':
			return false
		case ',', '、', ';', ':', '，', '；', '：':
			return true
		default:
			return true
		}
	}

	endStream := func() {
		if streamStarted && !streamEnded {
			_ = StreamEnd()
			streamEnded = true
		}
	}

	// Under ALSA, WSS demux may deliver TTSStateStop while Opus frames are still
	// sitting in audioCh — flush them before closing the FIFO or speech cuts off.
	flushQueuedOpus := func() {
		if !UseAlsaPlayback() || !streamStarted || streamEnded {
			return
		}
		flushed := 0
		timer := time.NewTimer(300 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case opusFrame := <-client.AudioCh():
				if dec == nil || decErr != nil {
					continue
				}
				pcm24k, err := dec.DecodeFrame(opusFrame)
				if err != nil {
					continue
				}
				pcm16k := Downsample24kTo16k(pcm24k)
				if StreamAppendSuspended() || DropPostCaptureOpus() {
					continue
				}
				if _, err := StreamAppend(pcm16k); err != nil {
					return
				}
				pcmBytesStreamed += len(pcm16k)
				audioFrames++
				lastAudioAt = time.Now()
				flushed++
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(150 * time.Millisecond)
			case <-timer.C:
				if flushed > 0 {
					log.Printf("[Xiaozhi][ALSA] flushed %d queued Opus frames before StreamEnd", flushed)
				}
				return
			}
		}
	}

	endStreamFlush := func() {
		flushQueuedOpus()
		endStream()
	}

	defer func() {
		if turnCtx.Err() == context.Canceled {
			return
		}
		endStreamFlush()
	}()

	resetStaleTTSBlip := func() {
		if streamStarted {
			_ = RequestCancelPlayback()
			streamStarted = false
			streamEnded = false
			SetPlaying(false)
		}
		audioFrames = 0
		audioOpusBytes = 0
		pcmBytesStreamed = 0
		firstAudioAt = time.Time{}
		lastAudioAt = time.Time{}
		lastTTSActivity = time.Time{}
		sawTTSStart = false
		ttsStarted = false
		ttsSentences = nil
		responseText = ""
		llmFullText.Reset()
		headPadDone = false
	}

	for !ttsStopped {
		select {
		case ttsMsg := <-client.TTSCh():
			switch ttsMsg.State {
			case TTSStateStart:
				ttsStarted = true
				sawTTSStart = true
				MarkTTSPending()
				noteTTSActivity()
				audioProbe.reset()
				log.Printf("[Xiaozhi][TTS] start (server); tts_gain=%d%% chat_rx=%d", ttsGainPct.Load(), ChatTTSRX())
			case TTSStateSentenceStart:
				if ttsMsg.Text != "" {
					responseText = ttsMsg.Text
					ttsSentences = append(ttsSentences, ttsMsg.Text)
					noteTTSActivity()
					log.Printf("[Xiaozhi][TTS] sentence #%d: %q", len(ttsSentences), ttsMsg.Text)
				}
			case TTSStateStop:
				// The found/not-found reply comes after self.music.play returns.
				if MusicToolInFlight() {
					log.Println("[Xiaozhi][TTS] ignoring stop while self.music.play is searching")
					continue
				}
				if btToolInFlight.Load() {
					log.Println("[Xiaozhi][TTS] ignoring stop while a Bluetooth tool is running")
					continue
				}
				// Stale stop from a prior truncated TTS (arrived after SendText).
				if audioFrames == 0 && !sawTTSStart {
					log.Println("[Xiaozhi][TTS] ignoring stale stop (no start/audio yet)")
					continue
				}
				if audioFrames < 5 && time.Since(ttsPhaseStart) < 800*time.Millisecond && responseText == "" {
					log.Printf("[Xiaozhi][TTS] ignoring likely-stale stop (%d frames in %v)",
						audioFrames, time.Since(ttsPhaseStart).Round(time.Millisecond))
					resetStaleTTSBlip()
					continue
				}
				// Intro stop during capture, or late stop after Soft StreamEnd while
				// waiting for analysis — ignore briefly. After tool reply, a stop with
				// no analysis stream means the server finished; do not hang 25s.
				if IgnorePrematureTTSStop() {
					// Only end when analysis stream was actually armed/playing.
					// audioFrames>0 alone is wrong: intro Opus still increments the
					// counter while DropPostCaptureOpus discards it — that made us
					// "end normally" with no "streaming analysis after camera" (silent).
					if PostCaptureToolDone() && streamStarted {
						log.Printf("[Xiaozhi][TTS] analysis stop after %d frames — ending normally", audioFrames)
						ClearAwaitPostCaptureStream()
						ttsStopped = true
						endStreamFlush()
						continue
					}
					if PostCaptureToolDone() && !streamStarted &&
						PostCaptureAwaitTimedOut(2*time.Second) {
						rx, dropped := client.AudioRXStats()
						log.Printf("[Xiaozhi][TTS] post-camera stop with no analysis — abort (rx=%d dropped=%d)",
							rx, dropped)
						abortServerTTS("post_camera_no_analysis")
						AbandonPostCaptureAwait("tts_stop_no_analysis")
						ttsStopped = true
						endStreamFlush()
						continue
					}
					log.Println("[Xiaozhi][TTS] ignoring premature stop during/after camera")
					// Clear intro frame counts so a later stop cannot look like analysis.
					if AwaitPostCaptureStream() || StreamAppendSuspended() {
						lastAudioAt = time.Time{}
						lastTTSActivity = time.Time{}
						sawTTSStart = false
						audioFrames = 0
						pcmBytesStreamed = 0
						firstAudioAt = time.Time{}
						streamEnded = false
						SetPlaying(false)
					}
					continue
				}
				ttsStopped = true
				pcmMs := pcmBytesStreamed / 32
				if !doStream && len(allPCM) > pcmBytesStreamed {
					pcmMs = len(allPCM) / 32
				}
				if audioFrames > 0 {
					rx, dropped := client.AudioRXStats()
					log.Printf("[Xiaozhi][TTS] stop — ~%dms audio, %d sentences, first +%v total %v (rx=%d dropped=%d)",
						pcmMs, len(ttsSentences),
						firstAudioAt.Sub(ttsPhaseStart).Round(time.Millisecond),
						time.Since(ttsPhaseStart).Round(time.Millisecond),
						rx, dropped)
					if len(ttsSentences) > 0 {
						log.Printf("[Xiaozhi][TTS] transcript (%d): %s",
							len(ttsSentences), strings.Join(ttsSentences, " | "))
					}
					audioProbe.logSummary("stop")
					if dropped > 0 {
						log.Printf("[Xiaozhi][TTS] WARNING: %d WSS frames dropped — possible missing head", dropped)
					}
				} else {
					rx, dropped := client.AudioRXStats()
					log.Printf("[Xiaozhi][TTS] stop — no audio (wss_rx=%d dropped=%d)", rx, dropped)
				}
				endStreamFlush()
			}

		case llmMsg := <-client.LLMCh():
			if llmMsg.Text != "" {
				llmFullText.WriteString(llmMsg.Text)
				if responseText == "" {
					responseText = llmMsg.Text
				}
				// Skip emoji-only LLM chatter in logs.
				if len([]rune(llmMsg.Text)) > 2 {
					noteTTSActivity()
					log.Printf("[Xiaozhi][LLM] chunk: %q", llmMsg.Text)
				}
			}
			ttsStarted = true

		case opusFrame := <-client.AudioCh():
			ttsStarted = true

			// Decode Opus→16k PCM. Robot anim redirects StartStreamOpus to the
			// growing PCM file — writing Opus FIFOs produced silent speakers.
			if dec == nil || decErr != nil {
				continue
			}
			pcm24k, err := dec.DecodeFrame(opusFrame)
			if err != nil {
				log.Println("[Xiaozhi][TTS] opus decode error:", err)
				continue
			}
			pcm16k := Downsample24kTo16k(pcm24k)
			audioProbe.noteDownsample(pcm16k)
			if SelfControlSpeechSuppressed() {
				audioFrames++
				audioOpusBytes += len(opusFrame)
				lastAudioAt = time.Now()
				noteTTSActivity()
				immediateHold = nil
				continue
			}
			if len(immediateHold) > 0 && !HoldImmediateConfirmation(detectText) {
				if err := releaseImmediateHold(immediateHold, &streamStarted, &streamEnded, &streamGen, &pcmBytesStreamed, &firstAudioAt); err != nil {
					log.Println("[Xiaozhi] held confirmation playback:", err)
				}
				immediateHold = nil
			}
			if HoldImmediateConfirmation(detectText) {
				audioFrames++
				audioOpusBytes += len(opusFrame)
				lastAudioAt = time.Now()
				noteTTSActivity()
				immediateHold = append(immediateHold, pcm16k...)
				continue
			}
			if !doStream {
				audioFrames++
				audioOpusBytes += len(opusFrame)
				lastAudioAt = time.Now()
				noteTTSActivity()
				allPCM = append(allPCM, pcm16k...)
				continue
			}

			// Drop Opus while camera holds the speaker (streamSuspend).
			// Do not bump audioFrames here — intro leftovers must not look like analysis.
			if StreamAppendSuspended() || DropPostCaptureOpus() {
				if streamStarted {
					streamStarted = false
					streamEnded = false
					SetPlaying(false)
					headPadDone = false
				}
				continue
			}

			// Camera path soft-ended ALSA/ExternalAudio out-of-band; streamStarted
			// may still be true if no Opus arrived during suspend — force re-arm.
			if ConsumePlaybackForceRearm() ||
				(UseAlsaPlayback() && streamStarted && !AlsaActive() &&
					(AwaitPostCaptureStream() || PostCaptureToolDone())) {
				log.Println("[Xiaozhi][TTS] re-arm after camera (speaker was soft-ended)")
				streamStarted = false
				streamEnded = false
				headPadDone = false
				SetPlaying(false)
			}

			audioFrames++
			audioOpusBytes += len(opusFrame)
			lastAudioAt = time.Now()
			noteTTSActivity()

			if !streamStarted {
				if AwaitPostCaptureStream() || PostCaptureToolDone() {
					if newDec, err := NewDecoder(); err == nil {
						dec = newDec
						decErr = nil
					}
					pcmBytesStreamed = 0
					ttsSentences = nil
					log.Println("[Xiaozhi][TTS] streaming analysis after camera")
				}
				if !sawTTSStart {
					log.Println("[Xiaozhi][TTS] first audio before server start msg")
				}
				primeBytes, err := ArmStreamWithSilencePrime()
				if err != nil {
					log.Println("[Xiaozhi][TTS] stream start:", err)
					doStream = false
					allPCM = append(allPCM, pcm16k...)
					continue
				}
				pcmBytesStreamed += primeBytes
				streamStarted = true
				streamGen = AlsaGeneration()
				firstAudioAt = time.Now()
				SetPlaying(true)
				ClearAwaitPostCaptureStream()
				releaseListenUI("stream_armed")
				log.Printf("[Xiaozhi][TTS] playing (prime=%dB) +%v",
					primeBytes, firstAudioAt.Sub(ttsPhaseStart).Round(time.Millisecond))
			}

			if streamStarted {
				if pcmBytesStreamed > ttsSoftCapPCMBytes {
					log.Printf("[Xiaozhi][TTS] soft-cap ~%ds PCM — aborting long stream for stability",
						ttsSoftCapPCMBytes/32000)
					abortServerTTS("soft_cap")
					_ = StreamEndOwned(streamGen)
					ttsStopped = true
					continue
				}
				fsz, err := StreamAppend(pcm16k)
				if err != nil {
					if err == ErrPCMHardCap {
						log.Println("[Xiaozhi][TTS] PCM cap — aborting server TTS for RAM")
						abortServerTTS("pcm_cap")
						_ = StreamEndOwned(streamGen)
						ttsStopped = true
						continue
					}
					// ALSA died mid-turn (e.g. race with camera soft-end) — one re-arm retry.
					if UseAlsaPlayback() && !AlsaActive() && !streamEnded {
						log.Println("[Xiaozhi][TTS] ALSA dead on append — re-arm and retry")
						streamStarted = false
						streamEnded = false
						headPadDone = false
						primeBytes, aerr := ArmStreamWithSilencePrime()
						if aerr != nil {
							log.Println("[Xiaozhi][TTS] re-arm failed:", aerr)
							_ = StreamEndOwned(streamGen)
							SetPlaying(false)
							doStream = false
							ttsStopped = true
							continue
						}
						pcmBytesStreamed = primeBytes
						streamStarted = true
						streamGen = AlsaGeneration()
						firstAudioAt = time.Now()
						SetPlaying(true)
						if _, err2 := StreamAppend(pcm16k); err2 != nil {
							log.Println("[Xiaozhi][TTS] pcm append after re-arm:", err2)
							_ = StreamEndOwned(streamGen)
							SetPlaying(false)
							streamStarted = false
							doStream = false
							ttsStopped = true
							continue
						}
						pcmBytesStreamed += len(pcm16k)
						continue
					}
					log.Println("[Xiaozhi][TTS] pcm append:", err)
					_ = StreamEndOwned(streamGen)
					SetPlaying(false)
					streamStarted = false
					doStream = false
					ttsStopped = true
					log.Println("[Xiaozhi][TTS] stream aborted")
				} else {
					pcmBytesStreamed += len(pcm16k)
					_ = fsz
					_ = headPadDone
				}
				continue
			}

			allPCM = append(allPCM, pcm16k...)

		case <-client.GoodbyeCh():
			ttsStopped = true
			forceClose = true
			endConversation = true
			log.Println("[Xiaozhi] goodbye received — end conversation (no relisten)")
			endStreamFlush()

		case err := <-client.ErrCh():
			log.Println("[Xiaozhi] server error during TTS:", err)
			ttsStopped = true
			forceClose = true
			// Server drop alone is enough; EndConversation is set when SessionAlive
			// is false after FinishTurn closes the WSS — no STT keyword matching.
			endStreamFlush()

		case <-weatherEndTicker.C:
			if len(immediateHold) > 0 && doStream && !HoldImmediateConfirmation(detectText) {
				if SelfControlSpeechSuppressed() {
					immediateHold = nil
				} else if err := releaseImmediateHold(immediateHold, &streamStarted, &streamEnded, &streamGen, &pcmBytesStreamed, &firstAudioAt); err != nil {
					log.Println("[Xiaozhi] held confirmation playback:", err)
					immediateHold = nil
				} else {
					immediateHold = nil
				}
			}
			if takeSelfControlEndTurn() {
				if intent, params, ok := PeekMCPIntentQueued(); ok {
					pendingRobotIntent = intent
					pendingRobotParams = params
				}
				log.Println("[Xiaozhi] ending suppressed self-control turn so completion is not delayed")
				abortServerTTS("self_control_followup")
				ttsStopped = true
				endStreamFlush()
			}

		case <-idleTicker.C:
			// Sync tools/call that the MCP pump queued while we were streaming TTS.
			if intent, params, ok := PeekMCPIntentQueued(); ok {
				if pendingRobotIntent != intent {
					pendingRobotIntent = intent
					pendingRobotParams = params
					log.Println("[Xiaozhi] MCP action queued during TTS (let confirmation finish):", intent)
				}
			}
			// self.music.play blocks the server while it searches (up to ~10s);
			// don't count that as the server going silent.
			if MusicToolHoldsTurn(ttsIdleGap) {
				continue
			}
			if bluetoothToolHoldsTurn(lastTTSActivity, ttsIdleGap) {
				continue
			}
			if !ttsStarted {
				if time.Since(ttsPhaseStart) > ttsIdleGap {
					releaseListenUI("tts_timeout")
					return nil, fmt.Errorf("timeout waiting for TTS response (%v)", ttsIdleGap)
				}
				continue
			}
			// After tool reply: no analysis audio within ~12s → hard abort (LLM+TTS need a beat).
			if PostCaptureToolDone() && PostCaptureAwaitTimedOut(12*time.Second) && !streamStarted {
				rx, dropped := client.AudioRXStats()
				log.Printf("[Xiaozhi][TTS] post-camera await timeout — hard abort (rx=%d dropped=%d audioFrames=%d)",
					rx, dropped, audioFrames)
				abortServerTTS("post_camera_await_timeout")
				AbandonPostCaptureAwait("await_timeout_12s")
				ttsStopped = true
				endStreamFlush()
				continue
			}
			// Hold normal idle gap open only briefly while waiting for analysis Opus.
			if AwaitPostCaptureStream() {
				continue
			}
			// No audio yet: allow LLM thinking time up to absolute max (handled below).
			if lastAudioAt.IsZero() {
				continue
			}
			// After real Opus: short idle so a late TTSStop does not leave the
			// mic closed for seconds. Hold longer while an MCP tool may resume TTS,
			// or while the last sentence still looks mid-thought (trailing comma).
			idleLimit := ttsAfterAudioIdle
			if len(ttsSentences) > 0 && sentenceLooksIncomplete(ttsSentences[len(ttsSentences)-1]) {
				idleLimit = ttsIncompleteIdle
			}
			if _, _, ok := PeekMCPIntentQueued(); ok {
				idleLimit = 8 * time.Second
			}
			// Prefer lastTTSActivity so sentence_start / LLM chunks between Opus
			// bursts do not look like a dead stream.
			idleSince := lastAudioAt
			if !lastTTSActivity.IsZero() && lastTTSActivity.After(idleSince) {
				idleSince = lastTTSActivity
			}
			if time.Since(idleSince) > idleLimit {
				log.Printf("[Xiaozhi] TTS idle %v since last activity — ending stream (partial ok)", idleLimit)
				ClearAwaitPostCaptureStream()
				abortServerTTS("idle_timeout")
				ttsStopped = true
				endStreamFlush()
			}

		case <-ttsAbsoluteDeadline:
			if ttsStarted {
				log.Println("[Xiaozhi] TTS absolute deadline reached (partial result ok)")
				abortServerTTS("max_duration")
				ttsStopped = true
				endStreamFlush()
			} else {
				releaseListenUI("tts_absolute_timeout")
				return nil, fmt.Errorf("timeout waiting for TTS response (%v)", ttsAbsoluteMax)
			}

		case <-turnCtx.Done():
			if turnCtx.Err() == context.Canceled {
				return nil, ErrAborted
			}
			return nil, turnCtx.Err()
		}
	}

	if turnCtx.Err() == context.Canceled {
		return nil, ErrAborted
	}

	// A tool call may have held a short prefix. If that call was not an
	// action, play the prefix now. A matched action stays silent.
	if len(immediateHold) > 0 && doStream && !SelfControlSpeechSuppressed() {
		if intent, _, ok := PeekMCPIntentQueued(); ok && intent != "" && LoadConfig().SelfControlImmediate {
			log.Printf("[Xiaozhi] drop held confirmation — self-control %s", intent)
			immediateHold = nil
		} else if err := releaseImmediateHold(immediateHold, &streamStarted, &streamEnded, &streamGen, &pcmBytesStreamed, &firstAudioAt); err != nil {
			log.Println("[Xiaozhi] held confirmation playback:", err)
		}
	}

	releaseListenUI("turn_complete")

	finalText := responseText
	if finalText == "" && llmFullText.Len() > 0 {
		finalText = llmFullText.String()
	}
	if llmFullText.Len() > 0 {
		log.Printf("[Xiaozhi][LLM] full: %q", llmFullText.String())
	}
	ttsOut := finalText
	if len(ttsSentences) > 0 {
		ttsOut = strings.Join(ttsSentences, " ")
	}
	log.Printf("[Xiaozhi][Mic] turn done STT=%q", sttText)
	audioWasStreamed := doStream && (streamStarted || pcmBytesStreamed > 0)
	log.Printf("[Xiaozhi][TTS] turn done text=%q sentences=%d streamed=%v pcmBytes=%d",
		ttsOut, len(ttsSentences), audioWasStreamed, pcmBytesStreamed)
	if audioProbe.frames > 0 {
		audioProbe.logSummary("turn_done")
	}

	result := &TurnResult{
		STTText:           sttText,
		ResponseText:      finalText,
		RobotIntent:       pendingRobotIntent,
		RobotIntentParams: pendingRobotParams,
		StreamedAudio:     audioWasStreamed,
		PCMBytes:          pcmBytesStreamed,
		AudioStartedAt:    firstAudioAt,
		EndConversation:   endConversation,
	}
	if result.EndConversation {
		forceClose = true
		log.Println("[Xiaozhi] end conversation — WSS will close; no continuous relisten")
	}
	if partialTTSAbort {
		forceClose = true
		log.Println("[Xiaozhi] partial TTS abort — closing WSS so the next turn starts clean")
	}
	if !streamStarted && len(allPCM) > 0 {
		result.PCMChunks = ChunkPCM(allPCM)
	}
	if pendingRobotIntent != "" {
		log.Println("[Xiaozhi] turn complete with queued MCP intent:", pendingRobotIntent)
	}
	_ = ttsSentences
	_ = headPadDone
	return result, nil
}

// releaseImmediateHold plays audio that was held only while a tool call was
// still deciding. If the speaker is already open, append; otherwise arm it.
func releaseImmediateHold(pcm []byte, streamStarted, streamEnded *bool, streamGen *uint64, pcmBytes *int, firstAudioAt *time.Time) error {
	if len(pcm) == 0 {
		return nil
	}
	if *streamStarted {
		log.Printf("[Xiaozhi][TTS] releasing held audio (%d bytes) after tool call", len(pcm))
		return appendHeldPCM(pcm, pcmBytes)
	}
	return playHeldConfirmation(pcm, streamStarted, streamEnded, streamGen, pcmBytes, firstAudioAt)
}

func appendHeldPCM(pcm []byte, pcmBytes *int) error {
	const chunk = 3200
	sent := 0
	for i := 0; i < len(pcm); i += chunk {
		end := i + chunk
		if end > len(pcm) {
			end = len(pcm)
		}
		part := pcm[i:end]
		if _, err := StreamAppend(part); err != nil {
			return err
		}
		*pcmBytes += len(part)
		sent += len(part)
		if sent > alsaSmoothPrefillBytes {
			time.Sleep(time.Duration(len(part)/32) * time.Millisecond)
		}
	}
	return nil
}

// playHeldConfirmation speaks audio that immediate mode held until the turn
// proved it was not a self-control action. Feed near realtime: the TTS soft
// queue drops anything older than ~1.5s if the whole reply is dumped at once.
func playHeldConfirmation(pcm []byte, streamStarted, streamEnded *bool, streamGen *uint64, pcmBytes *int, firstAudioAt *time.Time) error {
	if len(pcm) == 0 {
		return nil
	}
	prime, err := ArmStreamWithSilencePrime()
	if err != nil {
		return err
	}
	*pcmBytes += prime
	*streamStarted = true
	*streamEnded = false
	*streamGen = AlsaGeneration()
	*firstAudioAt = time.Now()
	SetPlaying(true)
	log.Printf("[Xiaozhi][TTS] playing held reply (%d bytes) after tool call", len(pcm))
	const chunk = 3200
	sent := 0
	for i := 0; i < len(pcm); i += chunk {
		end := i + chunk
		if end > len(pcm) {
			end = len(pcm)
		}
		part := pcm[i:end]
		if _, err := StreamAppend(part); err != nil {
			return err
		}
		*pcmBytes += len(part)
		sent += len(part)
		if sent > alsaSmoothPrefillBytes {
			time.Sleep(time.Duration(len(part)/32) * time.Millisecond)
		}
	}
	return nil
}
