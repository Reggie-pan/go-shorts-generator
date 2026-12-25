package utils

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type probeFormat struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

type probeStreams struct {
	Streams []struct {
		Duration string `json:"duration"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
	} `json:"streams"`
}

// ImageDimensions 使用 ffprobe 查詢圖片或視訊流 (v:0) 的原始寬高像素
func ImageDimensions(path string) (int, int, error) {
	cmd := exec.Command("ffprobe", "-v", "quiet", "-select_streams", "v:0", "-show_entries", "stream=width,height", "-print_format", "json", path)
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, err
	}
	var ps probeStreams
	if err := json.Unmarshal(out, &ps); err != nil {
		return 0, 0, err
	}
	if len(ps.Streams) == 0 || ps.Streams[0].Width <= 0 || ps.Streams[0].Height <= 0 {
		return 0, 0, exec.ErrNotFound
	}
	return ps.Streams[0].Width, ps.Streams[0].Height, nil
}

// EscapeFFmpegFilterPath 將檔案路徑跳脫為 FFmpeg 濾鏡選項安全格式（跨平台支援 Windows 磁碟機代號與特殊字元）
func EscapeFFmpegFilterPath(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	s = strings.ReplaceAll(s, ":", `\:`)
	s = strings.ReplaceAll(s, "'", `'\''`)
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	return s
}

// FormatConcatFileLine 產生 FFmpeg concat demuxer 清單的安全 file 行
func FormatConcatFileLine(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	s = strings.ReplaceAll(s, "'", `'\''`)
	return "file '" + s + "'"
}

// VideoDurationSeconds 使用 ffprobe 查詢視訊流 (v:0) 時長（秒），避免 AAC padding 影響轉場 offset；失敗時退回 AudioDurationSeconds
func VideoDurationSeconds(path string) (float64, error) {
	cmd := exec.Command("ffprobe", "-v", "quiet", "-select_streams", "v:0", "-show_entries", "stream=duration", "-print_format", "json", path)
	out, err := cmd.Output()
	if err == nil {
		var ps probeStreams
		if jsonErr := json.Unmarshal(out, &ps); jsonErr == nil && len(ps.Streams) > 0 {
			durStr := strings.TrimSpace(ps.Streams[0].Duration)
			if durStr != "" && durStr != "N/A" {
				if sec, parseErr := strconv.ParseFloat(durStr, 64); parseErr == nil && sec > 0 {
					return sec, nil
				}
			}
		}
	}
	return AudioDurationSeconds(path)
}

// AudioDurationSeconds 使用 ffprobe 獲取音訊長度 (秒)
func AudioDurationSeconds(path string) (float64, error) {
	cmd := exec.Command("ffprobe", "-v", "quiet", "-print_format", "json", "-show_format", path)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	var pf probeFormat
	if err := json.Unmarshal(out, &pf); err != nil {
		return 0, err
	}
	sec, err := strconv.ParseFloat(pf.Format.Duration, 64)
	if err != nil {
		return 0, err
	}
	return sec, nil
}

// PickFirstAudio 從指定目錄挑選第一個 mp3/wav 檔案作為備用
func PickFirstAudio(dir string) string {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.mp3"))
	if len(matches) > 0 {
		return matches[0]
	}
	matches, _ = filepath.Glob(filepath.Join(dir, "*.wav"))
	if len(matches) > 0 {
		return matches[0]
	}
	return ""
}

// ListAudioFiles 回傳目錄下 mp3/wav 檔案（basename）
func ListAudioFiles(dir string) []string {
	files := []string{}
	entries, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, e := range entries {
		name := filepath.Base(e)
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".mp3") || strings.HasSuffix(low, ".wav") {
			files = append(files, name)
		}
	}
	return files
}
