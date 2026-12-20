package xiaozhi

import "sync"

var (
	micStopMu sync.Mutex
	micStopFn func()
)

// SetMicStopFn registers the vic-cloud → anim stopSignal writer.
func SetMicStopFn(fn func()) {
	micStopMu.Lock()
	micStopFn = fn
	micStopMu.Unlock()
}

// StopEngineMic ends the current anim mic stream (backpack listen UI off).
func StopEngineMic() {
	micStopMu.Lock()
	fn := micStopFn
	micStopMu.Unlock()
	if fn != nil {
		fn()
	}
}
