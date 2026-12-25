package media

import (
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
)

func TestWrapText_Chinese(t *testing.T) {
	text := "半導體測試設備龍頭鴻勁傳出大消息"
	maxLineWidth := 10.0
	got := wrapText(text, maxLineWidth)
	// 16 個中文字，雙行長度平衡：半導體測試設備龍 (8字) \n 頭鴻勁傳出大消息 (8字)
	expected := "半導體測試設備龍\n頭鴻勁傳出大消息"
	if got != expected {
		t.Errorf("expected:\n%q\ngot:\n%q", expected, got)
	}
}

func TestWrapText_EnglishWordProtection(t *testing.T) {
	text := "The quick brown fox jumps over the lazy dog"
	maxLineWidth := 10.0
	got := wrapText(text, maxLineWidth)
	// 驗證英文單字 jumps/brown 等保持完整不被切斷
	expected := "The quick brown fox\njumps over the lazy dog"
	if got != expected {
		t.Errorf("expected:\n%q\ngot:\n%q", expected, got)
	}
}

func TestWrapText_MixedSpace(t *testing.T) {
	text := "每月交付量上看 30 台"
	maxLineWidth := 10.0
	got := wrapText(text, maxLineWidth)
	// 加權總寬度 10.0 <= 10.0，完美單行呈現不換行
	expected := "每月交付量上看 30 台"
	if got != expected {
		t.Errorf("expected:\n%q\ngot:\n%q", expected, got)
	}
}

func TestWrapText_Insertion(t *testing.T) {
	text := "Insertion 4 OE 光電同測設備"
	maxLineWidth := 10.0
	got := wrapText(text, maxLineWidth)
	// 雙行長度平衡：Insertion 4 OE \n 光電同測設備
	expected := "Insertion 4 OE\n光電同測設備"
	if got != expected {
		t.Errorf("expected:\n%q\ngot:\n%q", expected, got)
	}
}

func TestWrapText_CPOSentence(t *testing.T) {
	text := "你認為 CPO 會成為明年"
	// 1080p, size 90, 0.90 比例 -> maxLineWidth = 10.8
	maxLineWidth := 10.8
	got := wrapText(text, maxLineWidth)
	// 加權總寬度 = 3.0(中文) + 0.25(空格) + 1.2(CPO) + 0.25(空格) + 5.0(中文) = 9.7 <= 10.8
	// 期望 100% 保持單行，不觸發換行
	expected := "你認為 CPO 會成為明年"
	if got != expected {
		t.Errorf("expected:\n%q\ngot:\n%q", expected, got)
	}
}

