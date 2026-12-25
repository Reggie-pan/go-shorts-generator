package worker

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/Reggie-pan/go-shorts-generator/internal/ai"
	"github.com/Reggie-pan/go-shorts-generator/internal/config"
	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
	"github.com/Reggie-pan/go-shorts-generator/internal/service/media"
	"github.com/Reggie-pan/go-shorts-generator/internal/service/tts"
	"github.com/Reggie-pan/go-shorts-generator/internal/storage"
	"github.com/Reggie-pan/go-shorts-generator/internal/utils"
)

type Worker struct {
	cfg      *config.Config
	store    *storage.Store
	queue    *Queue
	aiClient *ai.Client
	wg       sync.WaitGroup
}

func NewWorker(cfg *config.Config, store *storage.Store, q *Queue, aiClient *ai.Client) *Worker {
	return &Worker{cfg: cfg, store: store, queue: q, aiClient: aiClient}
}

func (w *Worker) Run(ctx context.Context) {
	for {
		id, err := w.queue.PopWithContext(ctx)
		if err != nil {
			log.Info().Msg("Worker 停止接收新任務")
			return
		}
		w.wg.Add(1)
		w.processJobWithRecovery(ctx, id)
		w.wg.Done()
	}
}

// Wait 優雅關閉等待方法 (D1)
func (w *Worker) Wait(timeout time.Duration) {
	c := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(c)
	}()
	select {
	case <-c:
		log.Info().Msg("Worker 所有運行中任務優雅關閉完成")
	case <-time.After(timeout):
		log.Warn().Msg("Worker 優雅關閉超時，強制關閉")
	}
}

func (w *Worker) processJobWithRecovery(ctx context.Context, id string) {
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("job", id).Msg("Worker 遭遇嚴重 panic 崩潰")
			if rec, err := w.store.GetJob(id); err == nil {
				rec.Status = job.StatusFailed
				rec.ErrorMessage = fmt.Sprintf("系統發生未預期嚴重錯誤 (panic): %v", r)
				rec.Progress = 0
				rec.UpdatedAt = time.Now()
				_ = w.store.UpdateJob(rec)
			}
			w.queue.RemoveCancel(id)
		}
	}()

	if w.queue.IsCanceled(id) {
		w.queue.RemoveCancel(id)
		return
	}
	rec, err := w.store.GetJob(id)
	if err != nil {
		log.Error().Err(err).Str("job", id).Msg("讀取任務失敗")
		return
	}
	rec.Status = job.StatusRunning
	rec.Progress = 5
	rec.UpdatedAt = time.Now()
	_ = w.store.UpdateJob(rec)
	log.Info().Str("job", rec.ID).Msg("開始處理任務")

	// 建立任務專屬 Cancel Context 並註冊至 Queue，以支援執行中即時取消
	jobCtx, cancelJob := context.WithCancel(ctx)
	w.queue.RegisterCancel(id, cancelJob)
	defer func() {
		w.queue.UnregisterCancel(id)
		cancelJob()
	}()

	if err := w.process(jobCtx, rec); err != nil {
		// 如果任務已被標記為取消，則不應該更新為失敗狀態
		if w.queue.IsCanceled(id) || jobCtx.Err() == context.Canceled {
			log.Info().Str("job", id).Msg("任務已被手動取消，跳過失敗狀態更新")
			return
		}
		rec.Status = job.StatusFailed
		rec.ErrorMessage = err.Error()
		rec.Progress = 0
		log.Error().Str("job", rec.ID).Err(err).Msg("任務失敗")
	} else {
		rec.Status = job.StatusSuccess
		rec.Progress = 100
		rec.ResultURL = fmt.Sprintf("/api/v1/jobs/%s/result", rec.ID)
		log.Info().Str("job", rec.ID).Msg("任務處理完成")
	}
	rec.UpdatedAt = time.Now()
	_ = w.store.UpdateJob(rec)
	w.queue.RemoveCancel(id)
}

