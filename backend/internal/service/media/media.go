package media

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
	"github.com/Reggie-pan/go-shorts-generator/internal/utils"
	"github.com/rs/zerolog/log"
)

type SubtitleLine struct {
	Start int
	End   int
	Text  string
}

// PrepareMaterials 下載素材並複製到工單資料夾
func PrepareMaterials(base string, mats []job.Material) ([]string, error) {
	dir := filepath.Join(base, "materials")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var prepared []string
	for i, m := range mats {
		target := filepath.Join(dir, fmt.Sprintf("mat_%d", i))
		ext := filepath.Ext(m.Path)
		if ext == "" {
			if m.Type == "image" {
				ext = ".png"
			} else {
				ext = ".mp4"
			}
		}
		target = target + ext
		m.Path = strings.TrimSpace(m.Path)
		if strings.HasPrefix(m.Path, "http://") || strings.HasPrefix(m.Path, "https://") {
			if err := utils.DownloadFile(m.Path, target); err != nil {
				return nil, fmt.Errorf("下載素材失敗: %w", err)
			}
		} else if m.Source == "upload" {
			// 如果是上傳檔案，複製 (Copy) 到目標位置，保留原檔以備重試
			// 由 OS 或其他機制負責清理 /tmp
			if err := utils.CopyFile(m.Path, target); err != nil {
				return nil, fmt.Errorf("複製素材失敗: %v", err)
			}
		} else {
			if err := utils.CopyFile(m.Path, target); err != nil {
				return nil, fmt.Errorf("複製素材失敗: %v", err)
			}
		}
		prepared = append(prepared, target)
	}
	return prepared, nil
}

// BuildVideoTimeline 依據素材產生影片時間軸，補足或裁切以符合語音長度
// 修改：影片時間軸長度至少 1 秒 (hard limit)
func BuildVideoTimeline(prepared []string, mats []job.Material, needDuration int) []Segment {
	var segments []Segment
	cursor := 0
	idx := 0

	// 設定硬上限：語音長度 + 0.5秒（與 worker 俐落結尾留白一致）
	hardLimit := needDuration + 500

	for cursor < hardLimit {
		// 如果素材用完了，循環 (Loop)
		if idx >= len(mats) {
			idx = 0
		}

		d := int(math.Round(mats[idx].DurationSec * 1000))
		if d <= 0 {
			d = 1000
		}

		// 檢查是否超過硬上限
		if cursor+d > hardLimit {
			d = hardLimit - cursor
		}

		// 若本段結束後距離硬上限剩餘小於 350ms，直接併入當前片段，根除尾端極短鬼影幀
		if rem := hardLimit - (cursor + d); rem > 0 && rem < 350 {
			d = hardLimit - cursor
		}

		// 若本輪素材即將播畢且已涵蓋（或距）needDuration 不足 350ms，
		// 補足至 needDuration 後直接收尾，避免 auto_distribute_duration 情境再 loop 回第一張素材
		endAfterLoop := false
		if len(mats) > 0 && idx == len(mats)-1 && cursor+d >= needDuration-350 {
			if cursor+d < needDuration {
				d = needDuration - cursor
			}
			endAfterLoop = true
		}

		// 如果裁斷後長度太短 (例如 < 0.5秒)，可以直接忽略或湊滿
		// 這裡簡單處理：只要 > 0 就加
		if d > 0 {
			// 取得有效音量（區分未傳預設 1.0 與明確傳入 0）
			vol := mats[idx].EffectiveVolume()
			segments = append(segments, Segment{
				Path:   prepared[idx],
				Start:  cursor,
				End:    cursor + d,
				Type:   mats[idx].Type,
				Mute:   mats[idx].Mute,
				Volume: vol,
				Effect: mats[idx].Effect,
			})
			cursor += d
		}

		// 如果已經達到硬上限或本輪已滿足 needDuration 就停止
		if cursor >= hardLimit || endAfterLoop {
			break
		}

		idx++
	}
	return segments
}

type Segment struct {
	Path   string
	Start  int
	End    int
	Type   string
	Mute   bool
	Volume float64
	Effect string
}

// parseResolutionStr 解析解析度字串並確保寬高皆為偶數（符合 libx264 規範）
func parseResolutionStr(resolution string) (int, int) {
	w, h := 1080, 1920
	if parts := strings.Split(resolution, "x"); len(parts) == 2 {
		if v, err := strconv.Atoi(strings.TrimSpace(parts[0])); err == nil && v > 0 {
			w = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil && v > 0 {
			h = v
		}
	}
	if w%2 != 0 {
		w++
	}
	if h%2 != 0 {
		h++
	}
	return w, h
}

// calcForegroundWindow 計算原圖等比縮放進目標畫布 (dstW x dstH) 後的前景視窗偶數尺寸，並判斷是否接近滿版
func calcForegroundWindow(srcW, srcH, dstW, dstH int) (int, int, bool) {
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dstW, dstH, true
	}
	scale := math.Min(float64(dstW)/float64(srcW), float64(dstH)/float64(srcH))
	fgW := (int(math.Round(float64(srcW)*scale)) / 2) * 2
	fgH := (int(math.Round(float64(srcH)*scale)) / 2) * 2
	if fgW < 2 {
		fgW = 2
	}
	if fgH < 2 {
		fgH = 2
	}
	if fgW > dstW {
		fgW = (dstW / 2) * 2
	}
	if fgH > dstH {
		fgH = (dstH / 2) * 2
	}
	diffW := dstW - fgW
	if diffW < 0 {
		diffW = -diffW
	}
	diffH := dstH - fgH
	if diffH < 0 {
		diffH = -diffH
	}
	return fgW, fgH, diffW <= 4 && diffH <= 4
}

