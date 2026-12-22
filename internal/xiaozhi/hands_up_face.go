package xiaozhi

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Live-eye OLED: ProceduralFace keeps Vector eye size and the current hue/sat.
// FX PNGs are a separate overlay (gun, bullet, rings, shatter). Black FX pixels
// are transparent. Do not DisplayFace a full-face PNG that has eyes baked in.

const (
	faceW = 184
	faceH = 96

	hybridFPS      = 15
	hybridFrameMs  = 1000 / hybridFPS
	hybridHoldMs   = 420
	hybridLastHold = 700

	// Vector ProceduralFace defaults (V2 OLED).
	vecEyeW    = 43
	vecEyeH    = 57
	vecEyeR    = 11
	vecLeftCX  = 46  // (184-92)/2
	vecRightCX = 138 // left + 92
	vecEyeCY   = 48

	dodgeFlyFrames = 28 // dodge1 intro: gun + bullet inbound
)

var emoSpriteRoots = []string{
	"/anki/data/assets/cozmo_resources/cloudless/sfx/hands_up/emo",
	"/anki/data/assets/cozmo_resources/wireos-sfx/hands_up/emo",
	"docs/assets/dodge-gun/emo-gun/sprites/184x96",
	"wireos-sfx/hands_up/emo",
}

// Pre-rendered Vector-eye hybrid packs (EMO FX drawn onto live-size eyes).
var hybridPackRoots = []string{
	"/anki/data/assets/cozmo_resources/cloudless/sfx/hands_up/hybrid",
	"/anki/data/assets/cozmo_resources/wireos-sfx/hands_up/hybrid",
	"docs/assets/dodge-gun/live-hybrid",
	"wireos-sfx/hands_up/hybrid",
}

var (
	hybridCacheMu   sync.Mutex
	hybridCacheHit  [][]byte
	hybridCacheMiss [][]byte
	hybridCacheHue  float64
	hybridCacheSat  float64
	hybridCacheOK   bool
	hybridPreloadN  uint64
)

func PreloadHandsUpHybrid() {
	hybridPreloadN++
	n := hybridPreloadN
	go func() {
		t0 := time.Now()
		hit, err1 := loadLiveFxClip("hit")
		miss, err2 := loadLiveFxClip("miss")
		if err1 != nil || err2 != nil {
			log.Printf("%s live FX preload fail hit=%v miss=%v", dodgeGunTag, err1, err2)
			return
		}
		hybridCacheMu.Lock()
		if n != hybridPreloadN {
			hybridCacheMu.Unlock()
			return
		}
		hybridCacheHit = hit.rgb
		hybridCacheMiss = miss.rgb
		liveFxHitPose = hit.pose
		liveFxMissPose = miss.pose
		hybridCacheOK = true
		hybridCacheMu.Unlock()
		log.Printf("%s live FX preload ready hit=%d miss=%d (+%v)",
			dodgeGunTag, len(hit.rgb), len(miss.rgb), time.Since(t0).Round(time.Millisecond))
	}()
}

func takeHybridCache(kind string, hue, sat float64) [][]byte {
	hybridCacheMu.Lock()
	defer hybridCacheMu.Unlock()
	if !hybridCacheOK {
		return nil
	}
	if math.Abs(hue-hybridCacheHue) > 0.02 || math.Abs(sat-hybridCacheSat) > 0.08 {
		return nil
	}
	if kind == "miss" {
		return hybridCacheMiss
	}
	return hybridCacheHit
}

const (
	faceFxOverlayPath = "/run/vic-cloud/face-fx-overlay"
	faceFxPosePath    = "/run/vic-cloud/face-fx-pose"
	// Preview hit: dodge1 fly is 60 frames, then mirrored shatter.
	liveHitShatterAt = 60
)

type liveFxClip struct {
	rgb  [][]byte
	pose []eyePoseFrame
}

type eyePoseSide struct {
	Ox      float64 `json:"ox"`
	Oy      float64 `json:"oy"`
	Squash  float64 `json:"squash"`
	Visible bool    `json:"visible"`
}

type eyePoseFrame struct {
	Left  eyePoseSide `json:"left"`
	Right eyePoseSide `json:"right"`
}

