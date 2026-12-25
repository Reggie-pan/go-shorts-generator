package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
	"github.com/Reggie-pan/go-shorts-generator/internal/utils"
	"github.com/rs/zerolog/log"
)

// coverVoiceFilter 封面語音防吃字修剪與響度對齊濾鏡鏈（與主影片人聲鏈一致，相容 FFmpeg 4.3）
const coverVoiceFilter = "silenceremove=start_periods=1:start_duration=0:start_threshold=-55dB:detection=peak,afade=t=in:d=0.012,areverse,silenceremove=start_periods=1:start_duration=0:start_threshold=-55dB:detection=peak,afade=t=in:d=0.012,areverse,highpass=f=80,acompressor=threshold=0.1:ratio=2.5:attack=8:release=120:makeup=1.4,loudnorm=I=-15:TP=-1.5:LRA=11,alimiter=limit=0.89:attack=5:release=50:level=false"

// GenerateCoverVideo 生成封面影片片段（預設 30 FPS）
// - ctx: Context
// - base: 工作目錄
// - coverStyle: 封面樣式設定
// - subtitleStyle: 字幕樣式（標題未設定的欄位將逐欄 fallback 至此）
// - resolution: 影片解析度
// - voicePath: 標題語音檔路徑（若無語音則傳空字串）
// - duration: 封面時長（秒）
// - threads: FFmpeg 執行緒數
// 返回封面影片路徑
func GenerateCoverVideo(ctx context.Context, base string, coverStyle job.CoverStyle, subtitleStyle job.SubtitleStyle, resolution string, voicePath string, duration float64, threads string) (string, error) {
	return GenerateCoverVideoWithFPS(ctx, base, coverStyle, subtitleStyle, resolution, 30, voicePath, duration, threads)
}

