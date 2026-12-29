package xiaozhi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

const (
	btScanTool       = "self.bluetooth.scan"
	btStatusTool     = "self.bluetooth.status"
	btConnectTool    = "self.bluetooth.connect"
	btDisconnectTool = "self.bluetooth.disconnect"

	btMaxListed = 10
)

var (
	btWiredBase      = "http://127.0.0.1:8080"
	btPollEvery      = 500 * time.Millisecond
	btScanWait       = 14 * time.Second
	btConnectWait    = 15 * time.Second
	btDisconnectWait = 4 * time.Second
	btToolMu         sync.Mutex
	btToolInFlight   atomic.Bool
	btToolDoneAt     atomic.Int64
)

// bluetoothToolHoldsTurn keeps the TTS wait open while a Bluetooth tool runs
// and afterwards until the server's reply starts arriving.
func bluetoothToolHoldsTurn(lastActivity time.Time, grace time.Duration) bool {
	if btToolInFlight.Load() {
		return true
	}
	done := btToolDoneAt.Load()
	if done == 0 {
		return false
	}
	at := time.Unix(0, done)
	return !lastActivity.After(at) && time.Since(at) < grace
}

type btSpeaker struct {
	Addr  string `json:"addr"`
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
}

type btFound struct {
	Addr      string `json:"addr"`
	Name      string `json:"name"`
	RSSI      int    `json:"rssi"`
	COD       int    `json:"cod"`
	Bonded    bool   `json:"bonded"`
	Connected bool   `json:"connected"`
}

type btState struct {
	Daemon      bool        `json:"daemon"`
	Scanning    bool        `json:"scanning"`
	Bonding     bool        `json:"bonding"`
	Connected   bool        `json:"connected"`
	Address     string      `json:"address"`
	Name        string      `json:"name"`
	Error       string      `json:"error"`
	Autoconnect bool        `json:"autoconnect"`
	Selected    string      `json:"selected"`
	Speakers    []btSpeaker `json:"speakers"`
	Found       []btFound   `json:"found"`
}

func bluetoothToolDefs() []map[string]interface{} {
	return []map[string]interface{}{
		toolDef(btScanTool,
			"Scan for nearby Bluetooth speakers and headphones (takes about 12 seconds) and return the list. "+
				"Call for: quét bluetooth, tìm loa bluetooth, tìm tai nghe, scan bluetooth, find bluetooth devices. "+
				"Read the device names back to the user and ask which one to connect. Never connect on your own after a scan.",
			nil, nil),
		toolDef(btStatusTool,
			"Get the Bluetooth speaker status: which speaker is connected and the saved speakers with their names. "+
				"Call for: đang kết nối loa nào, có những loa nào đã lưu, trạng thái bluetooth, bluetooth status, list saved speakers.",
			nil, nil),
		toolDef(btConnectTool,
			"Connect a Bluetooth speaker or headphones by name. "+
				"Call for: kết nối loa …, nối tai nghe …, kết nối bluetooth, connect to speaker …, pair with …. "+
				"Pass the name the user said. Leave name empty to reconnect the last selected saved speaker. "+
				"A new device from a scan is only connected when the user names that exact device.",
			map[string]interface{}{
				"name": map[string]interface{}{
					"type":        "string",
					"description": "Speaker name as the user said it, or a name from self.bluetooth.scan / self.bluetooth.status.",
				},
			}, nil),
		toolDef(btDisconnectTool,
			"Disconnect the Bluetooth speaker so sound returns to the robot's own speaker. "+
				"Call for: ngắt kết nối loa, tắt bluetooth, ngắt tai nghe, disconnect bluetooth, disconnect speaker.",
			nil, nil),
	}
}

func isBluetoothTool(name string) bool {
	switch name {
	case btScanTool, btStatusTool, btConnectTool, btDisconnectTool:
		return true
	}
	return false
}

