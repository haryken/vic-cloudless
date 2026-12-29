package xiaozhi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
)

// Headset microphone. ankibluetoothd owns the HFP/SCO link; vic-cloud records
// the SCO audio because only it may open the ALSA devices.
const (
	btMicStorePath = "/data/data/com.anki.victor/persistent/wireos/bluetooth_speakers.json"
	btMicReadyPath = "/tmp/wire-bt-mic-ready"
	btMicSockPath  = "/tmp/wire-bt-mic.sock"
	btMicRoutePath = "/tmp/wire-bt-route"

	btMicCapture = "/anki/bin/bt-mic-cap"

	btMicOpenTimeout = 5 * time.Second
	btMicFirstAudio  = 1500 * time.Millisecond
	btMicCloseWait   = 2 * time.Second
	btMicChunk       = 1920 // 60 ms at 16 kHz
)

var (
	btMicMu      sync.Mutex
	btMicCurrent *btMic
)

type btMic struct {
	ready  chan struct{} // closed once opening finished either way
	chunks chan []byte   // 16 kHz mono s16le; closed when capture ends
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
	ok     bool
	taken  bool
}

func btMicFlag(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

func btMicEnabled() bool {
	if !btMicFlag(btMicRoutePath) || !btMicFlag(btMicReadyPath) {
		return false
	}
	b, err := os.ReadFile(btMicStorePath)
	if err != nil {
		return false
	}
	var store struct {
		Mic bool `json:"mic"`
	}
	return json.Unmarshal(b, &store) == nil && store.Mic
}

// beginBTMic starts opening the headset microphone for a new listen. It
// returns nil when the robot microphone should be used as before.
func beginBTMic() *btMic {
	btMicMu.Lock()
	prev := btMicCurrent
	btMicCurrent = nil
	btMicMu.Unlock()
	if prev != nil {
		prev.close()
	}
	if !btMicEnabled() {
		return nil
	}
	m := &btMic{
		ready:  make(chan struct{}),
		chunks: make(chan []byte, 32),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	btMicMu.Lock()
	btMicCurrent = m
	btMicMu.Unlock()
	go m.run()
	return m
}

func takeBTMic() *btMic {
	btMicMu.Lock()
	defer btMicMu.Unlock()
	m := btMicCurrent
	if m == nil || m.taken {
		return nil
	}
	m.taken = true
	return m
}

func (m *btMic) close() {
	if m == nil {
		return
	}
	m.once.Do(func() { close(m.stop) })
	select {
	case <-m.done:
	case <-time.After(btMicCloseWait + time.Second):
	}
	btMicMu.Lock()
	if btMicCurrent == m {
		btMicCurrent = nil
	}
	btMicMu.Unlock()
}

func (m *btMic) stopped() bool {
	select {
	case <-m.stop:
		return true
	default:
		return false
	}
}

func (m *btMic) run() {
	defer close(m.done)
	opened := false
	ended := false
	end := func() {
		if ended {
			return
		}
		ended = true
		if !opened {
			close(m.ready)
		}
		close(m.chunks)
	}
	defer end()

	started := time.Now()
	conn, err := net.DialTimeout("unix", btMicSockPath, 500*time.Millisecond)
	if err != nil {
		log.Println("[BTMic] cannot reach Bluetooth daemon:", err)
		return
	}
	var linkDown chan struct{}
	defer func() {
		end()
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
			_ = conn.SetReadDeadline(time.Now().Add(btMicCloseWait))
			if linkDown != nil {
				<-linkDown
			} else {
				_, _ = io.Copy(io.Discard, conn)
			}
		}
		_ = conn.Close()
	}()

	rate, err := m.waitRate(conn)
	if err != nil {
		if !m.stopped() {
			log.Println("[BTMic] headset microphone unavailable:", err)
		}
		return
	}
	// The daemon closes the socket when the SCO link drops.
	_ = conn.SetReadDeadline(time.Time{})
	linkDown = make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(linkDown)
	}()

	cmd := exec.Command(btMicCapture, strconv.Itoa(rate))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		log.Println("[BTMic] capture:", err)
		return
	}
	exited := make(chan struct{})
	defer func() {
		end()
		close(exited)
		_ = cmd.Process.Signal(syscall.SIGTERM)
		kill := time.AfterFunc(500*time.Millisecond, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		kill.Stop()
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			log.Println("[BTMic] capture:", msg)
		}
	}()
	go func() {
		select {
		case <-exited:
			return
		case <-m.stop:
		case <-linkDown:
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(500 * time.Millisecond):
			_ = cmd.Process.Kill()
		}
	}()

	raw := make([]byte, btMicChunk)
	first := time.AfterFunc(btMicFirstAudio, func() { _ = cmd.Process.Kill() })
	_, err = io.ReadFull(out, raw)
	first.Stop()
	if err != nil {
		if !m.stopped() {
			log.Println("[BTMic] no audio from headset:", err)
		}
		return
	}
	m.ok = true
	opened = true
	close(m.ready)
	log.Printf("[BTMic] using headset microphone (%d Hz) after %v", rate, time.Since(started).Round(time.Millisecond))
	stall := time.AfterFunc(btMicFirstAudio, func() { _ = cmd.Process.Kill() })
	defer stall.Stop()
	for {
		select {
		case m.chunks <- append([]byte(nil), raw...):
		default:
		}
		stall.Reset(btMicFirstAudio)
		if _, err := io.ReadFull(out, raw); err != nil {
			return
		}
	}
}