// GenerateCoverVideoWithFPS 依指定 FPS 生成封面影片片段
// 輸出規格對齊主影片（setsar=1,fps=<fps>, -r <fps>, libx264 veryfast crf 21 yuv420p, aac 128k 44100Hz stereo），
// 使主流程可直接 concat -c copy 無須二次重編碼。
func GenerateCoverVideoWithFPS(ctx context.Context, base string, coverStyle job.CoverStyle, subtitleStyle job.SubtitleStyle, resolution string, fps int, voicePath string, duration float64, threads string) (string, error) {
	if fps <= 0 {
		fps = 30
	}

	coverDir := filepath.Join(base, "cover")
	if err := os.MkdirAll(coverDir, 0o755); err != nil {
		return "", err
	}

	// 解析解析度
	w, h := 1080, 1920
	if parts := strings.Split(resolution, "x"); len(parts) == 2 {
		if v, err := strconv.Atoi(parts[0]); err == nil && v > 0 {
			w = v
		}
		if v, err := strconv.Atoi(parts[1]); err == nil && v > 0 {
			h = v
		}
	}

	// 1. 生成背景（單幀 PNG，減輕 DS920+ CPU 負載）
	bgPath := filepath.Join(coverDir, "background.png")
	if err := generateBackground(ctx, bgPath, coverStyle, w, h); err != nil {
		return "", fmt.Errorf("生成封面背景失敗: %v", err)
	}

	// 2. 建立封面影片
	coverOutput := filepath.Join(coverDir, "cover.mp4")

	// 逐欄位獨立 fallback，保留 titleStyle 私有欄位（例如 outline_width 是否明確傳入 0）
	titleStyle := resolveTitleStyle(coverStyle.TitleStyle, subtitleStyle)
	titleFilter := buildTitleFilter(coverStyle.Title, titleStyle, w, h)

	// 組合視訊濾鏡：空標題時跳過 drawtext，統一加上 setsar=1 與 fps 對齊
	var filterComplex string
	if titleFilter == "" {
		filterComplex = fmt.Sprintf("[0:v]setsar=1,fps=%d[vout]", fps)
	} else {
		filterComplex = fmt.Sprintf("[0:v]%s,setsar=1,fps=%d[vout]", titleFilter, fps)
	}

	extendDur := coverStyle.ExtendDuration
	if extendDur < 0 {
		extendDur = 0
	}

	// 設定 2 分鐘 timeout
	timeout := 2 * time.Minute
	fpsStr := strconv.Itoa(fps)
	gopStr := strconv.Itoa(fps * 2)

	if voicePath != "" {
		// 有語音：先套用與主影片一致的人聲防吃字修剪與響度對齊鏈，失敗時安全降級回原始轉檔
		processedVoice := filepath.Join(coverDir, "voice_processed.wav")
		if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
			"-i", voicePath,
			"-af", coverVoiceFilter,
			"-c:a", "pcm_s16le", "-ar", "44100", "-ac", "2",
			processedVoice); err != nil {
			log.Warn().Err(err).Msg("封面語音濾鏡處理失敗，降級回原始轉檔")
			if _, err2 := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
				"-i", voicePath,
				"-c:a", "pcm_s16le", "-ar", "44100", "-ac", "2",
				processedVoice); err2 != nil {
				return "", fmt.Errorf("處理封面語音失敗: %v", err2)
			}
		}

		// 取得語音時長
		voiceDur, err := utils.AudioDurationSeconds(processedVoice)
		if err != nil {
			log.Warn().Err(err).Msg("無法取得封面語音時長，使用預設時長")
			voiceDur = duration
		}

		totalDur := voiceDur + extendDur

		// 如果有延長時長，需要在語音後加入靜音
		if extendDur > 0 {
			silencePath := filepath.Join(coverDir, "extend_silence.wav")
			if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
				"-f", "lavfi", "-t", fmt.Sprintf("%.2f", extendDur), "-i", "anullsrc=r=44100:cl=stereo",
				"-c:a", "pcm_s16le",
				silencePath); err != nil {
				log.Warn().Err(err).Msg("生成延長靜音失敗")
			} else {
				mergedVoicePath := filepath.Join(coverDir, "voice_merged.wav")
				concatListPath := filepath.Join(coverDir, "voice_concat.txt")
				concatContent := fmt.Sprintf("%s\n%s\n", utils.FormatConcatFileLine(processedVoice), utils.FormatConcatFileLine(silencePath))
				if err := os.WriteFile(concatListPath, []byte(concatContent), 0o644); err == nil {
					if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
						"-f", "concat", "-safe", "0", "-i", concatListPath,
						"-c:a", "pcm_s16le", "-ar", "44100", "-ac", "2",
						mergedVoicePath); err == nil {
						processedVoice = mergedVoicePath
					}
				}
			}
		}

		// 生成封面影片
		if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
			"-loop", "1", "-t", fmt.Sprintf("%.2f", totalDur), "-i", bgPath,
			"-i", processedVoice,
			"-filter_complex", filterComplex,
			"-map", "[vout]", "-map", "1:a",
			"-r", fpsStr,
			"-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-g", gopStr, "-pix_fmt", "yuv420p",
			"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-threads", threads,
			"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2", "-movflags", "+faststart", "-shortest",
			coverOutput); err != nil {
			return "", fmt.Errorf("生成封面影片失敗: %v", err)
		}
	} else {
		// 無語音（含 TitleVoice=false 或語音失敗降級）：使用靜音，總時長為 duration + extendDur
		totalDur := duration + extendDur
		if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
			"-loop", "1", "-t", fmt.Sprintf("%.2f", totalDur), "-i", bgPath,
			"-f", "lavfi", "-t", fmt.Sprintf("%.2f", totalDur), "-i", "anullsrc=r=44100:cl=stereo",
			"-filter_complex", filterComplex,
			"-map", "[vout]", "-map", "1:a",
			"-r", fpsStr,
			"-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-g", gopStr, "-pix_fmt", "yuv420p",
			"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-threads", threads,
			"-c:a", "aac", "-b:a", "128k", "-ar", "44100", "-ac", "2", "-movflags", "+faststart", "-shortest",
			coverOutput); err != nil {
			return "", fmt.Errorf("生成封面影片失敗: %v", err)
		}
	}

	return coverOutput, nil
}