var (
	liveFxHitPose  []eyePoseFrame
	liveFxMissPose []eyePoseFrame
)

// ArmHandsUpFaceFx puts the overlay flag up before any FX frame is sent.
// Until that flag exists, a black FX PNG replaces the whole face and the eyes vanish.
func ArmHandsUpFaceFx() {
	if err := os.MkdirAll("/run/vic-cloud", 0775); err != nil {
		log.Println(dodgeGunTag, "overlay dir:", err)
		return
	}
	if err := os.WriteFile(faceFxOverlayPath, []byte("1\n"), 0644); err != nil {
		log.Println(dodgeGunTag, "overlay flag:", err)
	}
}

func playHybridFace(kind string) {
	dodgeGunMu.Lock()
	faceFn := dodgeGunFaceFn
	dodgeGunMu.Unlock()
	defer func() {
		_ = os.Remove(faceFxOverlayPath)
		_ = os.Remove(faceFxPosePath)
	}()
	if faceFn == nil {
		log.Printf("%s DisplayFace not registered — skip live eye FX", dodgeGunTag)
		return
	}

	frames, poses := takeLiveFxCache(kind)
	src := "cache"
	if frames == nil {
		clip, err := loadLiveFxClip(kind)
		if err != nil {
			log.Println(dodgeGunTag, "live FX pack:", err)
			return
		}
		frames, poses = clip.rgb, clip.pose
		src = "disk"
	}
	hue, sat := currentEyeHSV()
	log.Printf("%s playing live ProceduralFace + FX %s (%d frames @ %dfps, eye hue=%.2f sat=%.2f %s)",
		dodgeGunTag, kind, len(frames), hybridFPS, hue, sat, src)

	if err := os.MkdirAll("/run/vic-cloud", 0775); err != nil {
		log.Println(dodgeGunTag, "overlay dir:", err)
		return
	}
	// Pose first, then the flag, so the first overlay tick already has the dodge pose.
	if len(poses) > 0 {
		if err := writeFaceFxPose(poses[0]); err != nil {
			log.Println(dodgeGunTag, "pose:", err)
			return
		}
	}
	if err := os.WriteFile(faceFxOverlayPath, []byte("1\n"), 0644); err != nil {
		log.Println(dodgeGunTag, "overlay flag:", err)
		_ = os.Remove(faceFxPosePath)
		return
	}
	shatterAt := -1
	// Prepare bang about 1s before the shatter frame. Tinymix restore is the slow part.
	bangPrepareAt := -1
	if kind == "hit" {
		shatterAt = liveHitShatterAt
		bangPrepareAt = shatterAt - 15
		if bangPrepareAt < 0 {
			bangPrepareAt = 0
		}
	}
	clipStart := time.Now()
	bangPrepared := make(chan struct{})
	bangPrepareStarted := false
	for i, rgb := range frames {
		if bangPrepareAt >= 0 && i == bangPrepareAt {
			bangPrepareStarted = true
			go func() {
				prepareHandsUpAnimAudio("bang")
				close(bangPrepared)
			}()
		}
		if shatterAt >= 0 && i == shatterAt {
			// Hold the shatter frame until the bang player is running.
			holdFrom := time.Now()
			if bangPrepareStarted {
				select {
				case <-bangPrepared:
				case <-time.After(3 * time.Second):
					log.Println(dodgeGunTag, "bang prepare still running")
				}
			}
			startHandsUpAnimAudio("bang")
			clipStart = clipStart.Add(time.Since(holdFrom))
		}
		if i < len(poses) {
			if err := writeFaceFxPose(poses[i]); err != nil {
				log.Println(dodgeGunTag, "pose:", err)
				return
			}
		}
		dur := uint32(hybridHoldMs)
		if i == len(frames)-1 {
			dur = hybridLastHold
		}
		if err := faceFn(rgb, dur); err != nil {
			log.Println(dodgeGunTag, "face frame:", err)
			return
		}
		// Keep the picture on the same clock as the 6s dodge clip.
		next := clipStart.Add(time.Duration(i+1) * time.Duration(hybridFrameMs) * time.Millisecond)
		if remain := time.Until(next); remain > 0 {
			time.Sleep(remain)
		}
	}
	if len(frames) > 0 {
		time.Sleep(time.Duration(hybridLastHold) * time.Millisecond)
	}
}