func (m *btMic) waitRate(conn net.Conn) (int, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	_ = conn.SetReadDeadline(time.Now().Add(btMicOpenTimeout))
	go func() {
		line, err := bufio.NewReader(conn).ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case <-m.stop:
		_ = conn.SetReadDeadline(time.Now())
		<-ch
		return 0, context.Canceled
	case r := <-ch:
		if r.err != nil {
			return 0, r.err
		}
		rate, _ := strconv.Atoi(strings.TrimSpace(r.line))
		if rate != 8000 && rate != 16000 {
			return 0, fmt.Errorf("daemon answered %q", strings.TrimSpace(r.line))
		}
		return rate, nil
	}
}

// btMicStream swaps the robot microphone for the headset one during a capture.
// The robot stream still decides when the microphone closes. Call release
// when the capture ends.
func btMicStream(robot <-chan []byte) (stream <-chan []byte, release func()) {
	if robot == nil {
		return robot, func() {}
	}
	return takeBTMic().stream(robot)
}

func (m *btMic) stream(robot <-chan []byte) (stream <-chan []byte, release func()) {
	if m == nil || robot == nil {
		return robot, func() {}
	}
	out := make(chan []byte, 8)
	quit := make(chan struct{})
	go m.forward(robot, out, quit)
	return out, func() {
		close(quit)
		m.close()
	}
}

func (m *btMic) forward(robot <-chan []byte, out chan<- []byte, quit <-chan struct{}) {
	defer close(out)
	send := func(b []byte) bool {
		select {
		case out <- b:
			return true
		case <-quit:
			return false
		}
	}

	// Hold robot audio while the headset link opens.
	var held [][]byte
	robotOpen := true
wait:
	for {
		select {
		case <-quit:
			return
		case <-m.ready:
			break wait
		case b, ok := <-robot:
			if !ok {
				robotOpen = false
				break wait
			}
			held = append(held, append([]byte(nil), b...))
		}
	}

	useHeadset := false
	select {
	case <-m.ready:
		useHeadset = m.ok && robotOpen
	default:
	}
	if useHeadset {
		for useHeadset {
			select {
			case <-quit:
				return
			case _, ok := <-robot:
				if !ok {
					return
				}
			case b, ok := <-m.chunks:
				if !ok {
					log.Println("[BTMic] headset microphone stopped — back to robot microphone")
					useHeadset = false
					continue
				}
				if !send(b) {
					return
				}
			}
		}
	} else {
		for _, b := range held {
			if !send(b) {
				return
			}
		}
		if !robotOpen {
			return
		}
	}
	for {
		select {
		case <-quit:
			return
		case b, ok := <-robot:
			if !ok || !send(b) {
				return
			}
		}
	}
}