// generateBackground 根據設定生成背景圖片
func generateBackground(ctx context.Context, outputPath string, coverStyle job.CoverStyle, w, h int) error {
	timeout := 1 * time.Minute

	if coverStyle.BackgroundType == "image" {
		// 使用用戶圖片
		imgPath := coverStyle.BackgroundImage

		// 如果是 URL，先下載 (P2: 改用 Go 原生下載取代外部 curl 進程)
		if strings.HasPrefix(imgPath, "http://") || strings.HasPrefix(imgPath, "https://") {
			downloadPath := strings.TrimSuffix(outputPath, ".png") + "_download.jpg"
			if err := utils.DownloadFile(imgPath, downloadPath); err != nil {
				return fmt.Errorf("下載背景圖片失敗: %w", err)
			}
			imgPath = downloadPath
		}

		// 縮放到目標尺寸（含選用模糊與溫和壓暗，確保亮色圖片上白色標題清晰可讀）
		vf := buildImageBackgroundFilter(w, h, coverStyle.BackgroundBlur)

		if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
			"-i", imgPath,
			"-vf", vf,
			"-frames:v", "1",
			outputPath); err != nil {
			return fmt.Errorf("處理背景圖片失敗: %v", err)
		}
		return nil
	}

	if coverStyle.BackgroundType == "solid" {
		bgColor := "FF6B9D"
		if len(coverStyle.GradientColors) > 0 && strings.TrimSpace(coverStyle.GradientColors[0]) != "" {
			bgColor = strings.TrimPrefix(strings.TrimSpace(coverStyle.GradientColors[0]), "#")
		}
		return generateSolidBackground(ctx, timeout, outputPath, bgColor, w, h, coverStyle.BackgroundBlur, "boxblur=20:5")
	}

	// 漸層背景 (gradient)
	colors := normalizeGradientColors(coverStyle.GradientColors)
	if len(colors) == 0 {
		colors = []string{"FF6B9D", "FFE66D", "4ECDC4"}
	}

	// 若僅有 1 色則退化為純色背景
	if len(colors) == 1 {
		return generateSolidBackground(ctx, timeout, outputPath, colors[0], w, h, coverStyle.BackgroundBlur, "boxblur=20:5")
	}

	// 使用 geq 單幀 PNG 依 Y 軸分段線性插值產生多色漸層（相容 FFmpeg 4.3）
	geqFilter := buildGradientGeqFilter(colors, h)
	vf := fmt.Sprintf("color=c=black:s=%dx%d:d=0.1,%s,setsar=1", w, h, geqFilter)
	if coverStyle.BackgroundBlur {
		vf += ",boxblur=10:3"
	}

	if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
		"-f", "lavfi", "-i", vf,
		"-frames:v", "1",
		outputPath); err != nil {
		// 降級使用純色
		log.Warn().Err(err).Msg("漸層生成失敗，降級使用純色背景")
		return generateSolidBackground(ctx, timeout, outputPath, colors[0], w, h, coverStyle.BackgroundBlur, "boxblur=20:5")
	}

	return nil
}

// buildImageBackgroundFilter 建立封面圖片背景預處理濾鏡
// 於縮放裁切（及選用模糊）後加上溫和壓暗 eq=brightness=-0.12:saturation=0.92，提升亮色圖片上的標題可讀性。
func buildImageBackgroundFilter(w, h int, blur bool) string {
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,setsar=1", w, h, w, h)
	if blur {
		vf += ",boxblur=20:5"
	}
	vf += ",eq=brightness=-0.12:saturation=0.92"
	return vf
}

// generateSolidBackground 生成純色背景單幀 PNG
func generateSolidBackground(ctx context.Context, timeout time.Duration, outputPath, bgColor string, w, h int, blur bool, blurFilter string) error {
	vf := fmt.Sprintf("color=c=0x%s:s=%dx%d:d=0.1,setsar=1", bgColor, w, h)
	if blur {
		vf += "," + blurFilter
	}
	if _, err := utils.RunCmdTimeoutContext(ctx, timeout, "ffmpeg", "-y",
		"-f", "lavfi", "-i", vf,
		"-frames:v", "1",
		outputPath); err != nil {
		return fmt.Errorf("生成純色背景失敗: %v", err)
	}
	return nil
}