func (w *Worker) process(ctx context.Context, rec *job.Record) error {
	base := rec.BasePath
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}

	// 追蹤本輪產生的臨時語音片段檔案，以便在退出時清理 (D3)
	var tempFiles []string
	defer func() {
		for _, f := range tempFiles {
			if f != "" {
				_ = os.Remove(f)
			}
		}
	}()

	// D4: 提早將全域暫存區的上傳檔案移入該任務的 materials 目錄下，防止 temp 清理 API 提前刪除
	jobMaterialsDir := filepath.Join(base, "materials")
	_ = os.MkdirAll(jobMaterialsDir, 0o755)
	tmpDir := os.TempDir()
	for i, m := range rec.Request.Materials {
		if m.Source == "upload" && strings.HasPrefix(m.Path, tmpDir) {
			targetPath := filepath.Join(jobMaterialsDir, filepath.Base(m.Path))
			if _, err := os.Stat(m.Path); err == nil {
				if err := os.Rename(m.Path, targetPath); err == nil {
					rec.Request.Materials[i].Path = targetPath
					log.Info().Str("job", rec.ID).Str("from", m.Path).Str("to", targetPath).Msg("將暫存素材搬移到任務專屬目錄")
				} else {
					// 跨分割區時，Rename 會失敗，降級為複製並刪除
					if err := utils.CopyFile(m.Path, targetPath); err == nil {
						rec.Request.Materials[i].Path = targetPath
						_ = os.Remove(m.Path)
						log.Info().Str("job", rec.ID).Str("from", m.Path).Str("to", targetPath).Msg("跨分割區複製暫存素材")
					}
				}
			}
		}
	}

	log.Info().Str("job", rec.ID).Msg("準備素材")
	materials, err := media.PrepareMaterials(base, rec.Request.Materials)
	if err != nil {
		return err
	}
	rec.Progress = 15
	_ = w.store.UpdateJob(rec)

	log.Info().Str("job", rec.ID).Msg("AI 斷句中...")
	var lines []string
	maxLineWidth := rec.Request.SubtitleStyle.MaxLineWidth
	if w.aiClient != nil {
		maxRetries := 3
		for i := 0; i <= maxRetries; i++ {
			lines, err = w.aiClient.SegmentTextContext(ctx, rec.Request.Script, maxLineWidth)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if i < maxRetries {
				log.Warn().Err(err).Int("retry", i+1).Msg("AI 斷句失敗，5秒後重試")
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(5 * time.Second):
				}
			}
		}
	}
	if w.aiClient == nil || err != nil {
		if err != nil {
			log.Error().Err(err).Msg("AI 斷句失敗，降級使用規則斷句")
		} else {
			log.Info().Msg("無 AI 客戶端，使用規則斷句")
		}
		lines = utils.SplitScript(rec.Request.Script, maxLineWidth)
	} else if maxLineWidth > 0 {
		// 若 AI 回傳單句嚴重超長（超過 maxLen * 2），用規則斷句進行二次保底切分
		var checkedLines []string
		for _, seg := range lines {
			if len([]rune(seg)) > maxLineWidth*2 {
				checkedLines = append(checkedLines, utils.SplitScript(seg, maxLineWidth)...)
			} else {
				checkedLines = append(checkedLines, seg)
			}
		}
		lines = checkedLines
	}

	// 依原始腳本對齊標點與停頓，讓字幕乾淨無句尾標點、TTS 保留疑問/感嘆/句號語調
	prosodies := utils.MatchScriptPunctuation(rec.Request.Script, lines)
	displayLines := make([]string, len(prosodies))
	for i, p := range prosodies {
		displayLines[i] = utils.AutoSpacing(p.DisplayText)
	}
	provider, err := tts.GetProvider(rec.Request.TTS.Provider, w.cfg)
	if err != nil {
		return err
	}

	var audioParts []string
	var durations []float64
	log.Info().Str("job", rec.ID).Int("lines", len(prosodies)).Msg("開始 TTS 合成")
	for i, p := range prosodies {
		// 1. 文本清洗 (Sanitization)：使用 TTSText 保留原稿句尾標點供語音產生自然語調
		ttsText := strings.ReplaceAll(p.TTSText, "\n", ", ")
		ttsText = strings.ReplaceAll(ttsText, "\\", "")
		ttsText = strings.ReplaceAll(ttsText, "/", "")
		ttsText = strings.ReplaceAll(ttsText, "*", "")

		path, _, err := provider.Synthesize(ttsText, rec.Request.TTS.Voice, rec.Request.TTS.Locale, rec.Request.TTS.Speed, rec.Request.TTS.Pitch)
		if err != nil {
			return err
		}
		// 收集原始 TTS 暫存檔以供後續清理 (D3)
		tempFiles = append(tempFiles, path)

		// 2. 強制重編碼、柔和修剪與動態句間停頓 (一步完成，省去額外 silence.wav 與 concat I/O)
		trimmedPath := strings.TrimSuffix(path, filepath.Ext(path)) + fmt.Sprintf("_%d_processed.wav", i)
		// 採用柔和門檻 -55dB 避免吃掉氣音字頭與尾音，前後加極短 0.012s 淡入避免切點爆音，尾端直接接上動態停頓
		filter := fmt.Sprintf("silenceremove=start_periods=1:start_duration=0:start_threshold=-55dB:detection=peak,afade=t=in:d=0.012,areverse,silenceremove=start_periods=1:start_duration=0:start_threshold=-55dB:detection=peak,afade=t=in:d=0.012,areverse,apad=pad_dur=%.2f", p.PauseSec)

		if out, err := utils.RunCmdContext(ctx, "ffmpeg", "-y", "-i", path, "-af", filter, "-c:a", "pcm_s16le", "-ar", "24000", "-ac", "1", trimmedPath); err != nil {
			log.Warn().Err(err).Str("output", out).Msg("音訊處理失敗，使用原始檔")
			trimmedPath = path
		} else {
			// 收集 trimmed 後的暫存檔 (D3)
			tempFiles = append(tempFiles, trimmedPath)
		}

		dur, _ := utils.AudioDurationSeconds(trimmedPath)

		// 3. 記錄片段與實際總長度（已含句尾動態停頓）
		audioParts = append(audioParts, trimmedPath)
		durations = append(durations, dur)

		// Update Progress: 15% -> 35%
		// TTS processing usually takes some time, so we update progress here.
		if len(prosodies) > 0 {
			currentProgress := 15 + int(float64(i+1)/float64(len(prosodies))*20)
			if currentProgress > 35 {
				currentProgress = 35
			}
			if currentProgress != rec.Progress {
				rec.Progress = currentProgress
				_ = w.store.UpdateJob(rec)
			}
		}
	}

	rec.Progress = 35
	_ = w.store.UpdateJob(rec)

	concatTxt := filepath.Join(base, "voice_list.txt")
	var list []string
	for _, p := range audioParts {
		list = append(list, utils.FormatConcatFileLine(p))
	}
	_ = os.WriteFile(concatTxt, []byte(strings.Join(list, "\n")), 0o644)

	voiceOut := filepath.Join(base, "voice.wav")
	// 合併語音，使用 copy 模式避免重編碼 (前面已統一格式)
	if out, err := utils.RunCmdContext(ctx, "ffmpeg", "-y", "-f", "concat", "-safe", "0", "-i", concatTxt, "-c:a", "copy", voiceOut); err != nil {
		return fmt.Errorf("合併語音失敗: %v / %s", err, out)
	}

	totalVoiceDur, _ := utils.AudioDurationSeconds(voiceOut)
	log.Info().Str("job", rec.ID).Float64("duration_sec", totalVoiceDur).Msg("語音合併完成")

	var sumDur float64
	for _, d := range durations {
		sumDur += d
	}
	log.Info().Str("job", rec.ID).Float64("sum_durations", sumDur).Float64("total_voice_dur", totalVoiceDur).Msg("時間軸校對")

	scaleFactor := 1.0
	if sumDur > 0 && totalVoiceDur > 0 {
		scaleFactor = totalVoiceDur / sumDur
	}
	log.Info().Str("job", rec.ID).Float64("scale_factor", scaleFactor).Msg("時間軸縮放")

	subs := utils.BuildTimelineFloat(displayLines, durations)
	subLines := []media.SubtitleLine{}
	for _, s := range subs {
		start := int(float64(s.Start) * scaleFactor)
		end := int(float64(s.End) * scaleFactor)
		subLines = append(subLines, media.SubtitleLine{
			Text:  s.Text,
			Start: start,
			End:   end,
		})
	}

	// 自動分配素材時長（使用區域複本避免污染原始請求，並優先吸附至字幕句尾換場）
	// 精湊結尾留白 0.5 秒（與 BuildVideoTimeline 的 hardLimit 一致）
	materialsCopy := make([]job.Material, len(rec.Request.Materials))
	copy(materialsCopy, rec.Request.Materials)
	if rec.Request.AutoDistributeDuration && len(materialsCopy) > 0 {
		targetDuration := totalVoiceDur + 0.5
		materialsCopy = distributeMaterialsBySentences(materialsCopy, subLines, targetDuration)
		log.Info().Str("job", rec.ID).Float64("target_duration", targetDuration).Int("materials_count", len(materialsCopy)).Msg("句點對齊自動分配素材時長")
	}

	subPath, _, err := media.BuildASS(base, rec.Request.SubtitleStyle, subLines, rec.Request.Video.Resolution)
	if err != nil {
		return err
	}
	subPath, _ = filepath.Abs(subPath)

	// 4. 製作影片片段 (MakeSegments)
	// 這裡處理每個素材轉檔、縮放、加黑邊、合併音訊
	segments := media.BuildVideoTimeline(materials, materialsCopy, int(totalVoiceDur*1000))
	log.Debug().Str("job", rec.ID).Str("resolution", rec.Request.Video.Resolution).Msg("製作影片片段")

	videoPath, err := media.MakeSegments(ctx, base, rec.Request.Video.Resolution, rec.Request.Video.FPS, rec.Request.Video.Background, segments, rec.Request.Video.Transition, rec.Request.Video.BlurBackground, w.cfg.FFmpegThreads, func(percent int) {
		// Video Generation: 35% -> 70%
		currentProgress := 35 + int(float64(percent)*0.35)
		if currentProgress > 70 {
			currentProgress = 70
		}
		if currentProgress != rec.Progress {
			rec.Progress = currentProgress
			_ = w.store.UpdateJob(rec)
		}
	})
	if err != nil {
		return fmt.Errorf("製作影片失敗: %v", err)
	}

	rec.Progress = 70
	_ = w.store.UpdateJob(rec)

	// 5. 封面處理 (Cover) - 只生成封面影片，稍後再拼接
	var coverVideoPath string
	if rec.Request.CoverStyle.Enabled {
		log.Info().Str("job", rec.ID).Msg("生成封面...")
		var coverVoicePath string
		var coverDuration float64

		if rec.Request.CoverStyle.TitleVoice && strings.TrimSpace(rec.Request.CoverStyle.Title) != "" {
			// 為標題生成語音
			titleVoicePath, _, err := provider.Synthesize(
				rec.Request.CoverStyle.Title,
				rec.Request.TTS.Voice,
				rec.Request.TTS.Locale,
				rec.Request.TTS.Speed,
				rec.Request.TTS.Pitch,
			)
			if err != nil {
				log.Warn().Err(err).Msg("生成封面標題語音失敗，使用預設時長")
				coverDuration = rec.Request.CoverStyle.Duration
			} else {
				coverVoicePath = titleVoicePath
				tempFiles = append(tempFiles, titleVoicePath) // 收集封面語音暫存檔以供清理 (D3)
				coverDuration, _ = utils.AudioDurationSeconds(titleVoicePath)
			}
		} else {
			if rec.Request.CoverStyle.TitleVoice {
				log.Warn().Str("job", rec.ID).Msg("封面標題為空，跳過 TTS 合成並使用預設時長")
			}
			coverDuration = rec.Request.CoverStyle.Duration
			if coverDuration <= 0 {
				coverDuration = 2.0
			}
		}

		generatedCoverPath, err := media.GenerateCoverVideoWithFPS(
			ctx,
			base,
			rec.Request.CoverStyle,
			rec.Request.SubtitleStyle,
			rec.Request.Video.Resolution,
			rec.Request.Video.FPS,
			coverVoicePath,
			coverDuration,
			w.cfg.FFmpegThreads,
		)
		if err != nil {
			log.Warn().Err(err).Msg("生成封面失敗，跳過封面")
		} else {
			coverVideoPath = generatedCoverPath
			log.Info().Str("job", rec.ID).Msg("封面生成成功")
		}
		rec.Progress = 75
		_ = w.store.UpdateJob(rec)
	}

	// 準備背景音樂 (BGM)
	var bgmInput string
	if rec.Request.BGM.Source != "none" {
		bgmExt := filepath.Ext(rec.Request.BGM.Path)
		if bgmExt == "" {
			bgmExt = ".mp3"
		}
		bgmPath := filepath.Join(base, "bgm"+bgmExt)

		if rec.Request.BGM.Source == "preset" {
			// Preset: 從 assets/bgm 複製
			presetPath := filepath.Join(w.cfg.BgmPath, rec.Request.BGM.Path)
			if _, err := os.Stat(presetPath); os.IsNotExist(err) {
				return fmt.Errorf("BGM preset not found: %s", rec.Request.BGM.Path)
			}
			if err := utils.CopyFile(presetPath, bgmPath); err != nil {
				return fmt.Errorf("複製 BGM 失敗: %v", err)
			}
		} else if rec.Request.BGM.Source == "upload" {
			// Upload: 複製上傳檔案
			if err := utils.CopyFile(rec.Request.BGM.Path, bgmPath); err != nil {
				return fmt.Errorf("複製上傳 BGM 失敗: %v", err)
			}
		} else { // URL
			// URL: 下載
			if err := utils.DownloadFile(rec.Request.BGM.Path, bgmPath); err != nil {
				return fmt.Errorf("下載 BGM 失敗: %v", err)
			}
		}
		bgmInput = bgmPath

		// 檢查 BGM 檔案是否存在，若不存在則嘗試使用預設 BGM
		if _, err := os.Stat(bgmInput); err != nil {
			alt := utils.PickFirstAudio(w.cfg.BgmPath)
			if alt != "" {
				log.Warn().Str("job", rec.ID).Str("bgm", bgmInput).Str("fallback", alt).Msg("無法使用指定 BGM，改用預設")
				bgmInput = alt
			} else {
				log.Warn().Str("job", rec.ID).Str("bgm", bgmInput).Msg("無法使用 BGM，改為無背景音樂")
				bgmInput = ""
			}
		}
	}

	// 準備進度條圖片
	var progressBarInput string
	if rec.Request.ProgressBar.Enabled {
		imgExt := filepath.Ext(rec.Request.ProgressBar.ImagePath)
		if imgExt == "" {
			imgExt = ".png"
		}
		progressBarPath := filepath.Join(base, "progress_bar"+imgExt)
		if strings.HasPrefix(rec.Request.ProgressBar.ImagePath, "http://") || strings.HasPrefix(rec.Request.ProgressBar.ImagePath, "https://") {
			// URL: 下載
			if err := utils.DownloadFile(rec.Request.ProgressBar.ImagePath, progressBarPath); err != nil {
				log.Warn().Err(err).Msg("下載進度條圖片失敗")
			} else {
				progressBarInput = progressBarPath
			}
		} else {
			// 本地路徑: 複製
			if err := utils.CopyFile(rec.Request.ProgressBar.ImagePath, progressBarPath); err != nil {
				log.Warn().Err(err).Msg("複製進度條圖片失敗")
			} else {
				progressBarInput = progressBarPath
			}
		}
	}

	output := filepath.Join(base, "output.mp4")

	// 使用跨平台共用濾鏡路徑跳脫函式（正確處理 Windows 磁碟機冒號與單引號）
	subPathFF := utils.EscapeFFmpegFilterPath(subPath)

	// 構建字幕 filter
	videoFilter := fmt.Sprintf("subtitles='%s'", subPathFF)

	var args []string
	log.Info().Str("job", rec.ID).Msg("執行 ffmpeg 合成")
	log.Info().Interface("subtitle_style", rec.Request.SubtitleStyle).Msg("Worker 使用字幕樣式")
	log.Info().Str("video_filter", videoFilter).Msg("套用 Video Filter")

	voiceSeconds := totalVoiceDur

	// 最終合成影片與音訊
	// 輸入流
	// 0: video.mp4 (無聲 + 畫面)
	// 1: bgm.mp3 (可選)
	// 2: voice.wav (TTS)

	// 混音邏輯：
	// [0:a] 影片原音 (已在 MakeSegments 統一為 aac 44100 stereo)
	// [1:a] BGM
	// [2:a] TTS
	// 需要將 TTS (mono 24000) 轉為 stereo 44100 以便混音

	// 視頻邏輯：
	// [0:v] -> subtitles -> [vout]

	// 取得影片實際長度
	videoDur, err := utils.AudioDurationSeconds(videoPath)
	if err != nil {
		log.Warn().Err(err).Msg("無法取得影片實際長度，使用語音長度作為基準")
		videoDur = voiceSeconds
	}

	// 最終影片長度 = 語音長度 + 0.5 秒（與 BuildVideoTimeline 的 hardLimit 一致，俐落收尾）
	finalDuration := voiceSeconds + 0.5
	if videoDur < finalDuration {
		finalDuration = videoDur
	}

	fps := rec.Request.Video.FPS
	if fps <= 0 {
		fps = 30
	}
	fpsStr := strconv.Itoa(fps)
	gopStr := strconv.Itoa(fps * 2)

	if bgmInput != "" && rec.Request.BGM.Volume > 0 {
		// Inputs:
		// 0: video, 1: bgm, 2: voice
		// 如果有進度條圖片，則是 0: video, 1: pbar, 2: bgm, 3: voice
		bgmIdx := "1:a"
		voiceIdx := "2:a"
		videoAudioIdx := "0:a"

		if progressBarInput != "" {
			bgmIdx = "2:a"
			voiceIdx = "3:a"
		}
		var pbarFilter string
		args, pbarFilter = media.BuildProgressBarFilter(progressBarInput, rec.Request.ProgressBar.Direction, finalDuration, videoPath, videoFilter)
		args = append(args, "-i", bgmInput, "-i", voiceOut)

		filter := buildFinalMixFilter(pbarFilter, bgmIdx, voiceIdx, videoAudioIdx, finalDuration, rec.Request.BGM.Volume)

		args = append(args, "-filter_complex", filter, "-map", "[vout]", "-map", "[aout]", "-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-g", gopStr, "-pix_fmt", "yuv420p", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-r", fpsStr, "-threads", w.cfg.FFmpegThreads, "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", "-t", fmt.Sprintf("%.3f", finalDuration), output)
	} else {
		// 無 BGM 或 BGM 音量為 0（略過 sidechaincompress 節省 DS920+ CPU）
		// Inputs:
		// 0: video, 1: voice
		// 如果有進度條圖片，則是 0: video, 1: pbar, 2: voice
		voiceIdx := "1:a"
		videoAudioIdx := "0:a"

		if progressBarInput != "" {
			voiceIdx = "2:a"
		}
		var pbarFilter string
		args, pbarFilter = media.BuildProgressBarFilter(progressBarInput, rec.Request.ProgressBar.Direction, finalDuration, videoPath, videoFilter)
		args = append(args, "-i", voiceOut)

		filter := buildFinalMixFilter(pbarFilter, "", voiceIdx, videoAudioIdx, finalDuration, 0)

		args = append(args, "-filter_complex", filter, "-map", "[vout]", "-map", "[aout]", "-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-g", gopStr, "-pix_fmt", "yuv420p", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-r", fpsStr, "-threads", w.cfg.FFmpegThreads, "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", "-t", fmt.Sprintf("%.3f", finalDuration), output)
	}
	if out, err := utils.RunCmdTimeoutContext(ctx, 5*time.Minute, "ffmpeg", args...); err != nil {
		return fmt.Errorf("合成最終影片失敗: %v / %s", err, out)
	} else if out != "" {
		log.Debug().Str("job", rec.ID).Msg(out)
	}
	rec.Progress = 90
	_ = w.store.UpdateJob(rec)

	// 如果有封面，在最終合成後直接無重編碼拼接（封面已對齊解析度、FPS、yuv420p 與音訊規格）
	if coverVideoPath != "" {
		log.Info().Str("job", rec.ID).Msg("無重編碼拼接封面到最終影片...")

		concatListPath := filepath.Join(base, "concat_final.txt")
		concatContent := utils.FormatConcatFileLine(coverVideoPath) + "\n" + utils.FormatConcatFileLine(output) + "\n"
		if err := os.WriteFile(concatListPath, []byte(concatContent), 0o644); err != nil {
			log.Warn().Err(err).Msg("寫入拼接列表失敗")
		} else {
			finalWithCover := filepath.Join(base, "final_with_cover.mp4")
			if _, err := utils.RunCmdTimeoutContext(ctx, 2*time.Minute, "ffmpeg", "-y",
				"-f", "concat", "-safe", "0", "-i", concatListPath,
				"-c", "copy",
				"-movflags", "+faststart",
				finalWithCover); err != nil {
				log.Warn().Err(err).Msg("拼接封面失敗，使用原始影片")
			} else {
				if err := os.Rename(finalWithCover, output); err != nil {
					if err := utils.CopyFile(finalWithCover, output); err != nil {
						log.Warn().Err(err).Msg("取代最終影片失敗")
					} else {
						log.Info().Str("job", rec.ID).Msg("封面拼接成功")
					}
				} else {
					log.Info().Str("job", rec.ID).Msg("封面拼接成功")
				}
			}
		}
	}

	// 合成成功後清理任務目錄下的中間大體積暫存檔，保留 output.mp4 與 subtitle.ass
	cleanupJobIntermediates(base)

	rec.Progress = 95
	_ = w.store.UpdateJob(rec)
	return nil
}

// distributeMaterialsBySentences 依字幕句尾時間點智慧吸附切分點，讓換圖與口播節奏同步。
// 若素材 <= 1 張或無字幕，則退回均分；最終總時長保證精準等於 targetDuration。
func distributeMaterialsBySentences(materials []job.Material, subLines []media.SubtitleLine, targetDuration float64) []job.Material {
	out := make([]job.Material, len(materials))
	copy(out, materials)
	n := len(out)
	if n == 0 {
		return out
	}
	if targetDuration <= 0 {
		return out
	}
	if n == 1 {
		out[0].DurationSec = targetDuration
		return out
	}
	if len(subLines) == 0 {
		avg := targetDuration / float64(n)
		for i := range out {
			out[i].DurationSec = avg
		}
		return out
	}

	const minSegDur = 0.8
	if targetDuration < float64(n)*minSegDur {
		avg := targetDuration / float64(n)
		for i := range out {
			out[i].DurationSec = avg
		}
		return out
	}

	totalVoiceDur := float64(subLines[len(subLines)-1].End) / 1000.0
	if totalVoiceDur <= 0 || totalVoiceDur > targetDuration {
		totalVoiceDur = targetDuration
	}

	// 蒐集有效句尾候選點（秒）
	ends := make([]float64, 0, len(subLines))
	for _, s := range subLines {
		t := float64(s.End) / 1000.0
		if t > 0 && t < targetDuration {
			ends = append(ends, t)
		}
	}

	cuts := make([]float64, n+1)
	cuts[0] = 0
	cuts[n] = targetDuration

	for k := 1; k < n; k++ {
		minCut := cuts[k-1] + minSegDur
		maxCut := targetDuration - float64(n-k)*minSegDur
		idealSec := (float64(k) / float64(n)) * totalVoiceDur

		bestIdx := -1
		bestDiff := math.MaxFloat64
		for idx, e := range ends {
			if e < minCut || e > maxCut {
				continue
			}
			diff := math.Abs(e - idealSec)
			if diff < bestDiff {
				bestDiff = diff
				bestIdx = idx
			}
		}

		if bestIdx >= 0 {
			cuts[k] = ends[bestIdx]
		} else {
			// 找不到合適句尾時，在可用區間內平滑均分
			fallback := cuts[k-1] + (targetDuration-cuts[k-1])/float64(n-k+1)
			if fallback < minCut {
				fallback = minCut
			} else if fallback > maxCut {
				fallback = maxCut
			}
			cuts[k] = fallback
		}
	}

	for i := 0; i < n; i++ {
		out[i].DurationSec = cuts[i+1] - cuts[i]
	}
	return out
}

// buildFinalMixFilter 建構最終影音合成濾鏡（100% 相容 FFmpeg 4.3，禁用 normalize=0 與 dB 字串）
// TTS 與 BGM 各自先經 loudnorm 統一響度基準（後接 aformat 鎖回 44.1kHz，避免 loudnorm 192kHz 拖垮 DS920+）。
func buildFinalMixFilter(pbarFilter, bgmIdx, voiceIdx, videoAudioIdx string, finalDuration, bgmVolume float64) string {
	// TTS 人聲鏈：高通濾波去除低頻隆隆聲 + 輕度壓縮凝聚人聲 + loudnorm 統一 -15 LUFS
	const ttsChain = "highpass=f=80,acompressor=threshold=0.1:ratio=2.5:attack=8:release=120:makeup=1.4,loudnorm=I=-15:TP=-1.5:LRA=11,aformat=sample_rates=44100:channel_layouts=stereo"
	if bgmIdx != "" && bgmVolume > 0 {
		bgmGain := bgmVolume * 3.0
		fadeOut := math.Min(1.0, finalDuration*0.5)
		fadeOutStart := math.Max(0, finalDuration-fadeOut)
		return fmt.Sprintf(
			`%s,trim=0:%.3f,setpts=PTS-STARTPTS[vout];`+
				`[%s]aloop=-1:size=0,atrim=0:%.3f,asetpts=PTS-STARTPTS,loudnorm=I=-16:TP=-2:LRA=11,aformat=sample_rates=44100:channel_layouts=stereo,equalizer=f=2000:t=q:w=1.2:g=-2.5,volume=%.4f,afade=t=in:st=0:d=0.3,afade=t=out:st=%.3f:d=%.3f[bgm_raw];`+
				`[%s]aformat=sample_rates=44100:channel_layouts=stereo,%s,volume=3.3,apad=whole_dur=%.3f,asplit=2[tts_mix][tts_sc];`+
				`[bgm_raw][tts_sc]sidechaincompress=threshold=0.035:ratio=3:attack=25:release=350[bgm];`+
				`[%s]atrim=0:%.3f,aformat=sample_rates=44100:channel_layouts=stereo,volume=3.0[video_audio];`+
				`[video_audio][bgm][tts_mix]amix=inputs=3:duration=first:dropout_transition=0,alimiter=limit=0.89:attack=5:release=50:level=false[aout]`,
			pbarFilter, finalDuration,
			bgmIdx, finalDuration, bgmGain, fadeOutStart, fadeOut,
			voiceIdx, ttsChain, finalDuration,
			videoAudioIdx, finalDuration,
		)
	}
	return fmt.Sprintf(
		`%s,trim=0:%.3f,setpts=PTS-STARTPTS[vout];`+
			`[%s]aformat=sample_rates=44100:channel_layouts=stereo,%s,volume=2.2,apad=whole_dur=%.3f[tts];`+
			`[%s]atrim=0:%.3f,aformat=sample_rates=44100:channel_layouts=stereo,volume=2.0[video_audio];`+
			`[video_audio][tts]amix=inputs=2:duration=first:dropout_transition=0,alimiter=limit=0.89:attack=5:release=50:level=false[aout]`,
		pbarFilter, finalDuration,
		voiceIdx, ttsChain, finalDuration,
		videoAudioIdx, finalDuration,
	)
}

// cleanupJobIntermediates 清理任務合成後不再需要的中間暫存檔，保留 output.mp4 與 subtitle.ass
func cleanupJobIntermediates(base string) {
	fixedTargets := []string{
		"segments",
		"video.mp4",
		"voice.wav",
		"silence.wav",
		"voice_list.txt",
		"cover",
		"cover_reencoded.mp4",
		"final_with_cover.mp4",
		"concat_final.txt",
	}
	for _, name := range fixedTargets {
		_ = os.RemoveAll(filepath.Join(base, name))
	}

	for _, pattern := range []string{"bgm*", "progress_bar*"} {
		matches, err := filepath.Glob(filepath.Join(base, pattern))
		if err != nil {
			continue
		}
		for _, m := range matches {
			_ = os.RemoveAll(m)
		}
	}
}