func handleBluetoothTool(name string, args map[string]interface{}) (string, bool) {
	if !btToolMu.TryLock() {
		return btReply(map[string]interface{}{"status": "busy", "message": "Another Bluetooth request is still running."}), true
	}
	defer btToolMu.Unlock()
	btToolInFlight.Store(true)
	defer func() {
		btToolDoneAt.Store(time.Now().UnixNano())
		btToolInFlight.Store(false)
	}()

	var (
		out   map[string]interface{}
		isErr bool
	)
	switch name {
	case btScanTool:
		out, isErr = btScan()
	case btStatusTool:
		out, isErr = btStatus()
	case btConnectTool:
		want, _ := args["name"].(string)
		out, isErr = btConnect(strings.TrimSpace(want))
	case btDisconnectTool:
		out, isErr = btDisconnect()
	}
	log.Printf("[Xiaozhi] MCP %s → %v", name, out["status"])
	return btReply(out), isErr
}

func btReply(v map[string]interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"status":"error"}`
	}
	return string(b)
}

func btFail(status, msg string) (map[string]interface{}, bool) {
	return map[string]interface{}{"status": status, "message": msg}, true
}

func btCall(action string, query url.Values) (btState, error) {
	method := http.MethodPost
	if action == "status" {
		method = http.MethodGet
	}
	u := btWiredBase + "/api/mods/Bluetooth/" + action
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		return btState{}, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return btState{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return btState{}, err
	}
	if resp.StatusCode >= 300 {
		return btState{}, fmt.Errorf("%s", strings.TrimSpace(string(body)))
	}
	var st btState
	if err := json.Unmarshal(body, &st); err != nil {
		return btState{}, err
	}
	return st, nil
}

// btCommand sends a command and re-reads status, because the immediate reply
// can still carry the state from before the daemon handled it.
func btCommand(action string, query url.Values) (btState, error) {
	st, err := btCall(action, query)
	if err != nil {
		return st, err
	}
	time.Sleep(btPollEvery)
	if next, err := btCall("status", nil); err == nil {
		return next, nil
	}
	return st, nil
}

func btLoad() (btState, map[string]interface{}) {
	st, err := btCall("status", nil)
	if err != nil || !st.Daemon {
		out, _ := btFail("unavailable", "Bluetooth is not available on the robot right now.")
		return st, out
	}
	return st, nil
}

func btAddrKey(a string) string { return strings.ToLower(strings.TrimSpace(a)) }

func (s btSpeaker) label() string {
	if s.Alias != "" {
		return s.Alias
	}
	if s.Name != "" {
		return s.Name
	}
	return s.Addr
}

func (st btState) saved(addr string) (btSpeaker, bool) {
	addr = btAddrKey(addr)
	for _, s := range st.Speakers {
		if btAddrKey(s.Addr) == addr {
			return s, true
		}
	}
	return btSpeaker{}, false
}

func (st btState) labelFor(addr, fallback string) string {
	if s, ok := st.saved(addr); ok {
		return s.label()
	}
	if fallback != "" {
		return fallback
	}
	return addr
}

func (st btState) savedNames() []string {
	names := make([]string, 0, len(st.Speakers))
	for _, s := range st.Speakers {
		names = append(names, s.label())
	}
	return names
}

func (st btState) connectedTo(addr string) bool {
	return st.Connected && btAddrKey(st.Address) == btAddrKey(addr)
}

func btStatus() (map[string]interface{}, bool) {
	st, fail := btLoad()
	if fail != nil {
		return fail, true
	}
	out := map[string]interface{}{
		"status":         "ok",
		"connected":      st.Connected,
		"saved_speakers": st.savedNames(),
		"autoconnect":    st.Autoconnect,
	}
	if st.Connected {
		out["connected_speaker"] = st.labelFor(st.Address, st.Name)
	}
	if s, ok := st.saved(st.Selected); ok {
		out["selected_speaker"] = s.label()
	}
	return out, false
}

func btScan() (map[string]interface{}, bool) {
	st, fail := btLoad()
	if fail != nil {
		return fail, true
	}
	if !st.Scanning {
		var err error
		if st, err = btCommand("scan", nil); err != nil {
			return btFail("error", "Could not start the Bluetooth scan.")
		}
	}
	deadline := time.Now().Add(btScanWait)
	for st.Scanning && time.Now().Before(deadline) {
		time.Sleep(btPollEvery)
		next, err := btCall("status", nil)
		if err != nil {
			continue
		}
		st = next
	}
	if st.Error != "" && len(st.Found) == 0 {
		return btFail("error", "Bluetooth scan failed: "+st.Error)
	}

	found := make([]btFound, 0, len(st.Found))
	for _, d := range st.Found {
		if _, ok := st.saved(d.Addr); ok || strings.TrimSpace(d.Name) != "" {
			found = append(found, d)
		}
	}
	rank := func(d btFound) int {
		if _, ok := st.saved(d.Addr); ok {
			return 0
		}
		if d.COD&0x1F00 == 0x0400 {
			return 1
		}
		return 2
	}
	sort.SliceStable(found, func(i, j int) bool {
		ri, rj := rank(found[i]), rank(found[j])
		if ri != rj {
			return ri < rj
		}
		return found[i].RSSI > found[j].RSSI
	})

	devices := make([]map[string]interface{}, 0, btMaxListed)
	for i, d := range found {
		if i == btMaxListed {
			break
		}
		_, saved := st.saved(d.Addr)
		devices = append(devices, map[string]interface{}{
			"name":      st.labelFor(d.Addr, d.Name),
			"saved":     saved,
			"connected": st.connectedTo(d.Addr),
		})
	}
	out := map[string]interface{}{"status": "ok", "count": len(found), "devices": devices}
	if len(devices) == 0 {
		out["message"] = "No Bluetooth speakers found. Ask the user to turn the speaker on and put it in pairing mode."
	}
	return out, false
}

func btFold(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, strings.ToLower(s))
	if err != nil {
		out = strings.ToLower(s)
	}
	out = strings.ReplaceAll(out, "đ", "d")
	out = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, out)
	return strings.Join(strings.Fields(out), " ")
}

func btCompact(s string) string { return strings.ReplaceAll(btFold(s), " ", "") }

// btScore rates how well a spoken name matches a device name. 0 is no match.
func btScore(want, have string) int {
	w, h := btFold(want), btFold(have)
	if w == "" || h == "" {
		return 0
	}
	wc, hc := btCompact(want), btCompact(have)
	if wc == hc {
		return 100
	}
	if len(wc) >= 3 && len(hc) >= 3 && (strings.Contains(hc, wc) || strings.Contains(wc, hc)) {
		return 80
	}
	haveWords := map[string]bool{}
	for _, word := range strings.Fields(h) {
		haveWords[word] = true
	}
	words := strings.Fields(w)
	hits := 0
	for _, word := range words {
		if haveWords[word] {
			hits++
		}
	}
	if hits > 0 && hits*2 > len(words) {
		return 40 + 30*hits/len(words)
	}
	return 0
}

type btTarget struct {
	addr  string
	label string
	isNew bool
}

// btResolve picks the speaker the user named. Saved speakers allow loose
// matching; devices that were only seen in a scan need the exact name.
func btResolve(st btState, want string) (btTarget, string, []string) {
	switch btFold(want) {
	case "bluetooth", "loa bluetooth", "tai nghe bluetooth", "bluetooth speaker", "bluetooth headphones":
		if len(st.Speakers) > 0 && !btHasExact(st, want) {
			want = ""
		}
	}
	if btFold(want) == "" {
		if s, ok := st.saved(st.Selected); ok {
			return btTarget{addr: s.Addr, label: s.label()}, "", nil
		}
		if len(st.Speakers) == 1 {
			s := st.Speakers[0]
			return btTarget{addr: s.Addr, label: s.label()}, "", nil
		}
		if len(st.Speakers) == 0 {
			return btTarget{}, "no_saved_speakers", nil
		}
		return btTarget{}, "need_name", st.savedNames()
	}

	best := 0
	var picks []btSpeaker
	for _, s := range st.Speakers {
		score := btScore(want, s.Name)
		if a := btScore(want, s.Alias); a > score {
			score = a
		}
		switch {
		case score > best:
			best, picks = score, []btSpeaker{s}
		case score > 0 && score == best:
			picks = append(picks, s)
		}
	}

	var fresh []btFound
	key := btCompact(want)
	for _, d := range st.Found {
		if _, ok := st.saved(d.Addr); ok || strings.TrimSpace(d.Name) == "" {
			continue
		}
		if btCompact(d.Name) == key {
			fresh = append(fresh, d)
		}
	}

	if best < 100 && len(fresh) > 0 {
		if len(fresh) > 1 {
			return btTarget{}, "ambiguous", []string{fresh[0].Name}
		}
		return btTarget{addr: fresh[0].Addr, label: fresh[0].Name, isNew: true}, "", nil
	}
	switch len(picks) {
	case 0:
		return btTarget{}, "not_found", st.savedNames()
	case 1:
		return btTarget{addr: picks[0].Addr, label: picks[0].label()}, "", nil
	default:
		names := make([]string, 0, len(picks))
		for _, s := range picks {
			names = append(names, s.label())
		}
		return btTarget{}, "ambiguous", names
	}
}

func btHasExact(st btState, want string) bool {
	key := btCompact(want)
	for _, s := range st.Speakers {
		if btCompact(s.Alias) == key || btCompact(s.Name) == key {
			return true
		}
	}
	for _, d := range st.Found {
		if btCompact(d.Name) == key {
			return true
		}
	}
	return false
}

func btConnect(want string) (map[string]interface{}, bool) {
	st, fail := btLoad()
	if fail != nil {
		return fail, true
	}
	target, problem, choices := btResolve(st, want)
	if problem != "" {
		msgs := map[string]string{
			"no_saved_speakers": "No Bluetooth speaker is saved yet. Offer to scan for speakers.",
			"need_name":         "Ask the user which saved speaker to connect.",
			"not_found":         "No saved speaker or scanned device has that name. Offer the saved speakers or a new scan.",
			"ambiguous":         "More than one device matches that name. Ask the user which one.",
		}
		out := map[string]interface{}{"status": problem, "message": msgs[problem]}
		if len(choices) > 0 {
			out["choices"] = choices
		}
		return out, false
	}
	if st.connectedTo(target.addr) {
		return map[string]interface{}{"status": "already_connected", "speaker": target.label}, false
	}

	next, err := btCommand("connect", url.Values{"addr": {target.addr}})
	if err != nil {
		if strings.Contains(err.Error(), "toi da 5 loa") {
			return btFail("full", "Five speakers are already saved. Ask the user to forget one in the web settings first.")
		}
		return btFail("error", "Could not start connecting to "+target.label+".")
	}
	st = next
	deadline := time.Now().Add(btConnectWait)
	for !st.connectedTo(target.addr) && st.Error == "" && time.Now().Before(deadline) {
		time.Sleep(btPollEvery)
		if next, err := btCall("status", nil); err == nil {
			st = next
		}
	}
	if st.connectedTo(target.addr) {
		return map[string]interface{}{
			"status":  "connected",
			"speaker": st.labelFor(target.addr, target.label),
			"message": "Sound now plays on this Bluetooth speaker.",
		}, false
	}
	if st.Error == "" {
		// Stop the attempt so the speaker does not connect after the user was told it failed.
		_, _ = btCall("disconnect", nil)
	}
	if target.isNew {
		_, _ = btCall("forget", url.Values{"addr": {target.addr}})
	}
	return map[string]interface{}{
		"status":  "failed",
		"speaker": target.label,
		"message": "Could not connect. The speaker may be off, out of range, connected to another device, or not in pairing mode.",
	}, false
}

func btDisconnect() (map[string]interface{}, bool) {
	st, fail := btLoad()
	if fail != nil {
		return fail, true
	}
	if !st.Connected && !st.Bonding {
		return map[string]interface{}{"status": "not_connected", "message": "No Bluetooth speaker is connected."}, false
	}
	label := st.labelFor(st.Address, st.Name)
	next, err := btCommand("disconnect", nil)
	if err != nil {
		return btFail("error", "Could not disconnect the Bluetooth speaker.")
	}
	st = next
	deadline := time.Now().Add(btDisconnectWait)
	for st.Connected && time.Now().Before(deadline) {
		time.Sleep(btPollEvery)
		if next, err := btCall("status", nil); err == nil {
			st = next
		}
	}
	if st.Connected {
		return btFail("error", "The Bluetooth speaker is still connected.")
	}
	return map[string]interface{}{
		"status":  "disconnected",
		"speaker": label,
		"message": "Sound now plays on the robot's own speaker.",
	}, false
}