// normalizeGradientColors 去除空白與前導 # 並過濾空字串
func normalizeGradientColors(colors []string) []string {
	result := make([]string, 0, len(colors))
	for _, c := range colors {
		c = strings.TrimPrefix(strings.TrimSpace(c), "#")
		if c != "" {
			result = append(result, c)
		}
	}
	return result
}

// buildGradientGeqFilter 依 Y 軸產生多色（N>=2）分段線性插值 geq 濾鏡表達式（相容 FFmpeg 4.3）
func buildGradientGeqFilter(colors []string, h int) string {
	norm := normalizeGradientColors(colors)
	if len(norm) == 0 {
		norm = []string{"FF6B9D", "FFE66D", "4ECDC4"}
	}
	if len(norm) == 1 {
		r, g, b := parseHexColor(norm[0])
		return fmt.Sprintf("geq=r='%d':g='%d':b='%d'", r, g, b)
	}

	rs := make([]int, len(norm))
	gs := make([]int, len(norm))
	bs := make([]int, len(norm))
	for i, hex := range norm {
		rs[i], gs[i], bs[i] = parseHexColor(hex)
	}

	rExpr := buildChannelGradientExpr(rs, h)
	gExpr := buildChannelGradientExpr(gs, h)
	bExpr := buildChannelGradientExpr(bs, h)
	return fmt.Sprintf("geq=r='%s':g='%s':b='%s'", rExpr, gExpr, bExpr)
}

// buildChannelGradientExpr 產生單一色彩通道沿 Y 軸的分段線性插值表達式
func buildChannelGradientExpr(values []int, h int) string {
	if len(values) == 0 {
		return "0"
	}
	if len(values) == 1 {
		return strconv.Itoa(values[0])
	}

	// 使用 max(h-1, 1) 讓最頂端精確等於 values[0]，最底端精確等於 values[len-1] 且避免除零
	maxY := h - 1
	if maxY < 1 {
		maxY = 1
	}

	segs := len(values) - 1
	segExpr := func(i int) string {
		c0, c1 := values[i], values[i+1]
		if c0 == c1 {
			return strconv.Itoa(c0)
		}
		y0 := float64(i) * float64(maxY) / float64(segs)
		y1 := float64(i+1) * float64(maxY) / float64(segs)
		segH := y1 - y0
		if segH <= 0 {
			return strconv.Itoa(c1)
		}
		if i == 0 {
			return fmt.Sprintf("%d+(Y/%.2f)*(%d)", c0, segH, c1-c0)
		}
		return fmt.Sprintf("%d+((Y-%.2f)/%.2f)*(%d)", c0, y0, segH, c1-c0)
	}

	// 由最後一段往回組合嵌套 if(lt(Y,split), seg, next)
	expr := segExpr(segs - 1)
	for i := segs - 2; i >= 0; i-- {
		split := float64(i+1) * float64(maxY) / float64(segs)
		expr = fmt.Sprintf("if(lt(Y,%.2f),%s,%s)", split, segExpr(i), expr)
	}
	return expr
}

// parseHexColor 解析十六進位顏色為 RGB
func parseHexColor(hex string) (int, int, int) {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) != 6 {
		return 255, 107, 157 // 預設粉紅色
	}
	r, _ := strconv.ParseInt(hex[0:2], 16, 64)
	g, _ := strconv.ParseInt(hex[2:4], 16, 64)
	b, _ := strconv.ParseInt(hex[4:6], 16, 64)
	return int(r), int(g), int(b)
}

// resolveTitleStyle 逐欄位獨立 fallback 標題樣式，避免未設定 Size 時整包覆蓋已設定的其他屬性
func resolveTitleStyle(titleStyle, subtitleStyle job.SubtitleStyle) job.SubtitleStyle {
	resolved := titleStyle

	if strings.TrimSpace(resolved.Font) == "" {
		resolved.Font = subtitleStyle.Font
	}
	if strings.TrimSpace(resolved.Color) == "" {
		resolved.Color = subtitleStyle.Color
	}
	if strings.TrimSpace(resolved.OutlineColor) == "" {
		resolved.OutlineColor = subtitleStyle.OutlineColor
	}
	if resolved.Size <= 0 {
		if subtitleStyle.Size > 0 {
			resolved.Size = int(float64(subtitleStyle.Size) * 1.5)
		} else {
			resolved.Size = 72
		}
	}
	return resolved
}