func takeLiveFxCache(kind string) ([][]byte, []eyePoseFrame) {
	hybridCacheMu.Lock()
	defer hybridCacheMu.Unlock()
	if !hybridCacheOK {
		return nil, nil
	}
	if kind == "miss" {
		return hybridCacheMiss, liveFxMissPose
	}
	return hybridCacheHit, liveFxHitPose
}

func writeFaceFxPose(fr eyePoseFrame) error {
	vis := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	line := fmt.Sprintf("%.3f %.3f %.3f %d %.3f %.3f %.3f %d\n",
		fr.Left.Ox, fr.Left.Oy, fr.Left.Squash, vis(fr.Left.Visible),
		fr.Right.Ox, fr.Right.Oy, fr.Right.Squash, vis(fr.Right.Visible))
	tmp := faceFxPosePath + ".tmp"
	if err := os.WriteFile(tmp, []byte(line), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, faceFxPosePath)
}

func liveFxRoots() []string {
	return []string{
		"/anki/data/assets/cozmo_resources/cloudless/sfx/hands_up/live_fx",
		"/anki/data/assets/cozmo_resources/wireos-sfx/hands_up/live_fx",
		"/anki/data/assets/cozmo_resources/cloudless/wireos-sfx/hands_up/live_fx",
		"wireos-sfx/hands_up/live_fx",
		"docs/assets/dodge-gun/code-eyes-preview/robot_pack",
	}
}

