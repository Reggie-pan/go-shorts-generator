package media

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
)

func TestBuildGradientGeqFilter(t *testing.T) {
	t.Run("兩色線性漸層", func(t *testing.T) {
		got := buildGradientGeqFilter([]string{"#FF0000", "#0000FF"}, 1001)
		if !strings.HasPrefix(got, "geq=r='") {
			t.Fatalf("預期為 geq 濾鏡，實際: %s", got)
		}
		if strings.Contains(got, "if(lt(Y,") {
			t.Fatalf("兩色漸層不應出現分段 if，實際: %s", got)
		}
		if !strings.Contains(got, "255+(Y/1000.00)*(-255)") {
			t.Fatalf("R 通道插值不符合預期，實際: %s", got)
		}
		if !strings.Contains(got, "0+(Y/1000.00)*(255)") {
			t.Fatalf("B 通道插值不符合預期，實際: %s", got)
		}
	})

	t.Run("三色分段漸層", func(t *testing.T) {
		got := buildGradientGeqFilter([]string{"FF0000", "00FF00", "0000FF"}, 1001)
		if !strings.Contains(got, "if(lt(Y,500.00),") {
			t.Fatalf("三色漸層應包含中點分段條件 if(lt(Y,500.00),...)，實際: %s", got)
		}
		if !strings.Contains(got, "((Y-500.00)/500.00)") {
			t.Fatalf("三色漸層第二段應扣除起點位移，實際: %s", got)
		}
	})

	t.Run("四色分段漸層", func(t *testing.T) {
		got := buildGradientGeqFilter([]string{"#112233", "#445566", "#778899", "#AABBCC"}, 901)
		if !strings.Contains(got, "if(lt(Y,300.00),") || !strings.Contains(got, "if(lt(Y,600.00),") {
			t.Fatalf("四色漸層應包含 300 與 600 分段點，實際: %s", got)
		}
	})

	t.Run("單色退化", func(t *testing.T) {
		got := buildGradientGeqFilter([]string{"#123456"}, 1000)
		want := "geq=r='18':g='52':b='86'"
		if got != want {
			t.Fatalf("單色結果錯誤: got=%s want=%s", got, want)
		}
	})
}

func TestResolveTitleStyle(t *testing.T) {
	sub := job.SubtitleStyle{
		Font:         "SubFont",
		Size:         40,
		Color:        "111111",
		YOffset:      120,
		OutlineColor: "222222",
		OutlineWidth: 3,
	}

	t.Run("逐欄位獨立 fallback 不覆蓋已設定屬性", func(t *testing.T) {
		title := job.SubtitleStyle{
			Color:        "FF0000",
			YOffset:      -50,
			OutlineColor: "00FF00",
		}
		got := resolveTitleStyle(title, sub)

		if got.Font != "SubFont" {
			t.Fatalf("Font 未 fallback: got=%s want=SubFont", got.Font)
		}
		if got.Color != "FF0000" {
			t.Fatalf("Color 不應被覆蓋: got=%s want=FF0000", got.Color)
		}
		if got.OutlineColor != "00FF00" {
			t.Fatalf("OutlineColor 不應被覆蓋: got=%s want=00FF00", got.OutlineColor)
		}
		if got.YOffset != -50 {
			t.Fatalf("YOffset 不應被覆蓋: got=%d want=-50", got.YOffset)
		}
		if got.Size != 60 {
			t.Fatalf("Size 應 fallback 為 40*1.5=60: got=%d", got.Size)
		}
	})

	t.Run("字幕與標題皆無 Size 時預設 72", func(t *testing.T) {
		got := resolveTitleStyle(job.SubtitleStyle{}, job.SubtitleStyle{})
		if got.Size != 72 {
			t.Fatalf("預設 Size 應為 72: got=%d", got.Size)
		}
	})

	t.Run("JSON 明確傳入 outline_width 0 保留無描邊", func(t *testing.T) {
		var title job.SubtitleStyle
		raw := `{"color":"FFFFFF","size":64,"outline_width":0}`
		if err := json.Unmarshal([]byte(raw), &title); err != nil {
			t.Fatalf("Unmarshal 失敗: %v", err)
		}
		resolved := resolveTitleStyle(title, sub)
		filter := buildTitleFilter("測試標題", resolved, 1080, 1920)
		if !strings.Contains(filter, "borderw=0.0") {
			t.Fatalf("明確傳入 outline_width=0 應輸出 borderw=0.0，實際: %s", filter)
		}
	})
}

