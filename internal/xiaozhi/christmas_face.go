package xiaozhi

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type christmasPoseFrame struct {
	Left  eyePoseSide `json:"left"`
	Right eyePoseSide `json:"right"`
	Color []int       `json:"color"`
}

type christmasClip struct {
	rgb  [][]byte
	pose []christmasPoseFrame
}

var (
	christmasCacheMu sync.Mutex
	christmasCache   *christmasClip
	christmasLoadMu  sync.Mutex
)

func christmasPackRoots() []string {
	return []string{
		"/anki/data/assets/cozmo_resources/cloudless/sfx/christmas",
		"/anki/data/assets/cozmo_resources/wireos-sfx/christmas",
		"/anki/data/assets/cozmo_resources/cloudless/wireos-sfx/christmas",
		"wireos-sfx/christmas",
		"docs/assets/christmas-song/code-eyes-preview",
	}
}

func findChristmasPackDir() string {
	for _, root := range christmasPackRoots() {
		fx := filepath.Join(root, "live_fx")
		if st, err := os.Stat(fx); err == nil && st.IsDir() {
			return root
		}
		if st, err := os.Stat(filepath.Join(root, "fx")); err == nil && st.IsDir() {
			return root
		}
	}
	return ""
}

func christmasFxDir(root string) string {
	live := filepath.Join(root, "live_fx")
	if st, err := os.Stat(live); err == nil && st.IsDir() {
		return live
	}
	return filepath.Join(root, "fx")
}

func loadChristmasClip() (christmasClip, error) {
	root := findChristmasPackDir()
	if root == "" {
		return christmasClip{}, fmt.Errorf("christmas FX pack missing")
	}
	dir := christmasFxDir(root)
	names, err := listPNGNames(dir)
	if err != nil {
		return christmasClip{}, err
	}
	out := christmasClip{rgb: make([][]byte, 0, len(names))}
	for _, n := range names {
		im, err := loadPNGRGB(filepath.Join(dir, n))
		if err != nil {
			return christmasClip{}, err
		}
		out.rgb = append(out.rgb, rgbToRGB565(im))
	}
	posePath := filepath.Join(root, "pose.json")
	b, err := os.ReadFile(posePath)
	if err != nil {
		return christmasClip{}, err
	}
	if err := json.Unmarshal(b, &out.pose); err != nil {
		return christmasClip{}, err
	}
	if len(out.pose) != len(out.rgb) {
		return christmasClip{}, fmt.Errorf("christmas pose frames %d != fx frames %d", len(out.pose), len(out.rgb))
	}
	return out, nil
}

// PreloadChristmasFx loads the 636-frame pack before a show starts.
func PreloadChristmasFx() {
	preloadChristmasFx()
}

func preloadChristmasFx() {
	christmasLoadMu.Lock()
	defer christmasLoadMu.Unlock()
	christmasCacheMu.Lock()
	ready := christmasCache != nil
	christmasCacheMu.Unlock()
	if ready {
		return
	}
	clip, err := loadChristmasClip()
	if err != nil {
		log.Println("[Christmas] preload FX:", err)
		return
	}
	christmasCacheMu.Lock()
	christmasCache = &clip
	christmasCacheMu.Unlock()
	log.Printf("[Christmas] preloaded %d FX frames", len(clip.rgb))
}

func christmasClipReady() bool {
	christmasCacheMu.Lock()
	defer christmasCacheMu.Unlock()
	return christmasCache != nil
}

// waitChristmasFxReady blocks until the FX cache is loaded or timeout.
func waitChristmasFxReady(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if christmasClipReady() {
			return true
		}
		preloadChristmasFx()
		if christmasClipReady() {
			return true
		}
		time.Sleep(40 * time.Millisecond)
	}
	return christmasClipReady()
}

