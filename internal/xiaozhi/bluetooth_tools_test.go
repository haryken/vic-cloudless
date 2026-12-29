package xiaozhi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	btA = "a4:c1:39:c4:5d:24"
	btB = "11:22:33:44:55:66"
	btC = "22:33:44:55:66:77"
)

func TestBluetoothResolve(t *testing.T) {
	st := btState{
		Selected: btA,
		Speakers: []btSpeaker{
			{Addr: btA, Name: "soundcore R50i NC", Alias: "Tai nghe của Linh"},
			{Addr: btB, Name: "JBL Flip 5", Alias: "Loa phòng khách"},
		},
		Found: []btFound{{Addr: btC, Name: "Sony WH-1000"}},
	}
	cases := []struct {
		want, addr, problem string
	}{
		{"tai nghe cua linh", btA, ""},
		{"TAI NGHE CỦA LINH", btA, ""},
		{"soundcore r50i", btA, ""},
		{"phòng khách", btB, ""},
		{"", btA, ""},
		{"bluetooth", btA, ""},
		{"sony wh 1000", btC, ""},
		{"sony", "", "not_found"},
		{"marshall", "", "not_found"},
	}
	for _, c := range cases {
		got, problem, _ := btResolve(st, c.want)
		if got.addr != c.addr || problem != c.problem {
			t.Errorf("%q → addr=%q problem=%q", c.want, got.addr, problem)
		}
	}

	twins := btState{Speakers: []btSpeaker{{Addr: btA, Name: "Loa trái"}, {Addr: btB, Name: "Loa phải"}}}
	if _, problem, _ := btResolve(twins, "loa"); problem != "ambiguous" {
		t.Errorf("twins problem = %q", problem)
	}
	if _, problem, _ := btResolve(btState{}, ""); problem != "no_saved_speakers" {
		t.Errorf("empty problem = %q", problem)
	}
}

type fakeBT struct {
	mu      sync.Mutex
	st      btState
	calls   []string
	refuse  bool
	scanFor int
}

func (f *fakeBT) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	action := strings.TrimPrefix(r.URL.Path, "/api/mods/Bluetooth/")
	if action != "status" {
		f.calls = append(f.calls, action)
	}
	switch action {
	case "status":
		if f.st.Scanning {
			f.scanFor--
			if f.scanFor <= 0 {
				f.st.Scanning = false
				f.st.Found = []btFound{{Addr: btC, Name: "Sony WH-1000", COD: 0x240404}, {Addr: btA, Name: "soundcore R50i NC"}, {Addr: btB}}
			}
		}
	case "scan":
		f.st.Scanning, f.scanFor = true, 3
	case "connect":
		addr := r.FormValue("addr")
		if _, ok := f.st.saved(addr); !ok {
			f.st.Speakers = append(f.st.Speakers, btSpeaker{Addr: addr, Name: "Sony WH-1000"})
		}
		f.st.Selected = addr
		if !f.refuse {
			f.st.Connected, f.st.Address = true, addr
		}
	case "disconnect":
		f.st.Connected, f.st.Address = false, ""
	case "forget":
		kept := f.st.Speakers[:0]
		for _, s := range f.st.Speakers {
			if s.Addr != r.FormValue("addr") {
				kept = append(kept, s)
			}
		}
		f.st.Speakers = kept
	}
	_ = json.NewEncoder(w).Encode(f.st)
}

func withFakeBT(t *testing.T) *fakeBT {
	f := &fakeBT{st: btState{Daemon: true, Selected: btA,
		Speakers: []btSpeaker{{Addr: btA, Name: "soundcore R50i NC", Alias: "Tai nghe Linh"}}}}
	srv := httptest.NewServer(f)
	oldBase, oldPoll, oldScan, oldConn, oldDisc := btWiredBase, btPollEvery, btScanWait, btConnectWait, btDisconnectWait
	btWiredBase, btPollEvery = srv.URL, time.Millisecond
	btScanWait, btConnectWait, btDisconnectWait = time.Second, 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		srv.Close()
		btWiredBase, btPollEvery, btScanWait, btConnectWait, btDisconnectWait = oldBase, oldPoll, oldScan, oldConn, oldDisc
		btToolDoneAt.Store(0)
	})
	return f
}

func runBT(t *testing.T, tool string, args map[string]interface{}) map[string]interface{} {
	t.Helper()
	out := ExecuteTool(tool, args)
	if out.Intent != "" {
		t.Fatalf("%s queued intent %s", tool, out.Intent)
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(out.Text), &m); err != nil {
		t.Fatalf("%s: %v %q", tool, err, out.Text)
	}
	return m
}

func TestBluetoothToolsFlow(t *testing.T) {
	f := withFakeBT(t)

	scan := runBT(t, btScanTool, nil)
	devices, _ := scan["devices"].([]interface{})
	if len(devices) != 2 || devices[0].(map[string]interface{})["name"] != "Tai nghe Linh" {
		t.Fatalf("scan = %v", scan)
	}

	if got := runBT(t, btConnectTool, map[string]interface{}{"name": "tai nghe linh"}); got["status"] != "connected" || got["speaker"] != "Tai nghe Linh" {
		t.Fatalf("connect = %v", got)
	}
	if got := runBT(t, btStatusTool, nil); got["connected_speaker"] != "Tai nghe Linh" {
		t.Fatalf("status = %v", got)
	}
	if got := runBT(t, btDisconnectTool, nil); got["status"] != "disconnected" {
		t.Fatalf("disconnect = %v", got)
	}

	f.mu.Lock()
	f.refuse, f.calls = true, nil
	f.mu.Unlock()
	if got := runBT(t, btConnectTool, map[string]interface{}{"name": "Sony WH-1000"}); got["status"] != "failed" {
		t.Fatalf("failed connect = %v", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.calls, ",") != "connect,disconnect,forget" || len(f.st.Speakers) != 1 {
		t.Fatalf("calls=%v speakers=%v", f.calls, f.st.Speakers)
	}
}

func TestBluetoothToolsListed(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range ToolDefs(Config{}) {
		seen[d["name"].(string)] = true
	}
	for _, n := range []string{btScanTool, btStatusTool, btConnectTool, btDisconnectTool} {
		if !seen[n] {
			t.Errorf("%s missing from ToolDefs", n)
		}
	}
}
