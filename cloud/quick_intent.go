package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/voice"
	"github.com/digital-dream-labs/vector-cloud/internal/xiaozhi"
)

// quickIntentSock is a local socket for the :8080 quick-action buttons.
// wired is the only client. The socket is not exposed on the network.
const quickIntentSock = "/run/vic-cloud/quick-intent.sock"

type quickIntentRequest struct {
	ID string `json:"id"`
}

type quickIntentResponse struct {
	OK     bool   `json:"ok"`
	ID     string `json:"id,omitempty"`
	Intent string `json:"intent,omitempty"`
	Error  string `json:"error,omitempty"`
}

var quickIntentMu sync.Mutex

func startQuickIntentServer(process *voice.Process) {
	go func() {
		_ = os.Remove(quickIntentSock)
		ln, err := net.Listen("unix", quickIntentSock)
		if err != nil {
			log.Println("[QuickAction] listen failed:", err)
			return
		}
		if err := os.Chmod(quickIntentSock, 0666); err != nil {
			log.Println("[QuickAction] chmod:", err)
		}
		log.Println("[QuickAction] listening on", quickIntentSock)
		for {
			conn, err := ln.Accept()
			if err != nil {
				log.Println("[QuickAction] accept:", err)
				return
			}
			go handleQuickIntent(conn, process)
		}
	}()
}

func handleQuickIntent(conn net.Conn, process *voice.Process) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	body, err := io.ReadAll(io.LimitReader(conn, 512))
	if err != nil {
		writeQuickIntent(conn, quickIntentResponse{Error: "read failed"})
		return
	}
	var req quickIntentRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeQuickIntent(conn, quickIntentResponse{Error: "bad request"})
		return
	}
	action, ok := xiaozhi.LookupQuickAction(req.ID)
	if !ok || action.Intent == "" || len(action.Intent) > 255 {
		writeQuickIntent(conn, quickIntentResponse{Error: "unknown action"})
		return
	}
	params := xiaozhi.EncodeIntentParamsJSON(action.Params)
	quickIntentMu.Lock()
	xiaozhi.MaybePlayHandsUpSFX(action.Intent)
	xiaozhi.MaybePlayLionDanceSFX(action.Intent)
	xiaozhi.MaybePlayChristmasSFX(action.Intent)
	process.DeliverIntent(action.Intent, params)
	quickIntentMu.Unlock()
	log.Println("[QuickAction]", strings.TrimSpace(action.ID), "->", action.Intent)
	writeQuickIntent(conn, quickIntentResponse{OK: true, ID: action.ID, Intent: action.Intent})
}

func writeQuickIntent(conn net.Conn, resp quickIntentResponse) {
	_ = json.NewEncoder(conn).Encode(resp)
}