func TestBuildVideoTimeline_EffectiveVolume(t *testing.T) {
	var matZero, matDefault job.Material
	if err := json.Unmarshal([]byte(`{"type":"video","path":"a.mp4","duration_sec":2,"volume":0}`), &matZero); err != nil {
		t.Fatalf("unmarshal matZero failed: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"type":"video","path":"b.mp4","duration_sec":2}`), &matDefault); err != nil {
		t.Fatalf("unmarshal matDefault failed: %v", err)
	}

	segs := BuildVideoTimeline([]string{"a.mp4", "b.mp4"}, []job.Material{matZero, matDefault}, 3000)
	if len(segs) < 2 {
		t.Fatalf("expected at least 2 segments, got %d", len(segs))
	}
	if segs[0].Volume != 0 {
		t.Errorf("expected explicit volume=0 to stay 0, got %v", segs[0].Volume)
	}
	if segs[1].Volume != 1.0 {
		t.Errorf("expected unspecified volume to default to 1.0, got %v", segs[1].Volume)
	}
}

func TestBuildVideoTimeline_RoundingAndMergeTail(t *testing.T) {
	mats := []job.Material{
		{Type: "image", Path: "a.png", DurationSec: 2.0},
		{Type: "image", Path: "b.png", DurationSec: 2.0},
	}
	// needDuration = 3700 -> hardLimit = 4200；第二段結束在 4000，剩餘 200ms (<350ms) 應併入第二段，不產生極短第三段
	segs := BuildVideoTimeline([]string{"a.png", "b.png"}, mats, 3700)
	if len(segs) != 2 {
		t.Fatalf("expected 2 segments without tiny tail ghost frame, got %d: %+v", len(segs), segs)
	}
	if segs[1].End != 4200 {
		t.Errorf("expected last segment to merge tail up to 4200ms, got %d", segs[1].End)
	}
}

func TestCalcTransitionTiming(t *testing.T) {
	// 2 秒短段 -> 2.0*0.22 = 0.44s，overlap 與 xfade 一致為 0.44s
	xf, ov := calcTransitionTiming([]Segment{{Start: 0, End: 2000}, {Start: 2000, End: 5000}})
	if xf < 0.439 || xf > 0.441 || ov != xf {
		t.Errorf("expected xfade=overlap=0.44, got xf=%.3f ov=%.3f", xf, ov)
	}
	// 極短段 0.5s -> clamp 下限 0.25s，overlap = 0.25s
	xf, ov = calcTransitionTiming([]Segment{{Start: 0, End: 500}})
	if xf != 0.25 || ov != 0.25 {
		t.Errorf("expected clamped min xfade=overlap=0.25, got xf=%.3f ov=%.3f", xf, ov)
	}
	// 長段 5.0s -> clamp 上限 0.70s，overlap = 0.70s
	xf, ov = calcTransitionTiming([]Segment{{Start: 0, End: 5000}})
	if xf != 0.70 || ov != 0.70 {
		t.Errorf("expected clamped max xfade=overlap=0.70, got xf=%.3f ov=%.3f", xf, ov)
	}
}

func TestBuildTransitionFilterComplex(t *testing.T) {
	fc := buildTransitionFilterComplex([]float64{2.7, 2.7, 2.7, 2.0}, "circleopen", 0.70, 0.70, 30)
	checks := []string{
		"[0:v]fps=30,format=yuv420p,settb=AVTB,setpts=PTS-STARTPTS[vin0]",
		"[3:v]fps=30,format=yuv420p,settb=AVTB,setpts=PTS-STARTPTS[vin3]",
		"[0:a]aformat=sample_rates=44100:channel_layouts=stereo,asetpts=PTS-STARTPTS[ain0]",
		"[vin0][vin1]xfade=transition=circleopen:duration=0.700:offset=2.000,settb=AVTB[v1]",
		"[v1][vin2]xfade=transition=circleopen:duration=0.700:offset=4.000,settb=AVTB[v2]",
		"[v2][vin3]xfade=transition=circleopen:duration=0.700:offset=6.000,settb=AVTB[outv]",
		"[a2][ain3]acrossfade=d=0.700[outa]",
	}
	for _, want := range checks {
		if !strings.Contains(fc, want) {
			t.Errorf("missing %q in filter complex:\n%s", want, fc)
		}
	}
}

func TestCalcProgressBarSize(t *testing.T) {
	tests := []struct {
		w, h int
		want int
	}{
		{720, 1280, 79},
		{1080, 1920, 119},
		{1920, 1080, 119},
		{400, 400, 64},
		{2160, 3840, 140},
		{0, 0, 120},
	}
	for _, tc := range tests {
		if got := calcProgressBarSize(tc.w, tc.h); got != tc.want {
			t.Errorf("calcProgressBarSize(%d, %d) = %d, want %d", tc.w, tc.h, got, tc.want)
		}
	}
}

func TestBuildVideoTimeline_AutoDistributeNoExtraLoop(t *testing.T) {
	// 模擬 6 張蝦皮圖均分 needDuration=14486ms，斷言精準 6 段且絕不 loop 回 m0.jpg
	need := 14486
	avg := float64(need) / 1000.0 / 6.0
	prepared := []string{"m0.jpg", "m1.jpg", "m2.jpg", "m3.jpg", "m4.jpg", "m5.jpg"}
	mats := make([]job.Material, 6)
	for i := range mats {
		mats[i] = job.Material{Type: "image", Path: prepared[i], DurationSec: avg}
	}

	segs := BuildVideoTimeline(prepared, mats, need)
	if len(segs) != 6 {
		t.Fatalf("expected exact 6 segments without looping back to m0.jpg, got %d: %+v", len(segs), segs)
	}
	if segs[5].Path != "m5.jpg" {
		t.Errorf("expected last segment to be m5.jpg, got %s", segs[5].Path)
	}
	if segs[5].End != need {
		t.Errorf("expected last segment to end at %dms, got %d", need, segs[5].End)
	}
}

func TestCalcForegroundWindow(t *testing.T) {
	fgW, fgH, isFull := calcForegroundWindow(1024, 1024, 1080, 1920)
	if isFull {
		t.Errorf("1:1 in 9:16 should not be full frame")
	}
	if fgW != 1080 || fgH != 1080 {
		t.Errorf("expected 1080x1080, got %dx%d", fgW, fgH)
	}

	fgW, fgH, isFull = calcForegroundWindow(1080, 1920, 1080, 1920)
	if !isFull || fgW != 1080 || fgH != 1920 {
		t.Errorf("9:16 in 9:16 should be full frame 1080x1920, got %dx%d isFull=%v", fgW, fgH, isFull)
	}
}

func TestBuildImagePrepFilter(t *testing.T) {
	plain := buildImagePrepFilter(1080, 1920, "#ff0000", false)
	if !strings.Contains(plain, "color=0xFF0000") {
		t.Errorf("expected FormatFFmpegColor output 0xFF0000, got: %s", plain)
	}

	blur := buildImagePrepFilter(1080, 1920, "", true)
	if !strings.Contains(blur, "scale=360:-2,gblur=sigma=22:steps=3") || !strings.Contains(blur, "flags=bicubic") {
		t.Errorf("expected 360p frosted glass blur background filter, got: %s", blur)
	}

	bgSplit := buildBlurBackgroundPrepFilter(1080, 1920, 1080, 1080)
	if !strings.Contains(bgSplit, "color=black@0.42:s=1080x1080") || !strings.Contains(bgSplit, "boxblur=14:2") || !strings.Contains(bgSplit, "eq=brightness=-0.10:saturation=0.88:contrast=0.94") {
		t.Errorf("unexpected split blur background prep filter: %s", bgSplit)
	}

	fgSplit := buildForegroundPrepFilter(1080, 1080)
	if !strings.Contains(fgSplit, "flags=lanczos") || !strings.Contains(fgSplit, "unsharp=3:3:0.3:3:3:0.0") {
		t.Errorf("unexpected foreground prep filter: %s", fgSplit)
	}
}

func TestBuildImageEffectFilter_Zoompan(t *testing.T) {
	effects := []string{"zoom_in", "zoom_out", "pan_left", "pan_right", "pan_up", "pan_down", "diagonal_pan"}
	for _, eff := range effects {
		f, useLoop := buildImageEffectFilter(eff, 1080, 1920, 24, 3.0)
		if useLoop {
			t.Errorf("%s should set useLoop=false", eff)
		}
		if !strings.Contains(f, "scale=2*iw:2*ih,zoompan=") {
			t.Errorf("%s missing 2x supersampled zoompan: %s", eff, f)
		}
		if !strings.Contains(f, "0.5-0.5*cos(PI*min(on/71,1))") {
			t.Errorf("%s expected clamped cosine ease-in-out with denom 71 for 72 frames: %s", eff, f)
		}
		if !strings.Contains(f, "d=74:s=1080x1920:fps=24") {
			t.Errorf("%s missing padded d=74/s/fps parameters: %s", eff, f)
		}
		if !strings.Contains(f, "trim=duration=3.000,setpts=PTS-STARTPTS") {
			t.Errorf("%s missing exact trim/setpts: %s", eff, f)
		}
	}
}

func TestBuildVideoBaseFilter_AspectCropBlur(t *testing.T) {
	vf := buildVideoBaseFilter(1080, 1920, 30, "", true)
	checks := []string{
		"force_original_aspect_ratio=increase,crop=1080:1920",
		"scale=270:-2,gblur=sigma=14:steps=2",
		"flags=bicubic,eq=brightness=-0.08:saturation=0.90",
	}
	for _, want := range checks {
		if !strings.Contains(vf, want) {
			t.Errorf("buildVideoBaseFilter missing %q: %s", want, vf)
		}
	}
}

func TestBuildImageEffectFilter_RotateAndShake(t *testing.T) {
	rot, useLoop := buildImageEffectFilter("rotate", 1080, 1920, 30, 2.5)
	if !useLoop {
		t.Errorf("rotate should set useLoop=true")
	}
	if !strings.Contains(rot, "scale=1210:2152") || !strings.Contains(rot, "rotate=a='0.035*sin(t*2)'") || !strings.Contains(rot, "crop=1080:1920:(iw-1080)/2:(ih-1920)/2") {
		t.Errorf("unexpected rotate filter: %s", rot)
	}

	shk, useLoop := buildImageEffectFilter("shake", 1080, 1920, 30, 2.5)
	if !useLoop {
		t.Errorf("shake should set useLoop=true")
	}
	if strings.Contains(shk, "random(") {
		t.Errorf("shake should not use random(): %s", shk)
	}
	if !strings.Contains(shk, "scale=1112:1952") || !strings.Contains(shk, "x='16+10*sin(t*14)+5*cos(t*23)'") {
		t.Errorf("unexpected shake filter: %s", shk)
	}

	static, useLoop := buildImageEffectFilter("none", 1080, 1920, 30, 0.01)
	if !useLoop {
		t.Errorf("none should set useLoop=true")
	}
	if !strings.Contains(static, "trim=duration=0.010,setpts=PTS-STARTPTS") {
		t.Errorf("unexpected static filter: %s", static)
	}
}

func TestBuildASS_Enhancements(t *testing.T) {
	tmpDir := t.TempDir()

	var style job.SubtitleStyle
	if err := json.Unmarshal([]byte(`{"font":"NotoSansTC","size":48,"color":"#FFFFFF","outline_width":0}`), &style); err != nil {
		t.Fatalf("unmarshal style failed: %v", err)
	}

	assPath, returnedStyle, err := BuildASS(tmpDir, style, []SubtitleLine{
		{Start: 0, End: 2000, Text: `測試 {標籤} 與 \N 反斜線`},
	}, "1080x1920")
	if err != nil {
		t.Fatalf("BuildASS failed: %v", err)
	}
	if returnedStyle.Font != "NotoSansTC" {
		t.Errorf("expected returned style.Font unchanged (NotoSansTC), got %q", returnedStyle.Font)
	}

	data, err := os.ReadFile(assPath)
	if err != nil {
		t.Fatalf("read ass failed: %v", err)
	}
	content := string(data)

	checks := []string{
		"WrapStyle: 2",
		"ScaledBorderAndShadow: yes",
		"Style: Default,Noto Sans CJK TC,48,&H00FFFFFF,&H00FFFFFF,&H00000000,&H88000000,-1,0,0,0,100,100,0.0,0,1,0.0,2.0,2,",
		`{\fad(70,50)}測試 ｛標籤｝ 與 ＼N 反斜線`,
	}
	for _, want := range checks {
		if !strings.Contains(content, want) {
			t.Errorf("ASS content missing %q\nfull content:\n%s", want, content)
		}
	}

	// 驗證未指定 outline_width 時預設 0.1（字距 1.0），且短句 (<300ms) 自動按比例縮短淡入淡出
	var defaultStyle job.SubtitleStyle
	if err := json.Unmarshal([]byte(`{"size":48,"color":"#FFFFFF"}`), &defaultStyle); err != nil {
		t.Fatalf("unmarshal defaultStyle failed: %v", err)
	}
	assPath2, _, err := BuildASS(tmpDir, defaultStyle, []SubtitleLine{
		{Start: 0, End: 150, Text: "預設描邊測試"},
	}, "1080x1920")
	if err != nil {
		t.Fatalf("BuildASS default failed: %v", err)
	}
	data2, err := os.ReadFile(assPath2)
	if err != nil {
		t.Fatalf("read ass2 failed: %v", err)
	}
	if !strings.Contains(string(data2), "-1,0,0,0,100,100,1.0,0,1,0.1,2.0,2,") {
		t.Errorf("expected bold, spacing 1.0, outline 0.1 and shadow 2.0, got:\n%s", string(data2))
	}
	if !strings.Contains(string(data2), `{\fad(35,25)}預設描邊測試`) {
		t.Errorf("expected scaled fad(35,25) for 150ms line, got:\n%s", string(data2))
	}
}

func TestGeneratePreviewImage_NotBlank(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH; skipping GeneratePreviewImage integration test")
	}

	tmpDir := t.TempDir()
	style := job.SubtitleStyle{
		Font:         "Noto Sans CJK TC",
		Size:         64,
		Color:        "#FFFFFF",
		OutlineColor: "#000000",
		OutlineWidth: 4,
		YOffset:      200,
	}

	outPath, err := GeneratePreviewImage(tmpDir, style, "PREVIEW 100%", "#1E293B", "720x1280")
	if err != nil {
		t.Fatalf("GeneratePreviewImage failed: %v", err)
	}
	f, err := os.Open(outPath)
	if err != nil {
		t.Fatalf("open preview failed: %v", err)
	}
	defer f.Close()

	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode preview png failed: %v", err)
	}

	b := img.Bounds()
	firstR, firstG, firstB, firstA := img.At(b.Min.X, b.Min.Y).RGBA()
	hasDiff := false
	for y := b.Min.Y; y < b.Max.Y && !hasDiff; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			r, g, bl, a := img.At(x, y).RGBA()
			if r != firstR || g != firstG || bl != firstB || a != firstA {
				hasDiff = true
				break
			}
		}
	}
	if !hasDiff {
		t.Fatalf("preview image %s is completely solid/blank (likely captured fade-in frame at t=0)", outPath)
	}
}
