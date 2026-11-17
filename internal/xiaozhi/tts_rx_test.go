package xiaozhi

import "testing"

func TestResolveChatTTSRX(t *testing.T) {
	cases := []struct {
		mode string
		gain int
		want int
	}{
		{"fixed84", 100, 84},
		{"fixed", 0, 84},
		{"custom", 100, 100},
		{"custom", 0, 0},
		{"custom", 124, 124},
		{"custom", 200, 124},
		{"", 90, 90}, // empty → custom default mode
		{"new", 50, 50},
	}
	for _, c := range cases {
		if got := resolveChatTTSRX(c.mode, c.gain); got != c.want {
			t.Fatalf("resolveChatTTSRX(%q,%d)=%d want %d", c.mode, c.gain, got, c.want)
		}
	}
}

func TestSetChatTTSRX(t *testing.T) {
	SetChatTTSRX(TTSRXModeFixed84, 10)
	if ChatTTSRX() != 84 {
		t.Fatalf("fixed84 → %d", ChatTTSRX())
	}
	SetChatTTSRX(TTSRXModeCustom, 110)
	if ChatTTSRX() != 110 {
		t.Fatalf("custom 110 → %d", ChatTTSRX())
	}
}