// buildBlurBackgroundPrepFilter 建立 360p 綿密毛玻璃背景 + 微壓暗柔化 + 中央懸浮卡片投影（僅算 1 幀）
func buildBlurBackgroundPrepFilter(w, h, fgW, fgH int) string {
	return fmt.Sprintf(
		"[0:v]scale=w='max(%d,iw*%d/ih)':h='max(%d,ih*%d/iw)':force_original_aspect_ratio=increase,crop=%d:%d,scale=360:-2,gblur=sigma=22:steps=3,scale=%d:%d:flags=bicubic,eq=brightness=-0.10:saturation=0.88:contrast=0.94[bg];color=black@0.42:s=%dx%d:d=1,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2+8:color=black@0.0,boxblur=14:2[sh];[bg][sh]overlay=0:0:shortest=1,setsar=1[v]",
		w, h, h, w, w, h, w, h, fgW, fgH, w, h,
	)
}

// buildForegroundPrepFilter 建立獨立前景視窗預處理濾鏡（lanczos 縮放與輕微銳化）
func buildForegroundPrepFilter(fgW, fgH int) string {
	return fmt.Sprintf("scale=%d:%d:flags=lanczos,unsharp=3:3:0.3:3:3:0.0,setsar=1", fgW, fgH)
}

// buildImagePrepFilter 建立圖片單幀底圖預處理濾鏡（滿版或純色背景時只算 1 幀，大幅減輕 DS920+ CPU 負載）
func buildImagePrepFilter(w, h int, bgColor string, blurBackground bool) string {
	if blurBackground {
		// 滿版情況下的低解析毛玻璃預處理
		return fmt.Sprintf(
			"split[bg][fg];[bg]scale=w='max(%d,iw*%d/ih)':h='max(%d,ih*%d/iw)':force_original_aspect_ratio=increase,crop=%d:%d,scale=360:-2,gblur=sigma=22:steps=3,scale=%d:%d:flags=bicubic,eq=brightness=-0.10:saturation=0.88:contrast=0.94[bg_blurred];[fg]scale=%d:%d:force_original_aspect_ratio=decrease[fg_scaled];[bg_blurred][fg_scaled]overlay=(W-w)/2:(H-h)/2,setsar=1",
			w, h, h, w, w, h, w, h, w, h,
		)
	}
	fmtColor := FormatFFmpegColor(bgColor)
	return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,setsar=1",
		w, h, w, h, fmtColor)
}

// buildVideoBaseFilter 建立影片片段縮放與背景合成濾鏡
func buildVideoBaseFilter(w, h, fps int, bgColor string, blurBackground bool) string {
	if blurBackground {
		// 先等比填滿目標比例並裁切，再降採樣至 270p 預模糊，避免橫轉直時背景被垂直拉長變形
		return fmt.Sprintf(
			"split[bg][fg];[bg]scale=w='max(%d,iw*%d/ih)':h='max(%d,ih*%d/iw)':force_original_aspect_ratio=increase,crop=%d:%d,scale=270:-2,gblur=sigma=14:steps=2,scale=%d:%d:flags=bicubic,eq=brightness=-0.08:saturation=0.90[bg_blurred];[fg]scale=%d:%d:force_original_aspect_ratio=decrease[fg_scaled];[bg_blurred][fg_scaled]overlay=(W-w)/2:(H-h)/2,setsar=1,fps=%d",
			w, h, h, w, w, h, w, h, w, h, fps,
		)
	}
	fmtColor := FormatFFmpegColor(bgColor)
	return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,setsar=1,fps=%d",
		w, h, w, h, fmtColor, fps)
}

// buildImageEffectFilter 依據圖片特效建立濾鏡字串，並回傳是否需要搭配 -loop 1 輸入。
// zoompan 類特效採 2x 超取樣 + 黃金縮放倍率 (1.0~1.16 / pan 1.18) + Cosine Ease-In-Out 緩動；
// d 微放寬為 totalFrames+2 並於緩動比例 clamp min(on/denom,1)，搭配 trim 鎖長避免少 1 幀。
// rotate 與 shake 採等比微放大與平滑正弦/餘弦位移，確保不變形且無黑角。
func buildImageEffectFilter(effect string, w, h, fps int, durationSec float64) (string, bool) {
	if fps <= 0 {
		fps = 30
	}
	totalFrames := int(math.Ceil(durationSec * float64(fps)))
	if totalFrames < 2 {
		totalFrames = 2
	}
	// 分母至少為 1，避免除零；zoompan d 微放寬 2 幀避免 -shortest 提前截斷少 1 幀
	denom := totalFrames - 1
	zoomFrames := totalFrames + 2
	// Cosine Ease-In-Out 緩動曲線並 clamp 進度於 [0, 1]（零額外 CPU 負擔）
	ease := fmt.Sprintf("(0.5-0.5*cos(PI*min(on/%d,1)))", denom)

	switch effect {
	case "", "none":
		return fmt.Sprintf("setsar=1,fps=%d,trim=duration=%.3f,setpts=PTS-STARTPTS", fps, durationSec), true
	case "zoom_in":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.0+0.16*%s':x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "zoom_out":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.16-0.16*%s':x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "pan_left":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.18':x='(1-%s)*(iw-iw/zoom)':y='(ih-ih/zoom)/2':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "pan_right":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.18':x='%s*(iw-iw/zoom)':y='(ih-ih/zoom)/2':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "pan_up":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.18':x='(iw-iw/zoom)/2':y='(1-%s)*(ih-ih/zoom)':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "pan_down":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.18':x='(iw-iw/zoom)/2':y='%s*(ih-ih/zoom)':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, zoomFrames, w, h, fps, durationSec), false
	case "diagonal_pan":
		return fmt.Sprintf("scale=2*iw:2*ih,zoompan=z='1.18':x='%s*(iw-iw/zoom)':y='%s*(ih-ih/zoom)':d=%d:s=%dx%d:fps=%d,setsar=1,trim=duration=%.3f,setpts=PTS-STARTPTS",
			ease, ease, zoomFrames, w, h, fps, durationSec), false
	case "rotate":
		// 等比放大至 1.12x（偶數尺寸），旋轉 ±0.035 rad (~2度) 後中央裁切回原尺寸，四角絕不露黑邊
		rw := int(math.Ceil(float64(w)*1.12/2.0)) * 2
		rh := int(math.Ceil(float64(h)*1.12/2.0)) * 2
		return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,rotate=a='0.035*sin(t*2)':ow='iw':oh='ih':fillcolor=black,crop=%d:%d:(iw-%d)/2:(ih-%d)/2,setsar=1,fps=%d,trim=duration=%.3f,setpts=PTS-STARTPTS",
			rw, rh, rw, rh, w, h, w, h, fps, durationSec), true
	case "shake":
		// 等比微放大至 (w+32)x(h+32)，雙頻正弦/餘弦平滑位移，避免隨機跳動閃爍
		sw := w + 32
		sh := h + 32
		return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,crop=w=%d:h=%d:x='16+10*sin(t*14)+5*cos(t*23)':y='16+8*cos(t*17)+4*sin(t*27)',setsar=1,fps=%d,trim=duration=%.3f,setpts=PTS-STARTPTS",
			sw, sh, sw, sh, w, h, fps, durationSec), true
	default:
		return fmt.Sprintf("setsar=1,fps=%d,trim=duration=%.3f,setpts=PTS-STARTPTS", fps, durationSec), true
	}
}

