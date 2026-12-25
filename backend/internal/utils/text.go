package utils

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	spacingRe1 = regexp.MustCompile(`([\p{Han}])([A-Za-z0-9])`)
	spacingRe2 = regexp.MustCompile(`([A-Za-z0-9])([\p{Han}])`)
)

// AutoSpacing 為中文/英文之間加入空格，避免黏在一起
func AutoSpacing(s string) string {
	// 中文後接英文數字
	s = spacingRe1.ReplaceAllString(s, "$1 $2")
	// 英文數字接中文
	s = spacingRe2.ReplaceAllString(s, "$1 $2")
	return strings.TrimSpace(s)
}

// SplitScript 簡單斷句，如果太長以字數分段
func SplitScript(script string, maxLen int) []string {
	clean := strings.TrimSpace(script)
	if clean == "" {
		return []string{}
	}
	// 擴充分隔符號：包含頓號、分號
	delims := regexp.MustCompile(`[，。？！、；]`)
	parts := delims.Split(clean, -1)
	res := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// 如果片段過長，需要強制切分
		for utf8.RuneCountInString(p) > maxLen {
			runes := []rune(p)
			splitIdx := maxLen

			// 尋找最佳切分點，往回找 (最多回溯 8 個字元或一半長度)
			limit := 8
			if maxLen/2 < limit {
				limit = maxLen / 2
			}

			for k := 0; k < limit; k++ {
				idx := maxLen - k
				if idx <= 0 || idx >= len(runes) {
					continue
				}

				curr := runes[idx]
				prev := runes[idx-1]

				// 檢查是否為不安全切分點
				isUnsafe := false

				// 1. 英文/數字中間 (簡單判斷 ASCII)
				isPrevAlphanumeric := (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9')
				isCurrAlphanumeric := (curr >= 'a' && curr <= 'z') || (curr >= 'A' && curr <= 'Z') || (curr >= '0' && curr <= '9')
				if isPrevAlphanumeric && isCurrAlphanumeric {
					isUnsafe = true
				}

				// 2. 特殊符號前 (%, ％, ℃, °)
				if curr == '%' || curr == '％' || curr == '℃' || curr == '°' {
					isUnsafe = true
				}

				// 3. 避頭點 (不應該出現在行首的符號)
				// 這裡簡單列舉常見的：，。？！、；：」』）
				if strings.ContainsRune("，。？！、；：」』）!,.:;?)]}", curr) {
					isUnsafe = true
				}

				if !isUnsafe {
					splitIdx = idx
					break
				}
			}

			res = append(res, strings.TrimSpace(string(runes[:splitIdx])))
			p = strings.TrimSpace(string(runes[splitIdx:]))
		}
		if p != "" {
			res = append(res, p)
		}
	}

	// 智能合併：優先合併相鄰短句，並避免出現 < 5 字的孤立碎句（在 <= maxLen 範圍內）
	merged := make([]string, 0, len(res))
	i := 0
	for i < len(res) {
		current := res[i]
		// 嘗試與下一個片段合併
		if i+1 < len(res) {
			next := res[i+1]
			combined := current + next
			if utf8.RuneCountInString(combined) <= maxLen {
				merged = append(merged, combined)
				i += 2 // 跳過已合併的兩個片段
				continue
			}
		}
		// 若本句為 < 5 字孤立碎句且可併入前一句，優先回併以維持節奏均衡
		if utf8.RuneCountInString(current) < 5 && len(merged) > 0 {
			prev := merged[len(merged)-1]
			if utf8.RuneCountInString(prev+current) <= maxLen {
				merged[len(merged)-1] = prev + current
				i++
				continue
			}
		}
		merged = append(merged, current)
		i++
	}

	return merged
}

// LineProsody 代表單行字幕對應的顯示文字、TTS 合成文字與句尾停頓秒數
type LineProsody struct {
	DisplayText string
	TTSText     string
	PauseSec    float64
}

// MatchScriptPunctuation 將斷好的字幕行依序對照原始腳本，還原句尾語氣標點與動態停頓時間
func MatchScriptPunctuation(script string, lines []string) []LineProsody {
	out := make([]LineProsody, len(lines))
	if len(lines) == 0 {
		return out
	}

	scriptRunes := []rune(script)
	cursor := 0

	for i, rawLine := range lines {
		display := strings.TrimSpace(rawLine)
		ttsText := display
		pauseSec := 0.06 // 預設：無標點（長句內換行）

		if display != "" && cursor < len(scriptRunes) {
			// 先以整行文字在剩餘原稿中搜尋
			matchedEnd := -1
			lineRunes := []rune(display)

			// 跳過前導空白與標點尋找精確匹配
			if idx := findRunesSubslice(scriptRunes[cursor:], lineRunes); idx >= 0 {
				matchedEnd = cursor + idx + len(lineRunes)
			} else {
				// 若整行因空白差異或 AI 微調無法完全匹配，改取行尾最多 4 字進行錨點定位
				tailLen := len(lineRunes)
				if tailLen > 4 {
					tailLen = 4
				}
				tail := lineRunes[len(lineRunes)-tailLen:]
				if idx := findRunesSubslice(scriptRunes[cursor:], tail); idx >= 0 {
					matchedEnd = cursor + idx + len(tail)
				}
			}

			if matchedEnd >= 0 {
				cursor = matchedEnd
				// 跳過行尾與標點之間的空白
				p := matchedEnd
				for p < len(scriptRunes) && (scriptRunes[p] == ' ' || scriptRunes[p] == '\t' || scriptRunes[p] == '\r' || scriptRunes[p] == '\n') {
					p++
				}
				if p < len(scriptRunes) {
					punct := scriptRunes[p]
					switch punct {
					case '？', '?', '！', '!', '。':
						// 保留句尾疑問/感嘆/結束標點給 TTS，使語調自然
						if !strings.HasSuffix(ttsText, string(punct)) {
							ttsText += string(punct)
						}
						pauseSec = 0.30
						cursor = p + 1
					case '，', ',', '；', ';', '：', ':':
						pauseSec = 0.18
						cursor = p + 1
					case '、':
						pauseSec = 0.12
						cursor = p + 1
					}
				}
			}
		}

		// 最後一句固定 0.15s 乾淨收尾
		if i == len(lines)-1 {
			pauseSec = 0.15
		}

		out[i] = LineProsody{
			DisplayText: display,
			TTSText:     ttsText,
			PauseSec:    pauseSec,
		}
	}

	return out
}

// findRunesSubslice 在 haystack 中尋找 needle 首次出現的 rune 索引，未找到回傳 -1
func findRunesSubslice(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		match := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

type SubtitleSegment struct {
	Text  string
	Start int // ms
	End   int // ms
}

// BuildTimelineFloat 依 TTS 時長 (秒) 與字幕行，計算時間軸 (ms)，使用 float64 減少累積誤差
func BuildTimelineFloat(lines []string, durations []float64) []SubtitleSegment {
	segments := []SubtitleSegment{}
	var cursor float64
	for i, line := range lines {
		dur := 0.0
		if i < len(durations) {
			dur = durations[i]
		}
		if dur == 0 {
			dur = 1.0
		}

		startMs := int(cursor * 1000)
		endMs := int((cursor + dur) * 1000)

		seg := SubtitleSegment{
			Text:  line,
			Start: startMs,
			End:   endMs,
		}
		segments = append(segments, seg)
		cursor += dur
	}
	return segments
}
