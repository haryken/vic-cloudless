package xiaozhi

import (
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
)

var clockWatch atomic.Bool

func noteClockWatch(intent string) {
	clockWatch.Store(intent == "intent_clock_time")
}

func clockWatchActive() bool {
	return clockWatch.Load() || clockPendingArmed()
}

func clearClockWatch() {
	clockWatch.Store(false)
}

const clockSettingsPath = "/data/data/com.anki.victor/persistent/xiaozhi/clock.json"

type clockSettings struct {
	Enabled bool `json:"enabled"`
}

func loadClockSettings() clockSettings {
	var cfg clockSettings
	data, err := os.ReadFile(clockSettingsPath)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, &cfg)
	return cfg
}

func clockSelfControlEnabled() bool {
	return loadClockSettings().Enabled
}

func clockToolDef() map[string]interface{} {
	return toolDef("self.vector.what_time",
		"REQUIRED when the user asks the current time / mấy giờ / mấy giờ rồi / bây giờ là mấy giờ / what time is it / what's the time. "+
			"Vector shows the clock for the saved time zone and speaks the time with the system clock voice. "+
			"Do not answer the time yourself. Call this tool and let the clock action run.",
		nil, nil)
}

func handleClockTool() (text string, intent string, params map[string]string, isError bool) {
	if !clockSelfControlEnabled() {
		return `{"status":"off","next":"answer the current time in conversation"}`, "", nil, false
	}
	return `{"status":"ok","action":"what_time","intent":"intent_clock_time"}`, "intent_clock_time", nil, false
}

func clockPendingArmed() bool {
	data, err := os.ReadFile(AISelfControlPendingPath)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == "intent_clock_time"
}