// calcTransitionTiming 依據最短片段原始時長自適應計算轉場動畫長度與重疊緩衝區
func calcTransitionTiming(segments []Segment) (xfadeDur, overlap float64) {
	minSegDur := 0.0
	for _, seg := range segments {
		d := float64(seg.End-seg.Start) / 1000.0
		if d > 0 && (minSegDur == 0 || d < minSegDur) {
			minSegDur = d
		}
	}
	if minSegDur <= 0 {
		minSegDur = 2.0
	}
	xfadeDur = minSegDur * 0.22
	if xfadeDur < 0.25 {
		xfadeDur = 0.25
	} else if xfadeDur > 0.70 {
		xfadeDur = 0.70
	}
	// 視訊 xfade 與音訊 acrossfade 使用相同時長，避免舊版 FFmpeg 多段串接時 offset 累積漂移
	overlap = xfadeDur
	return xfadeDur, overlap
}

// buildTransitionFilterComplex 建立多段 xfade/acrossfade 串接濾鏡
// 在每路輸入與每個中間 xfade 輸出統一正規化 fps / format / settb=AVTB / setpts=PTS-STARTPTS，
// 徹底避免 FFmpeg 4.3 / 5.1 多段串接在第 2 段後因 time_base 不一致而退化為硬切。
func buildTransitionFilterComplex(durations []float64, transition string, xfadeDur, overlap float64, fps int) string {
	if len(durations) < 2 {
		return ""
	}
	if fps <= 0 {
		fps = 30
	}
	var parts []string
	// 1. 先將每一路視訊與音訊輸入統一 time_base 與起始 PTS
	for i := range durations {
		parts = append(parts, fmt.Sprintf("[%d:v]fps=%d,format=yuv420p,settb=AVTB,setpts=PTS-STARTPTS[vin%d]", i, fps, i))
		parts = append(parts, fmt.Sprintf("[%d:a]aformat=sample_rates=44100:channel_layouts=stereo,asetpts=PTS-STARTPTS[ain%d]", i, i))
	}

	prevV := "vin0"
	prevA := "ain0"
	prevTotalDur := durations[0]

	for i := 0; i < len(durations)-1; i++ {
		nextV := fmt.Sprintf("vin%d", i+1)
		nextA := fmt.Sprintf("ain%d", i+1)

		offset := prevTotalDur - xfadeDur
		if offset < 0 {
			offset = 0
		}

		isLast := i == len(durations)-2
		if isLast {
			parts = append(parts, fmt.Sprintf("[%s][%s]xfade=transition=%s:duration=%.3f:offset=%.3f,settb=AVTB[outv]", prevV, nextV, transition, xfadeDur, offset))
			parts = append(parts, fmt.Sprintf("[%s][%s]acrossfade=d=%.3f[outa]", prevA, nextA, overlap))
			prevV = "outv"
			prevA = "outa"
		} else {
			outV := fmt.Sprintf("v%d", i+1)
			outA := fmt.Sprintf("a%d", i+1)
			parts = append(parts, fmt.Sprintf("[%s][%s]xfade=transition=%s:duration=%.3f:offset=%.3f,settb=AVTB[%s]", prevV, nextV, transition, xfadeDur, offset, outV))
			parts = append(parts, fmt.Sprintf("[%s][%s]acrossfade=d=%.3f[%s]", prevA, nextA, overlap, outA))
			prevV = outV
			prevA = outA
		}
		// 精準追蹤下一級輸入實際總長度
		prevTotalDur = offset + durations[i+1]
	}

	return strings.Join(parts, ";")
}

