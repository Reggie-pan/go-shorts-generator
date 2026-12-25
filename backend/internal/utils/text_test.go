package utils

import (
	"strings"
	"testing"
)

func TestAutoSpacing(t *testing.T) {
	got := AutoSpacing("AI工具123")
	want := "AI 工具 123"
	if got != want {
		t.Fatalf("期望 %s 得到 %s", want, got)
	}
}

func TestSplitScript(t *testing.T) {
	lines := SplitScript("這是一段測試腳本，中文內容需要被斷句。第二句測試!", 8)
	if len(lines) < 2 {
		t.Fatalf("應至少分兩句，得到 %v", lines)
	}
	for _, l := range lines {
		if len([]rune(l)) > 8 {
			t.Fatalf("斷句過長: %s", l)
		}
	}
}


func TestSplitScriptSmart(t *testing.T) {
	// Case 1: Number and Unit (35％)
	// 總長 17，MaxLen 16
	// 期望切分點避開 35 和 ％ 之間
	text := "外資預估2026年營收將年增35％。"
	lines := SplitScript(text, 16)

	found := false
	for _, l := range lines {
		if strings.Contains(l, "35％") {
			found = true
		}
	}
	if !found {
		t.Errorf("應該包含完整 '35％', 但得到: %v", lines)
	}

	// Case 2: English Words with spaces
	text2 := "Hello World Test"
	lines2 := SplitScript(text2, 5)
	if len(lines2) != 3 {
		t.Errorf("Expect 3 lines for '%s', got %d: %v", text2, len(lines2), lines2)
	}
	if lines2[0] != "Hello" || lines2[1] != "World" || lines2[2] != "Test" {
		t.Errorf("Unexpected split result: %v", lines2)
	}

	// Case 3: Avoid splitting English word
	// "This is a test" -> "This is a" (9 chars)
	// MaxLen 6.
	// "This i" (6). "s" | " ". Safe.
	// "This i" -> "s" is alpha, " " is not.
	// Wait, "This i" -> "i" | "s". Unsafe.
	// "This " -> " " | "i". Safe.
	// So it should split at "This ".
	text3 := "This is a test"
	lines3 := SplitScript(text3, 6)
	// Expect "This", "is a", "test" ?
	// "This " (5).
	// "is a t" (6). "is a " (5).
	// "test"

	if lines3[0] != "This" {
		t.Errorf("Expected 'This', got '%s'", lines3[0])
	}
}

func TestEscapeFFmpegFilterPath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "Windows path with drive letter",
			in:   `C:\Users\Reggie\jobs\sub.ass`,
			want: `C\:/Users/Reggie/jobs/sub.ass`,
		},
		{
			name: "Windows path with quotes and brackets",
			in:   `D:\work\[test]'s\sub.ass`,
			want: `D\:/work/\[test\]'\''s/sub.ass`,
		},
		{
			name: "Linux path unchanged",
			in:   `/app/data/jobs/123/subtitle.ass`,
			want: `/app/data/jobs/123/subtitle.ass`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapeFFmpegFilterPath(tc.in); got != tc.want {
				t.Errorf("EscapeFFmpegFilterPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFormatConcatFileLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "Windows path",
			in:   `C:\tmp\seg_000.mp4`,
			want: `file 'C:/tmp/seg_000.mp4'`,
		},
		{
			name: "Path with single quote",
			in:   `/tmp/it's_seg.mp4`,
			want: `file '/tmp/it'\''s_seg.mp4'`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatConcatFileLine(tc.in); got != tc.want {
				t.Errorf("FormatConcatFileLine(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMatchScriptPunctuation(t *testing.T) {
	script := "懷孕後想拍照留念，又不想跑影樓嗎？這款粉蝴蝶孕肚貼輕輕貼上、位置自己調整。妳會想拍孕肚照，還是等寶寶出生再一起拍？"
	lines := []string{
		"懷孕後想拍照留念",
		"又不想跑影樓嗎",
		"這款粉蝴蝶孕肚貼輕輕貼上",
		"位置自己調整",
		"妳會想拍孕肚照",
		"還是等寶寶出生再一起拍",
	}

	got := MatchScriptPunctuation(script, lines)
	if len(got) != len(lines) {
		t.Fatalf("expected %d prosody items, got %d", len(lines), len(got))
	}

	want := []LineProsody{
		{DisplayText: "懷孕後想拍照留念", TTSText: "懷孕後想拍照留念", PauseSec: 0.18},
		{DisplayText: "又不想跑影樓嗎", TTSText: "又不想跑影樓嗎？", PauseSec: 0.30},
		{DisplayText: "這款粉蝴蝶孕肚貼輕輕貼上", TTSText: "這款粉蝴蝶孕肚貼輕輕貼上", PauseSec: 0.12},
		{DisplayText: "位置自己調整", TTSText: "位置自己調整。", PauseSec: 0.30},
		{DisplayText: "妳會想拍孕肚照", TTSText: "妳會想拍孕肚照", PauseSec: 0.18},
		{DisplayText: "還是等寶寶出生再一起拍", TTSText: "還是等寶寶出生再一起拍？", PauseSec: 0.15},
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("item[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	// 測試長句內換行（無標點）
	gotNoPunct := MatchScriptPunctuation("這是一句很長的測試語句", []string{"這是一句很長的", "測試語句"})
	if gotNoPunct[0].PauseSec != 0.06 || gotNoPunct[0].TTSText != "這是一句很長的" {
		t.Errorf("expected mid-sentence pause 0.06 without punct, got %+v", gotNoPunct[0])
	}
	if gotNoPunct[1].PauseSec != 0.15 {
		t.Errorf("expected final line pause 0.15, got %+v", gotNoPunct[1])
	}
}