func findLiveFxDir(kind string) string {
	for _, root := range liveFxRoots() {
		p := filepath.Join(root, kind)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

func loadLiveFxClip(kind string) (liveFxClip, error) {
	dir := findLiveFxDir(kind)
	if dir == "" {
		return liveFxClip{}, fmt.Errorf("live FX pack missing for %s", kind)
	}
	names, err := listPNGNames(dir)
	if err != nil {
		return liveFxClip{}, err
	}
	out := liveFxClip{rgb: make([][]byte, 0, len(names))}
	for _, n := range names {
		im, err := loadPNGRGB(filepath.Join(dir, n))
		if err != nil {
			return liveFxClip{}, err
		}
		out.rgb = append(out.rgb, rgbToRGB565(im))
	}
	posePath := filepath.Join(filepath.Dir(dir), kind+"_pose.json")
	b, err := os.ReadFile(posePath)
	if err != nil {
		return liveFxClip{}, err
	}
	var wrap struct {
		Frames []struct {
			Eyes eyePoseFrame `json:"eyes"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(b, &wrap); err != nil {
		return liveFxClip{}, err
	}
	if len(wrap.Frames) != len(out.rgb) {
		return liveFxClip{}, fmt.Errorf("%s pose frames %d != fx frames %d", kind, len(wrap.Frames), len(out.rgb))
	}
	out.pose = make([]eyePoseFrame, len(wrap.Frames))
	for i, fr := range wrap.Frames {
		out.pose[i] = fr.Eyes
	}
	return out, nil
}

func findEmoClipDir(clip string) string {
	for _, root := range emoSpriteRoots {
		p := filepath.Join(root, clip)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

func listPNGNames(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if filepath.Ext(n) == ".png" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no png in %s", dir)
	}
	return names, nil
}

func findHybridPackDir(kind string) string {
	name := "hit_teal"
	if kind == "miss" {
		name = "miss_teal"
	}
	for _, root := range hybridPackRoots {
		p := filepath.Join(root, name)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

func rgbToRGB565(im *rgbImg) []byte {
	out := make([]byte, faceW*faceH*2)
	for y := 0; y < faceH; y++ {
		for x := 0; x < faceW; x++ {
			r, g, b := im.at(x, y)
			putRGB565(out, x, y, r, g, b)
		}
	}
	return out
}

func isGrayVortex(r, g, b uint8) bool {
	if isBlack(r, g, b) || isGun(r, g, b) || isWhiteish(r, g, b) {
		return false
	}
	mx, mn := r, r
	if g > mx {
		mx = g
	}
	if b > mx {
		mx = b
	}
	if g < mn {
		mn = g
	}
	if b < mn {
		mn = b
	}
	return mx >= 28 && int(mx)-int(mn) < 55
}

func retintHybridEyes(im *rgbImg, hue, sat float64) {
	for i, p := range im.pix {
		r, g, b := p[0], p[1], p[2]
		if isBlack(r, g, b) || isGun(r, g, b) || isWhiteish(r, g, b) || isGrayVortex(r, g, b) {
			continue
		}
		if !isCyan(r, g, b) && !(g > 40 && b > 36 && int(g)+int(b) > int(r)+28) {
			continue
		}
		_, _, v := rgbToHSV(r, g, b)
		nr, ng, nb := hsvToRGB(hue, sat, v)
		im.pix[i] = [3]uint8{nr, ng, nb}
	}
}

func loadHybridPack(kind string, hue, sat float64) ([][]byte, error) {
	dir := findHybridPackDir(kind)
	if dir == "" {
		return nil, fmt.Errorf("hybrid pack missing")
	}
	names, err := listPNGNames(dir)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(names))
	for _, n := range names {
		im, err := loadPNGRGB(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		retintHybridEyes(im, hue, sat)
		out = append(out, rgbToRGB565(im))
	}
	return out, nil
}

func buildHybridClip(kind string, hue, sat float64) ([][]byte, error) {
	if frames, err := loadHybridPack(kind, hue, sat); err == nil && len(frames) > 0 {
		return frames, nil
	}
	dodgeDir := findEmoClipDir("gesture_gun_dodge1")
	hitDir := findEmoClipDir("gesture_gun")
	if dodgeDir == "" {
		return nil, fmt.Errorf("EMO dodge1 sprites missing")
	}
	dodgeNames, err := listPNGNames(dodgeDir)
	if err != nil {
		return nil, err
	}
	restL, restR := eyeRestCentroids(filepath.Join(dodgeDir, "010.png"))

	var paths []string
	follow := make([]bool, 0)
	if kind == "miss" {
		for _, n := range dodgeNames {
			paths = append(paths, filepath.Join(dodgeDir, n))
			follow = append(follow, true)
		}
	} else {
		if hitDir == "" {
			return nil, fmt.Errorf("EMO gesture_gun sprites missing")
		}
		nFly := dodgeFlyFrames
		if nFly > len(dodgeNames) {
			nFly = len(dodgeNames)
		}
		for _, n := range dodgeNames[:nFly] {
			paths = append(paths, filepath.Join(dodgeDir, n))
			follow = append(follow, true)
		}
		hitNames, err := listPNGNames(hitDir)
		if err != nil {
			return nil, err
		}
		for _, n := range hitNames {
			paths = append(paths, filepath.Join(hitDir, n))
			follow = append(follow, false)
		}
	}

	er, eg, eb := hsvToRGB(hue, sat, 1)
	out := make([][]byte, 0, len(paths))
	for i, p := range paths {
		emo, err := loadPNGRGB(p)
		if err != nil {
			return nil, err
		}
		loffX, loffY, roffX, roffY := 0.0, 0.0, 0.0, 0.0
		if follow[i] {
			cl, cr := eyeCentroids(emo)
			if cl.ok && restL.ok {
				loffX, loffY = cl.x-restL.x, cl.y-restL.y
			}
			if cr.ok && restR.ok {
				roffX, roffY = cr.x-restR.x, cr.y-restR.y
			}
		}
		rgb := compositeLiveEyes(emo, er, eg, eb, loffX, loffY, roffX, roffY)
		out = append(out, rgb)
	}
	return out, nil
}

type rgbImg struct {
	pix [][3]uint8
}

type centroid struct {
	x, y float64
	ok   bool
}

func loadPNGRGB(path string) (*rgbImg, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return imageToRGB(img), nil
}

func imageToRGB(img image.Image) *rgbImg {
	src := img.Bounds()
	out := &rgbImg{pix: make([][3]uint8, faceW*faceH)}
	for y := 0; y < faceH; y++ {
		sy := src.Min.Y
		if src.Dy() == faceH {
			sy += y
		} else {
			sy += y * src.Dy() / faceH
		}
		for x := 0; x < faceW; x++ {
			sx := src.Min.X
			if src.Dx() == faceW {
				sx += x
			} else {
				sx += x * src.Dx() / faceW
			}
			r16, g16, b16, _ := img.At(sx, sy).RGBA()
			out.pix[y*faceW+x] = [3]uint8{uint8(r16 >> 8), uint8(g16 >> 8), uint8(b16 >> 8)}
		}
	}
	return out
}

func (im *rgbImg) at(x, y int) (uint8, uint8, uint8) {
	p := im.pix[y*faceW+x]
	return p[0], p[1], p[2]
}

func isBlack(r, g, b uint8) bool {
	return int(r)+int(g)+int(b) < 28
}

func isGun(r, g, b uint8) bool {
	return r > 70 && int(r) >= int(g)-5 && int(r) > int(b)+15 && g > 30
}

func isWhiteish(r, g, b uint8) bool {
	return r > 150 && g > 150 && b > 140
}

func isCyan(r, g, b uint8) bool {
	if isBlack(r, g, b) || isGun(r, g, b) || isWhiteish(r, g, b) {
		return false
	}
	return g > 60 && b > 55 && int(g)+int(b) > int(r)*18/10
}

func eyeMask(emo *rgbImg) []bool {
	m := make([]bool, faceW*faceH)
	for y := 0; y < faceH; y++ {
		for x := 0; x < faceW; x++ {
			r, g, b := emo.at(x, y)
			if isCyan(r, g, b) {
				m[y*faceW+x] = true
			}
		}
	}
	// Dilate 2px so EMO eye fringe is not treated as FX.
	out := make([]bool, faceW*faceH)
	for y := 0; y < faceH; y++ {
		for x := 0; x < faceW; x++ {
			if !m[y*faceW+x] {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					xx, yy := x+dx, y+dy
					if xx >= 0 && xx < faceW && yy >= 0 && yy < faceH {
						out[yy*faceW+xx] = true
					}
				}
			}
		}
	}
	return out
}

func eyeCentroids(emo *rgbImg) (left, right centroid) {
	var lx, ly, ln, rx, ry, rn float64
	for y := 0; y < faceH; y++ {
		for x := 0; x < faceW; x++ {
			r, g, b := emo.at(x, y)
			if !isCyan(r, g, b) {
				continue
			}
			if x < faceW/2 {
				lx += float64(x)
				ly += float64(y)
				ln++
			} else {
				rx += float64(x)
				ry += float64(y)
				rn++
			}
		}
	}
	if ln > 200 {
		left = centroid{lx / ln, ly / ln, true}
	}
	if rn > 200 {
		right = centroid{rx / rn, ry / rn, true}
	}
	return
}

func eyeRestCentroids(path string) (centroid, centroid) {
	emo, err := loadPNGRGB(path)
	if err != nil {
		return centroid{}, centroid{}
	}
	return eyeCentroids(emo)
}

func putRGB565(buf []byte, x, y int, r, g, b uint8) {
	val := (uint16(r&0xf8) << 8) | (uint16(g&0xfc) << 3) | (uint16(b) >> 3)
	binary.BigEndian.PutUint16(buf[(y*faceW+x)*2:], val)
}

func fillRoundRect(buf []byte, cx, cy, w, h, rad int, r, g, b uint8) {
	x0 := cx - w/2
	y0 := cy - h/2
	x1 := x0 + w
	y1 := y0 + h
	if rad < 1 {
		rad = 1
	}
	for y := y0; y < y1; y++ {
		if y < 0 || y >= faceH {
			continue
		}
		for x := x0; x < x1; x++ {
			if x < 0 || x >= faceW {
				continue
			}
			// Corner circles
			dx, dy := 0, 0
			if x < x0+rad {
				dx = x0 + rad - x
			} else if x >= x1-rad {
				dx = x - (x1 - rad - 1)
			}
			if y < y0+rad {
				dy = y0 + rad - y
			} else if y >= y1-rad {
				dy = y - (y1 - rad - 1)
			}
			if dx > 0 && dy > 0 && dx*dx+dy*dy > rad*rad {
				continue
			}
			putRGB565(buf, x, y, r, g, b)
		}
	}
}

func compositeLiveEyes(emo *rgbImg, er, eg, eb uint8, lox, loy, rox, roy float64) []byte {
	out := make([]byte, faceW*faceH*2)
	fillRoundRect(out, vecLeftCX+int(math.Round(lox)), vecEyeCY+int(math.Round(loy)), vecEyeW, vecEyeH, vecEyeR, er, eg, eb)
	fillRoundRect(out, vecRightCX+int(math.Round(rox)), vecEyeCY+int(math.Round(roy)), vecEyeW, vecEyeH, vecEyeR, er, eg, eb)

	mask := eyeMask(emo)
	for y := 0; y < faceH; y++ {
		for x := 0; x < faceW; x++ {
			r, g, b := emo.at(x, y)
			if isBlack(r, g, b) {
				continue
			}
			keep := isGun(r, g, b) || isWhiteish(r, g, b)
			if !keep && mask[y*faceW+x] && (isCyan(r, g, b) || (g > r && b > r && r < 100)) {
				continue
			}
			if !keep && mask[y*faceW+x] && !isGun(r, g, b) {
				// Drop leftover EMO eye fill; keep bright beams/cracks.
				if int(r)+int(g)+int(b) < 380 {
					continue
				}
			}
			putRGB565(out, x, y, r, g, b)
		}
	}
	return out
}

func currentEyeHSV() (hue, sat float64) {
	hue, sat = 0.42, 1.0
	const path = "/data/data/com.anki.victor/persistent/jdocs/vic.RobotSettings.json"
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var wrap struct {
		Jdoc struct {
			CustomEyeColor struct {
				Enabled    bool    `json:"enabled"`
				Hue        float64 `json:"hue"`
				Saturation float64 `json:"saturation"`
			} `json:"custom_eye_color"`
			EyeColor int `json:"eye_color"`
		} `json:"jdoc"`
	}
	if err := json.Unmarshal(b, &wrap); err != nil {
		return
	}
	if wrap.Jdoc.CustomEyeColor.Enabled {
		hue = wrap.Jdoc.CustomEyeColor.Hue
		sat = wrap.Jdoc.CustomEyeColor.Saturation
		if sat <= 0 {
			sat = 1
		}
		return
	}
	presets := [][2]float64{
		{0.42, 1.00}, {0.05, 0.95}, {0.11, 1.00}, {0.21, 1.00},
		{0.57, 1.00}, {0.83, 0.76}, {0.30, 1.00}, {0.97, 0.98}, {0.97, 0.98},
	}
	i := wrap.Jdoc.EyeColor
	if i >= 0 && i < len(presets) {
		hue, sat = presets[i][0], presets[i][1]
	}
	return
}

func rgbToHSV(r, g, b uint8) (h, s, v float64) {
	rf := float64(r) / 255
	gf := float64(g) / 255
	bf := float64(b) / 255
	max := math.Max(rf, math.Max(gf, bf))
	min := math.Min(rf, math.Min(gf, bf))
	v = max
	d := max - min
	if max > 1e-6 {
		s = d / max
	}
	if d < 1e-6 {
		return 0, s, v
	}
	switch max {
	case rf:
		h = (gf - bf) / d
		if gf < bf {
			h += 6
		}
	case gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	h /= 6
	return
}

func hsvToRGB(h, s, v float64) (uint8, uint8, uint8) {
	if s < 0 {
		s = 0
	}
	if s > 1 {
		s = 1
	}
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	h = math.Mod(h, 1)
	if h < 0 {
		h += 1
	}
	i := math.Floor(h * 6)
	f := h*6 - i
	p := v * (1 - s)
	q := v * (1 - f*s)
	t := v * (1 - (1-f)*s)
	var r, g, b float64
	switch int(i) % 6 {
	case 0:
		r, g, b = v, t, p
	case 1:
		r, g, b = q, v, p
	case 2:
		r, g, b = p, v, t
	case 3:
		r, g, b = p, q, v
	case 4:
		r, g, b = t, p, v
	default:
		r, g, b = v, p, q
	}
	return uint8(r * 255), uint8(g * 255), uint8(b * 255)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