// MakeSegments 製作影片片段並 concat
func MakeSegments(ctx context.Context, base, resolution string, fps int, bgColor string, segments []Segment, transition string, blurBackground bool, threads string, onProgress func(int)) (string, error) {
	outDir := filepath.Join(base, "segments")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}

	if fps <= 0 {
		fps = 30
	}

	// 解析解析度（確保偶數尺寸）
	w, h := parseResolutionStr(resolution)
	fpsStr := strconv.Itoa(fps)

	// 建立底圖與影片基礎濾鏡（統一重用 FormatFFmpegColor）
	imgPrepFilter := buildImagePrepFilter(w, h, bgColor, blurBackground)
	vf := buildVideoBaseFilter(w, h, fps, bgColor, blurBackground)

	var segmentFiles []string
	var durations []float64

	// 自適應短轉場時長與重疊緩衝（xfadeDur = clamp(minSegDur*0.22, 0.25, 0.70)，overlap = xfadeDur）
	xfadeDur, overlap := calcTransitionTiming(segments)

	// 1. 處理每個片段
	for i, seg := range segments {
		target := filepath.Join(outDir, fmt.Sprintf("seg_%03d.mp4", i))

		// 計算 duration (ms -> sec)
		durationSec := float64(seg.End-seg.Start) / 1000.0

		// 處理轉場，若不是最後一個片段，延長 overlap 秒給轉場使用
		if transition != "none" && transition != "" {
			if i < len(segments)-1 {
				durationSec += overlap
				// 中間片段需要足夠長以供重疊 (至少 overlap + 0.5s 安全緩衝)
				if durationSec < overlap+0.5 {
					durationSec = overlap + 0.5
				}
			} else {
				// 最後一個片段雖然不用 fade out，但因為要 fade in，所以至少要 overlap 長度
				if durationSec < overlap {
					durationSec = overlap
				}
			}
		} else {
			// 預設模式，保險起見最小長度檢核
			if durationSec < 0.1 {
				durationSec = 0.1
			}
		}

		// 設定 2 分鐘 timeout，避免卡死
		timeout := 2 * time.Minute

		if seg.Type == "image" {
			// 不論 blurBackground 為 true 或 false，只要非滿版圖片皆啟用「穩定背景層 + 獨立前景視窗運鏡」
			useSplitWindow := false
			fgW, fgH := w, h
			if srcW, srcH, dimErr := utils.ImageDimensions(seg.Path); dimErr == nil {
				var isFull bool
				fgW, fgH, isFull = calcForegroundWindow(srcW, srcH, w, h)
				useSplitWindow = !isFull
			}

			isStatic := seg.Effect == "" || seg.Effect == "none"

			if useSplitWindow {
				// 步驟 1a：預渲染 1 幀穩定背景圖（毛玻璃含柔和投影，或純色背景）
				bgPrepPath := filepath.Join(outDir, fmt.Sprintf("prep_bg_%03d.png", i))
				var bgPrepArgs []string
				if blurBackground {
					bgPrepArgs = []string{
						"-y", "-i", seg.Path,
						"-filter_complex", buildBlurBackgroundPrepFilter(w, h, fgW, fgH),
						"-map", "[v]", "-frames:v", "1",
						bgPrepPath,
					}
				} else {
					fmtColor := FormatFFmpegColor(bgColor)
					bgPrepArgs = []string{
						"-y", "-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:d=1", fmtColor, w, h),
						"-frames:v", "1",
						bgPrepPath,
					}
				}
				if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", bgPrepArgs...); err != nil {
					return "", fmt.Errorf("預處理穩定背景圖失敗(seg %d): %v", i, err)
				}

				// 步驟 1b：預渲染 1 幀獨立前景視窗圖（lanczos + 輕微 unsharp 保持清晰無白邊）
				fgPrepPath := filepath.Join(outDir, fmt.Sprintf("prep_fg_%03d.png", i))
				fgPrepArgs := []string{
					"-y", "-i", seg.Path,
					"-vf", buildForegroundPrepFilter(fgW, fgH),
					"-frames:v", "1",
					fgPrepPath,
				}
				if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", fgPrepArgs...); err != nil {
					_ = os.Remove(bgPrepPath)
					return "", fmt.Errorf("預處理前景視窗圖失敗(seg %d): %v", i, err)
				}

				// 步驟 2：僅對前景視窗執行運鏡，再純記憶體 overlay 至穩定的毛玻璃背景層
				effectFilter, useLoop := buildImageEffectFilter(seg.Effect, fgW, fgH, fps, durationSec)
				filterGraph := fmt.Sprintf("[1:v]%s[fg];[0:v][fg]overlay=(W-w)/2:(H-h)/2:shortest=1,setsar=1,fps=%d,trim=duration=%.3f,setpts=PTS-STARTPTS[v]",
					effectFilter, fps, durationSec)

				cmdArgs := []string{
					"-y",
					"-loop", "1", "-framerate", fpsStr, "-t", fmt.Sprintf("%.3f", durationSec), "-i", bgPrepPath,
				}
				if useLoop {
					cmdArgs = append(cmdArgs, "-loop", "1", "-framerate", fpsStr, "-t", fmt.Sprintf("%.3f", durationSec))
				}
				cmdArgs = append(cmdArgs, "-i", fgPrepPath)
				cmdArgs = append(cmdArgs, "-f", "lavfi", "-t", fmt.Sprintf("%.3f", durationSec), "-i", "anullsrc=r=44100:cl=stereo")
				cmdArgs = append(cmdArgs, "-filter_complex", filterGraph)
				cmdArgs = append(cmdArgs, "-map", "[v]", "-map", "2:a")
				cmdArgs = append(cmdArgs, "-c:v", "libx264", "-preset", "ultrafast", "-crf", "16", "-bf", "0")
				if isStatic {
					cmdArgs = append(cmdArgs, "-tune", "stillimage")
				}
				cmdArgs = append(cmdArgs,
					"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
					"-threads", threads,
					"-r", fpsStr,
					"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2",
					"-pix_fmt", "yuv420p", "-shortest", target,
				)

				_, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", cmdArgs...)
				_ = os.Remove(bgPrepPath)
				_ = os.Remove(fgPrepPath)
				if err != nil {
					return "", fmt.Errorf("製作圖片片段失敗(seg %d): %v", i, err)
				}
			} else {
				// 滿版或純色背景：生成 1 幀合成好背景的靜態底圖
				prepPath := filepath.Join(outDir, fmt.Sprintf("prep_seg_%03d.png", i))
				prepArgs := []string{
					"-y", "-i", seg.Path,
					"-vf", imgPrepFilter,
					"-frames:v", "1",
					prepPath,
				}
				if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", prepArgs...); err != nil {
					return "", fmt.Errorf("預處理圖片底圖失敗(seg %d): %v", i, err)
				}

				effectFilter, useLoop := buildImageEffectFilter(seg.Effect, w, h, fps, durationSec)

				cmdArgs := []string{"-y"}
				if useLoop {
					cmdArgs = append(cmdArgs, "-loop", "1", "-framerate", fpsStr, "-t", fmt.Sprintf("%.3f", durationSec))
				}
				cmdArgs = append(cmdArgs, "-i", prepPath)
				cmdArgs = append(cmdArgs, "-f", "lavfi", "-t", fmt.Sprintf("%.3f", durationSec), "-i", "anullsrc=r=44100:cl=stereo")
				cmdArgs = append(cmdArgs, "-filter_complex", fmt.Sprintf("[0:v]%s[v]", effectFilter))
				cmdArgs = append(cmdArgs, "-map", "[v]", "-map", "1:a")
				cmdArgs = append(cmdArgs, "-c:v", "libx264", "-preset", "ultrafast", "-crf", "16", "-bf", "0")
				if isStatic {
					cmdArgs = append(cmdArgs, "-tune", "stillimage")
				}
				cmdArgs = append(cmdArgs,
					"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
					"-threads", threads,
					"-r", fpsStr,
					"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2",
					"-pix_fmt", "yuv420p", "-shortest", target,
				)

				_, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", cmdArgs...)
				_ = os.Remove(prepPath)
				if err != nil {
					return "", fmt.Errorf("製作圖片片段失敗(seg %d): %v", i, err)
				}
			}
		} else if seg.Mute {
			// 靜音影片：不在 input 端截斷，改於 filter 內 tpad 複製尾幀並 trim 精準鎖定長度
			padDur := durationSec + overlap
			finalVf := fmt.Sprintf("%s,tpad=stop_mode=clone:stop_duration=%.2f,trim=duration=%.3f,setpts=PTS-STARTPTS", vf, padDur, durationSec)
			if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
				"-i", seg.Path,
				"-f", "lavfi", "-t", fmt.Sprintf("%.3f", durationSec), "-i", "anullsrc=r=44100:cl=stereo",
				"-filter_complex", fmt.Sprintf("[0:v]%s[v]", finalVf),
				"-map", "[v]", "-map", "1:a",
				"-c:v", "libx264", "-preset", "ultrafast", "-crf", "16", "-bf", "0",
				"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
				"-threads", threads, "-r", fpsStr,
				"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2",
				"-pix_fmt", "yuv420p", "-shortest", target); err != nil {
				return "", fmt.Errorf("製作影片片段(靜音 seg %d)失敗: %v", i, err)
			}
		} else {
			// 影片(有聲)：不在 input 端截斷，視訊以 tpad+trim 精準對齊，音訊以 apad+atrim 精準對齊
			padDur := durationSec + overlap
			finalVf := fmt.Sprintf("%s,tpad=stop_mode=clone:stop_duration=%.2f,trim=duration=%.3f,setpts=PTS-STARTPTS", vf, padDur, durationSec)
			filterComplex := fmt.Sprintf("[0:v]%s[v];[0:a]volume=%.2f,aformat=sample_rates=44100:channel_layouts=stereo,apad=whole_dur=%.3f,atrim=0:%.3f,asetpts=PTS-STARTPTS[a]",
				finalVf, seg.Volume, durationSec, durationSec)

			if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
				"-i", seg.Path,
				"-filter_complex", filterComplex,
				"-map", "[v]", "-map", "[a]",
				"-c:v", "libx264", "-preset", "ultrafast", "-crf", "16", "-bf", "0",
				"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
				"-threads", threads, "-r", fpsStr,
				"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2",
				"-pix_fmt", "yuv420p", "-shortest", target); err != nil {

				// 若失敗，可能是沒有音軌，嘗試靜音模式重試
				if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
					"-i", seg.Path,
					"-f", "lavfi", "-t", fmt.Sprintf("%.3f", durationSec), "-i", "anullsrc=r=44100:cl=stereo",
					"-filter_complex", fmt.Sprintf("[0:v]%s[v]", finalVf),
					"-map", "[v]", "-map", "1:a",
					"-c:v", "libx264", "-preset", "ultrafast", "-crf", "16", "-bf", "0",
					"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
					"-threads", threads, "-r", fpsStr,
					"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2",
					"-pix_fmt", "yuv420p", "-shortest", target); err != nil {
					return "", fmt.Errorf("製作影片片段失敗(重試靜音 seg %d): %v", i, err)
				}
			}
		}

		// 以視訊流長度（避免 AAC padding 誤差）計算轉場 offset
		actualDur, err := utils.VideoDurationSeconds(target)
		if err != nil {
			log.Warn().Err(err).Str("file", target).Msg("無法取得片段實際視訊長度，使用預估值")
		} else {
			durationSec = actualDur
		}

		segmentFiles = append(segmentFiles, target)
		durations = append(durations, durationSec)

		if onProgress != nil {
			percent := int(float64(i+1) / float64(len(segments)+1) * 100)
			onProgress(percent)
		}
	}

	final := filepath.Join(base, "video.mp4")

	// 2. 合併片段
	if transition == "none" || transition == "" || len(segmentFiles) < 2 {
		// 預設模式使用 concat demuxer (快速)，使用跨平台安全跳脫行格式
		var list []string
		for _, f := range segmentFiles {
			list = append(list, utils.FormatConcatFileLine(f))
		}
		concatFile := filepath.Join(outDir, "list.txt")
		_ = os.WriteFile(concatFile, []byte(strings.Join(list, "\n")), 0o644)

		if _, err := utils.RunCmdTimeoutContext(ctx, 2*time.Minute, "ffmpeg", "-y", "-f", "concat", "-safe", "0", "-i", concatFile, "-c", "copy", final); err != nil {
			return "", fmt.Errorf("合併片段失敗: %v", err)
		}
	} else {
		// 轉場模式使用統一 time_base 與 PTS 的 xfade + acrossfade 串接
		filterComplex := buildTransitionFilterComplex(durations, transition, xfadeDur, overlap, fps)

		args := []string{"-y"}
		for _, f := range segmentFiles {
			args = append(args, "-i", f)
		}
		args = append(args, "-filter_complex", filterComplex, "-map", "[outv]", "-map", "[outa]", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "16",
			"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709",
			"-threads", threads, "-r", fpsStr, "-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2", "-pix_fmt", "yuv420p", final)

		log.Debug().Interface("args", args).Msg("Transition FFmpeg Args")

		if out, err := utils.RunCmdTimeoutContext(ctx, 10*time.Minute, "ffmpeg", args...); err != nil {
			return "", fmt.Errorf("轉場合併失敗: %v, Output: %s", err, out)
		}
	}

	return final, nil
}