func takeChristmasClip() (christmasClip, string, error) {
	if !waitChristmasFxReady(12 * time.Second) {
		clip, err := loadChristmasClip()
		return clip, "disk", err
	}
	christmasCacheMu.Lock()
	cached := christmasCache
	christmasCacheMu.Unlock()
	if cached != nil {
		return *cached, "cache", nil
	}
	clip, err := loadChristmasClip()
	return clip, "disk", err
}

func christmasColorNear(a, b []int) bool {
	if len(a) < 3 || len(b) < 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		d := a[i] - b[i]
		if d < 0 {
			d = -d
		}
		if d > 8 {
			return false
		}
	}
	return true
}

func writeChristmasPose(fr christmasPoseFrame, keepSystemColor bool) error {
	vis := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	// Negative RGB tells vic-anim to keep the hue already set on the robot.
	r, g, b := -1, -1, -1
	if !keepSystemColor {
		r, g, b = 0, 251, 254
		if len(fr.Color) >= 3 {
			r, g, b = fr.Color[0], fr.Color[1], fr.Color[2]
		}
	}
	line := fmt.Sprintf("%.3f %.3f %.3f %d %.3f %.3f %.3f %d %d %d %d\n",
		fr.Left.Ox, fr.Left.Oy, fr.Left.Squash, vis(fr.Left.Visible),
		fr.Right.Ox, fr.Right.Oy, fr.Right.Squash, vis(fr.Right.Visible),
		r, g, b)
	tmp := faceFxPosePath + ".tmp"
	if err := os.WriteFile(tmp, []byte(line), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, faceFxPosePath)
}

func playChristmasFace() {
	dodgeGunMu.Lock()
	faceFn := dodgeGunFaceFn
	dodgeGunMu.Unlock()
	defer func() {
		_ = os.Remove(faceFxOverlayPath)
		_ = os.Remove(faceFxPosePath)
	}()
	if faceFn == nil {
		log.Println("[Christmas] DisplayFace not registered — skip live eye FX")
		return
	}

	clip, src, err := takeChristmasClip()
	if err != nil {
		log.Println("[Christmas] live FX pack:", err)
		return
	}
	log.Printf("[Christmas] playing live ProceduralFace + FX (%d frames @ 15fps, %s)",
		len(clip.rgb), src)

	if err := os.MkdirAll("/run/vic-cloud", 0775); err != nil {
		log.Println("[Christmas] overlay dir:", err)
		return
	}
	openingColor := []int(nil)
	openingSystemColor := true
	if len(clip.pose) > 0 {
		openingColor = clip.pose[0].Color
		if err := writeChristmasPose(clip.pose[0], true); err != nil {
			log.Println("[Christmas] pose:", err)
			return
		}
	}
	if err := os.WriteFile(faceFxOverlayPath, []byte("1\n"), 0644); err != nil {
		log.Println("[Christmas] overlay flag:", err)
		_ = os.Remove(faceFxPosePath)
		return
	}

	clipStart := time.Now()
	for i, rgb := range clip.rgb {
		if !christmasShowArmed.Load() {
			log.Println("[Christmas] overlay aborted")
			return
		}
		if i < len(clip.pose) {
			// The clip opens on cyan for about 5 seconds. Keep the robot's
			// current eye color until that opening color actually changes.
			if openingSystemColor && !christmasColorNear(clip.pose[i].Color, openingColor) {
				openingSystemColor = false
			}
			if err := writeChristmasPose(clip.pose[i], openingSystemColor); err != nil {
				log.Println("[Christmas] pose:", err)
				return
			}
		}
		dur := uint32(67)
		if i == len(clip.rgb)-1 {
			dur = 120
		}
		if err := faceFn(rgb, dur); err != nil {
			log.Println("[Christmas] face frame:", err)
			return
		}
		next := clipStart.Add(time.Duration(i+1) * time.Second / 15)
		if remain := time.Until(next); remain > 0 {
			time.Sleep(remain)
		}
	}
}