func TestBuildTitleFilterEmptyTitle(t *testing.T) {
	if got := buildTitleFilter("", job.SubtitleStyle{}, 1080, 1920); got != "" {
		t.Fatalf("空標題應回傳空濾鏡，實際: %s", got)
	}
	if got := buildTitleFilter("   \t\n  ", job.SubtitleStyle{}, 1080, 1920); got != "" {
		t.Fatalf("全空白標題應回傳空濾鏡，實際: %s", got)
	}
}

func TestBuildTitleFilterFontAliasAndMultilineCenter(t *testing.T) {
	cases := []string{"NotoSansTC", "Noto Sans TC", "noto-sans-tc", ""}
	for _, font := range cases {
		if got := resolveFontName(font); got != "Noto Sans CJK TC" {
			t.Fatalf("字型別名 %q 應對應為 Noto Sans CJK TC，實際: %s", font, got)
		}
	}
	if got := resolveFontName("SourceHanSansTC"); got != "SourceHanSansTC" {
		t.Fatalf("非別名字型應保持原樣，實際: %s", got)
	}

	style := job.SubtitleStyle{
		Font:         "NotoSansTC",
		Size:         60,
		Color:        "#FFEEAA",
		OutlineColor: "#112233",
		YOffset:      -30,
	}
	filter := buildTitleFilter("第一行\n第二行", style, 1080, 1920)
	if strings.Count(filter, "drawtext=") != 2 {
		t.Fatalf("兩行文字應產生兩個 drawtext 濾鏡，實際: %s", filter)
	}
	if strings.Count(filter, "x=(w-text_w)/2") != 2 {
		t.Fatalf("每行都應獨立水平置中 x=(w-text_w)/2，實際: %s", filter)
	}
	if strings.Count(filter, "expansion=none") != 2 {
		t.Fatalf("每行都應包含 expansion=none，實際: %s", filter)
	}
	if !strings.Contains(filter, "font='Noto Sans CJK TC'") {
		t.Fatalf("字型應對應 Debian fontconfig 名稱，實際: %s", filter)
	}
	if strings.Count(filter, "shadowcolor=black@0.45:shadowx=2:shadowy=2") != 2 {
		t.Fatalf("每行都應包含柔和陰影設定，實際: %s", filter)
	}
	if strings.Count(filter, "alpha='min(1,t/0.25)'") != 2 {
		t.Fatalf("每行都應包含 0.25 秒平滑淡入動畫，實際: %s", filter)
	}
}

func TestEscapeDrawtext(t *testing.T) {
	input := `100% ok: it's a\b`
	want := `100\% ok\: it'\''s a\\b`
	got := escapeDrawtext(input)
	if got != want {
		t.Fatalf("escapeDrawtext 結果不符:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestBuildImageBackgroundFilter(t *testing.T) {
	noBlur := buildImageBackgroundFilter(1080, 1920, false)
	if !strings.Contains(noBlur, "eq=brightness=-0.12:saturation=0.92") {
		t.Fatalf("圖片背景應包含溫和壓暗濾鏡以提升亮圖文字可讀性，實際: %s", noBlur)
	}
	if strings.Contains(noBlur, "boxblur") {
		t.Fatalf("未開啟模糊時不應包含 boxblur，實際: %s", noBlur)
	}

	withBlur := buildImageBackgroundFilter(1080, 1920, true)
	if !strings.Contains(withBlur, "boxblur=20:5") || !strings.Contains(withBlur, "eq=brightness=-0.12:saturation=0.92") {
		t.Fatalf("開啟模糊時應同時包含 boxblur 與溫和壓暗濾鏡，實際: %s", withBlur)
	}
}

func TestCoverVoiceFilter(t *testing.T) {
	mustContain := []string{
		"silenceremove=start_periods=1:start_duration=0:start_threshold=-55dB:detection=peak",
		"afade=t=in:d=0.012",
		"highpass=f=80",
		"acompressor=threshold=0.1:ratio=2.5:attack=8:release=120:makeup=1.4",
		"loudnorm=I=-15:TP=-1.5:LRA=11",
		"alimiter=limit=0.89:attack=5:release=50:level=false",
	}
	for _, token := range mustContain {
		if !strings.Contains(coverVoiceFilter, token) {
			t.Fatalf("coverVoiceFilter 缺少必要濾鏡 %q，實際: %s", token, coverVoiceFilter)
		}
	}
	if strings.Contains(coverVoiceFilter, "normalize=") {
		t.Fatalf("coverVoiceFilter 不可包含 FFmpeg 4.4+ 專屬 normalize= 語法")
	}
}