// resolveRenderFont 僅於內部渲染時對應常見字型別名至 Debian fontconfig 名稱，不修改原始請求紀錄
func resolveRenderFont(font string) string {
	switch strings.TrimSpace(strings.ToLower(font)) {
	case "notosanstc", "noto sans tc":
		return "Noto Sans CJK TC"
	default:
		return font
	}
}

// escapeASSText 安全跳脫 ASS 對話文字中的大括號與反斜線，避免 libass 將其誤判為特效標籤而吞字
func escapeASSText(text string) string {
	r := strings.NewReplacer(
		`\`, "＼",
		"{", "｛",
		"}", "｝",
	)
	return r.Replace(text)
}

// BuildASS 依樣式產生字幕檔，並處理高度自動放大
func BuildASS(base string, style job.SubtitleStyle, segments []SubtitleLine, resolution string) (string, job.SubtitleStyle, error) {
	resX, resY := 1080, 1920
	if style.Font == "" {
		style.Font = "Noto Sans CJK TC"
	}
	if style.Color == "" {
		style.Color = "FFFFFF"
	}
	// 解析度優先使用 request，次之環境變數 VIDEO_RESOLUTION
	if resolution == "" {
		resolution = os.Getenv("VIDEO_RESOLUTION")
	}
	if resolution != "" {
		if p := strings.Split(resolution, "x"); len(p) == 2 {
			if w, err := strconv.Atoi(p[0]); err == nil {
				resX = w
			}
			if h, err := strconv.Atoi(p[1]); err == nil {
				resY = h
			}
		}
	}
	// 處理預設值與在線設定修正
	if style.Size <= 0 {
		style.Size = 48
	} else if style.Size < 24 {
		// 若傳入小於 24 的字號（舊有 288p 相對畫布座標系），自動按當前 resY 等比例換算至真實像素
		style.Size = int(float64(style.Size) * (float64(resY) / 288.0))
		if style.Size < 40 {
			style.Size = 40
		}
	}
	if style.YOffset <= 0 {
		if resY >= 1200 {
			style.YOffset = 80
		} else if resY >= 720 {
			style.YOffset = 60
		} else {
			style.YOffset = 40
		}
	}
	color := strings.TrimPrefix(style.Color, "#")
	if len(color) == 6 {
		r := color[0:2]
		g := color[2:4]
		b := color[4:6]
		color = "00" + b + g + r // AA + BBGGRR
	}

	outlineColor := strings.TrimPrefix(style.OutlineColor, "#")
	if len(outlineColor) == 6 {
		r := outlineColor[0:2]
		g := outlineColor[2:4]
		b := outlineColor[4:6]
		outlineColor = "00" + b + g + r // AA + BBGGRR
	} else {
		outlineColor = "00000000"
	}

	// 計算動態 5% 安全邊距
	margin := int(float64(resX) * 0.05)
	if margin < 30 {
		margin = 30
	}

	// 僅於渲染時映射常見字型別名，保留 style.Font 原始紀錄
	renderFont := resolveRenderFont(style.Font)
	// 支援明確傳入 outline_width: 0 無描邊，未指定時使用 0.1 預設值
	outlineWidth := style.EffectiveOutlineWidth(0.1)
	// 粗體白字搭粗描邊時智慧微開字距，避免筆畫黏連
	spacing := 0.0
	if outlineWidth > 0 {
		spacing = math.Max(1.0, math.Min(3.5, outlineWidth*0.3))
	}

	var b strings.Builder
	b.WriteString("[Script Info]\n")
	b.WriteString("ScriptType: v4.00+\n")
	b.WriteString(fmt.Sprintf("PlayResX: %d\n", resX))
	b.WriteString(fmt.Sprintf("PlayResY: %d\n", resY))
	b.WriteString("WrapStyle: 2\n")
	b.WriteString("ScaledBorderAndShadow: yes\n")
	b.WriteString("[V4+ Styles]\n")
	b.WriteString("Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n")
	// Bold=-1（粗體飽滿撐起描邊），Spacing 智慧微開，BackColour=&H88000000（柔和半透明陰影），Shadow=2.0，Alignment=2（底部中央）
	b.WriteString(fmt.Sprintf("Style: Default,%s,%d,&H%s,&H00FFFFFF,&H%s,&H88000000,-1,0,0,0,100,100,%.1f,0,1,%.1f,2.0,2,%d,%d,%d,1\n", renderFont, style.Size, color, outlineColor, spacing, outlineWidth, margin, margin, style.YOffset))
	b.WriteString("[Events]\n")
	b.WriteString("Format: Layer, Start, End, Style, Text\n")
	for _, seg := range segments {
		start := formatASSTime(seg.Start)
		end := formatASSTime(seg.End)

		// 自動換行邏輯：計算畫布最大容納加權字數，確保大字體時不超出邊界
		text := seg.Text
		maxLineWidth := float64(style.MaxLineWidth)
		fitCount := float64(resX) * 0.90 / float64(style.Size)
		if fitCount < 2.0 {
			fitCount = 2.0
		}

		if maxLineWidth <= 0 || maxLineWidth > fitCount {
			maxLineWidth = fitCount
		}
		text = wrapText(text, maxLineWidth)

		// 安全跳脫 ASS 特效字元（須在將換行符轉為 \N 與加上淡入淡出標籤之前處理）
		text = escapeASSText(text)
		// 替換換行符為 ASS 格式
		text = strings.ReplaceAll(text, "\n", "\\N")

		// 原生微淡入淡出標籤：短句 (<300ms) 按比例縮小，避免整句隱形
		fadeIn, fadeOut := 70, 50
		if segDur := seg.End - seg.Start; segDur > 0 && segDur < 300 {
			fadeIn = segDur * 70 / 300
			fadeOut = segDur * 50 / 300
		}
		b.WriteString(fmt.Sprintf("Dialogue: 0,%s,%s,Default,{\\fad(%d,%d)}%s\n", start, end, fadeIn, fadeOut, text))
	}

	content := b.String()
	log.Debug().Str("content", content).Msg("Generated ASS Content")

	path := filepath.Join(base, "subtitle.ass")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", style, err
	}
	return path, style, nil
}

// runeWidth 計算單個字元的視覺加權寬度 (全形/中文=1.0, 半形/英數=0.4, 半形空格=0.25)
func runeWidth(r rune) float64 {
	if r == ' ' {
		return 0.25
	}
	if r >= 0x21 && r <= 0x7E {
		return 0.4
	}
	if r < 0x20 {
		return 0.25
	}
	return 1.0
}

// getWeightedWidth 計算字串總加權寬度
func getWeightedWidth(text string) float64 {
	var total float64
	for _, r := range []rune(text) {
		total += runeWidth(r)
	}
	return total
}

// wrapText 將文本按照最大加權寬度自動換行 (支援加權寬度與雙行平衡)
func wrapText(text string, maxLineWidth float64) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	totalWidth := getWeightedWidth(text)

	if totalWidth <= maxLineWidth {
		return text
	}

	// 情況一：文字適合作雙行長度平衡 (Balanced Line Wrapping)
	// 當總加權長度在 maxLineWidth ~ 2 * maxLineWidth 之間時，嘗試在中間尋找最均衡的切分點
	if totalWidth <= maxLineWidth*2.0 {
		targetWidth := totalWidth / 2.0
		bestIdx := -1
		bestDiff := 999.0

		var currentWidth float64
		for idx := 1; idx < len(runes); idx++ {
			currentWidth += runeWidth(runes[idx-1])
			prev := runes[idx-1]
			curr := runes[idx]

			if !isSafeSplitPoint(prev, curr) {
				continue
			}

			leftWidth := currentWidth
			rightWidth := getWeightedWidth(string(runes[idx:]))

			// 兩行加權長度皆不能超過上限 maxLineWidth
			if leftWidth <= maxLineWidth && rightWidth <= maxLineWidth {
				diff := math.Abs(leftWidth-rightWidth) + math.Abs(leftWidth-targetWidth)
				// 優先考慮目標接近平分 (targetWidth) 的切分點
				if diff < bestDiff {
					bestDiff = diff
					bestIdx = idx
				}
			}
		}

		if bestIdx != -1 {
			line1 := strings.TrimSpace(string(runes[:bestIdx]))
			line2 := strings.TrimSpace(string(runes[bestIdx:]))
			return line1 + "\n" + line2
		}
	}

	// 情況二：逐行填滿切分 (長文字或雙行平衡尋找失敗時)
	var lines []string
	for i := 0; i < len(runes); {
		remaining := string(runes[i:])
		if getWeightedWidth(remaining) <= maxLineWidth {
			lines = append(lines, strings.TrimSpace(remaining))
			break
		}

		// 在 maxLineWidth 範圍內尋找最佳 Safe Split 位置
		bestSplit := 1
		var accumWidth float64
		for j := 1; j <= len(runes)-i; j++ {
			w := runeWidth(runes[i+j-1])
			if accumWidth+w > maxLineWidth {
				break
			}
			accumWidth += w

			idx := i + j
			if idx < len(runes) {
				prev := runes[idx-1]
				curr := runes[idx]
				if isSafeSplitPoint(prev, curr) {
					bestSplit = j
				}
			} else {
				bestSplit = j
			}
		}

		lineContent := strings.TrimSpace(string(runes[i : i+bestSplit]))
		if lineContent != "" {
			lines = append(lines, lineContent)
		}

		i += bestSplit
		for i < len(runes) && runes[i] == ' ' {
			i++
		}
	}

	return strings.Join(lines, "\n")
}

// isSafeSplitPoint 判斷在 prev 與 curr 之間切分是否安全（不破壞英文單字/數字完整性且符合避頭點規則）
func isSafeSplitPoint(prev, curr rune) bool {
	// 1. 英文/數字中間切斷是不安全的 (例如 Cat 切成 C-at)
	isPrevAlphaNum := (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9')
	isCurrAlphaNum := (curr >= 'a' && curr <= 'z') || (curr >= 'A' && curr <= 'Z') || (curr >= '0' && curr <= '9')
	if isPrevAlphaNum && isCurrAlphaNum {
		return false
	}

	// 2. 避頭點 (不應該出現在行首的符號)
	if strings.ContainsRune("，。？！、；：」』）!,.:;?)]}%％℃°", curr) {
		return false
	}

	return true
}

func formatASSTime(ms int) string {
	h := ms / 3600000
	ms = ms % 3600000
	m := ms / 60000
	ms = ms % 60000
	s := ms / 1000
	cs := (ms % 1000) / 10
	return fmt.Sprintf("%01d:%02d:%02d.%02d", h, m, s, cs)
}

// GeneratePreviewImage 產生字幕預覽圖
func GeneratePreviewImage(base string, style job.SubtitleStyle, text string, bgColor string, resolution string) (string, error) {
	// 建立臨時目錄
	tmpDir := filepath.Join(base, "preview")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", err
	}

	// 預設解析度
	if resolution == "" {
		resolution = "1080x1920"
	}

	// 產生 ASS 檔案
	// 為了預覽，只需建立一個只包含該話的 segments
	segments := []SubtitleLine{
		{Start: 0, End: 5000, Text: text},
	}

	// 使用 BuildASS 產生 ASS 檔案
	assPath, _, err := BuildASS(tmpDir, style, segments, resolution)
	if err != nil {
		return "", err
	}
	defer os.Remove(assPath) // 確保刪除臨時字幕檔
	// 輸出圖片路徑
	outPath := filepath.Join(tmpDir, fmt.Sprintf("preview_%d.png", time.Now().UnixNano()))

	// 處理背景顏色
	if bgColor == "" {
		bgColor = "black@0.0" // 預設透明/黑色
	} else {
		// 統一使用 FormatFFmpegColor 轉為 0xRRGGBB 並加上不透明度 @1.0
		bgColor = FormatFFmpegColor(bgColor) + "@1.0"
	}

	// 使用 ffmpeg 產生預覽圖：
	// 因 BuildASS 帶有 {\fad(70,50)} 微淡入效果，t=0.00s 為全透明；
	// 背景延長至 d=0.5 並於輸出端 -ss 0.25 擷取淡入完成後的清晰中段幀
	vf := fmt.Sprintf("ass='%s'", utils.EscapeFFmpegFilterPath(assPath))

	_, err = utils.RunCmd("ffmpeg", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%s:d=0.5", bgColor, resolution),
		"-vf", vf,
		"-ss", "0.25",
		"-frames:v", "1",
		"-f", "image2", outPath)

	if err != nil {
		return "", fmt.Errorf("ffmpeg 預覽失敗: %v", err)
	}

	return outPath, nil
}

// calcProgressBarSize 依據影片短邊解析度自適應計算進度條圖示大小（約短邊 11%，夾於 64~140px）
func calcProgressBarSize(vw, vh int) int {
	if vw <= 0 || vh <= 0 {
		return 120
	}
	shortSide := vw
	if vh < shortSide {
		shortSide = vh
	}
	barSize := int(math.Round(float64(shortSide) * 0.11))
	if barSize < 64 {
		return 64
	}
	if barSize > 140 {
		return 140
	}
	return barSize
}

// BuildProgressBarFilter 構建進度條 overlay filter 與 FFmpeg 參數 (D5)
func BuildProgressBarFilter(progressBarInput string, direction string, finalDuration float64, videoPath string, videoFilter string) (args []string, pbarFilter string) {
	if progressBarInput == "" {
		return []string{"-y", "-i", videoPath}, fmt.Sprintf("[0:v]%s", videoFilter)
	}
	loopOpt1, loopOpt2 := "-loop", "1"
	if strings.ToLower(filepath.Ext(progressBarInput)) == ".gif" {
		loopOpt1, loopOpt2 = "-ignore_loop", "0"
	}
	args = []string{"-y", "-i", videoPath, loopOpt1, loopOpt2, "-i", progressBarInput}

	xExpr, yExpr := "0", "0"
	switch direction {
	case "top":
		xExpr = fmt.Sprintf("(t/%.3f)*(W-w)", finalDuration)
		yExpr = "0"
	case "bottom":
		xExpr = fmt.Sprintf("(t/%.3f)*(W-w)", finalDuration)
		yExpr = "H-h"
	case "left":
		xExpr = "0"
		yExpr = fmt.Sprintf("(t/%.3f)*(H-h)", finalDuration)
	case "right":
		xExpr = "W-w"
		yExpr = fmt.Sprintf("(t/%.3f)*(H-h)", finalDuration)
	}

	barSize := 120
	if vw, vh, err := utils.ImageDimensions(videoPath); err == nil {
		barSize = calcProgressBarSize(vw, vh)
	}

	vsubName := "[0:v]"
	var filterParts []string
	if videoFilter != "" {
		filterParts = append(filterParts, fmt.Sprintf("[0:v]%s[vsub]", videoFilter))
		vsubName = "[vsub]"
	}
	filterParts = append(filterParts, fmt.Sprintf("[1:v]format=rgba,scale=%d:%d:force_original_aspect_ratio=decrease[pbar]", barSize, barSize))
	filterParts = append(filterParts, fmt.Sprintf("%s[pbar]overlay=%s:%s:shortest=1", vsubName, xExpr, yExpr))
	pbarFilter = strings.Join(filterParts, ";")

	return args, pbarFilter
}