// resolveFontName 僅於內部渲染對應 Debian fontconfig 常見字型別名，不修改請求紀錄
func resolveFontName(font string) string {
	trimmed := strings.TrimSpace(font)
	if trimmed == "" {
		return "Noto Sans CJK TC"
	}
	normalized := strings.ToLower(trimmed)
	normalized = strings.ReplaceAll(normalized, " ", "")
	normalized = strings.ReplaceAll(normalized, "-", "")
	normalized = strings.ReplaceAll(normalized, "_", "")
	if normalized == "notosanstc" || normalized == "notosanscjktc" {
		return "Noto Sans CJK TC"
	}
	return trimmed
}

// buildTitleFilter 建立標題文字濾鏡 (支援多行每行皆置中對齊)
// 若標題去除空白後為空字串，則回傳空字串以跳過 drawtext 濾鏡。
func buildTitleFilter(title string, style job.SubtitleStyle, w, h int) string {
	if strings.TrimSpace(title) == "" {
		return ""
	}

	// 處理字型（對應 Debian fontconfig 名稱）
	font := resolveFontName(style.Font)

	// 處理文字顏色
	color := strings.TrimPrefix(strings.TrimSpace(style.Color), "#")
	if color == "" {
		color = "FFFFFF"
	} else if len(color) < 6 {
		color = strings.Repeat("0", 6-len(color)) + color
	}

	// 處理描邊顏色
	outlineColor := strings.TrimPrefix(strings.TrimSpace(style.OutlineColor), "#")
	if outlineColor == "" {
		outlineColor = "000000"
	} else if len(outlineColor) < 6 {
		outlineColor = strings.Repeat("0", 6-len(outlineColor)) + outlineColor
	}

	// 處理字型大小
	fontSize := style.Size
	if fontSize <= 0 {
		fontSize = 72
	}

	// 處理描邊寬度（支援明確傳入 outline_width: 0 時無描邊）
	outlineWidth := style.EffectiveOutlineWidth(2)

	// 計算自動換行寬度
	maxLineWidth := float64(style.MaxLineWidth)
	fitCount := float64(w) * 0.90 / float64(fontSize)
	if fitCount < 2.0 {
		fitCount = 2.0
	}

	if maxLineWidth <= 0 || maxLineWidth > fitCount {
		maxLineWidth = fitCount
	}

	// 進行文字換行並切分行
	wrappedTitle := wrapText(title, maxLineWidth)
	lines := strings.Split(wrappedTitle, "\n")

	lineCount := len(lines)
	lineSpacing := int(float64(fontSize) * 0.15)
	if lineSpacing < 10 {
		lineSpacing = 10
	}
	totalH := lineCount*fontSize + (lineCount-1)*lineSpacing

	// 為每行產生獨立的 drawtext 濾鏡，確保每行文字都能獨立水平置中 x=(w-text_w)/2，並支援 y_offset 高度微調
	var filters []string
	for i, lineText := range lines {
		escapedLine := escapeDrawtext(lineText)
		yExpr := fmt.Sprintf("(h-%d)/2+%d", totalH, style.YOffset+i*(fontSize+lineSpacing))
		filter := fmt.Sprintf("drawtext=text='%s':expansion=none:font='%s':fontsize=%d:fontcolor=0x%s:borderw=%.1f:bordercolor=0x%s:shadowcolor=black@0.45:shadowx=2:shadowy=2:alpha='min(1,t/0.25)':x=(w-text_w)/2:y=%s",
			escapedLine, font, fontSize, color, outlineWidth, outlineColor, yExpr)
		filters = append(filters, filter)
	}

	return strings.Join(filters, ",")
}

// escapeDrawtext 跳脫 drawtext 濾鏡中的特殊字元
func escapeDrawtext(text string) string {
	// 跳脫單引號、反斜線、冒號、百分號
	text = strings.ReplaceAll(text, "\\", "\\\\")
	text = strings.ReplaceAll(text, "'", "'\\''")
	text = strings.ReplaceAll(text, ":", "\\:")
	text = strings.ReplaceAll(text, "%", "\\%")
	return text
}
