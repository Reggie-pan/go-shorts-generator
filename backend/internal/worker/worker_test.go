package worker

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Reggie-pan/go-shorts-generator/internal/service/job"
	"github.com/Reggie-pan/go-shorts-generator/internal/service/media"
	"github.com/Reggie-pan/go-shorts-generator/internal/utils"
)

func TestTimelineSync(t *testing.T) {
	// 模擬各片段長度 (秒)
	// 假設每段都已經包含靜音 (例如 0.2s)
	durations := []float64{
		2.7, // 第一句 (2.5 + 0.2)
		3.3, // 第二句 (3.1 + 0.2)
		2.0, // 第三句 (1.8 + 0.2)
	}

	lines := []string{"Line 1", "Line 2", "Line 3"}

	// 呼叫時間軸計算
	subs := utils.BuildTimelineFloat(lines, durations)

	// 驗證
	if len(subs) != len(lines) {
		t.Fatalf("Expected %d segments, got %d", len(lines), len(subs))
	}

	// 驗證總長度
	expectedTotalMs := int((2.7 + 3.3 + 2.0) * 1000)
	lastSub := subs[len(subs)-1]

	// 容許誤差 10ms (因為 float -> int 轉換)
	if abs(lastSub.End-expectedTotalMs) > 10 {
		t.Errorf("Total duration mismatch. Expected %d, got %d", expectedTotalMs, lastSub.End)
	}

	// 驗證連續性
	for i := 0; i < len(subs); i++ {
		expectedStart := 0
		if i > 0 {
			expectedStart = subs[i-1].End
		}

		if abs(subs[i].Start-expectedStart) > 1 {
			t.Errorf("Segment %d start mismatch. Expected %d, got %d", i, expectedStart, subs[i].Start)
		}

		expectedDur := int(durations[i] * 1000)
		actualDur := subs[i].End - subs[i].Start
		if abs(actualDur-expectedDur) > 10 {
			t.Errorf("Segment %d duration mismatch. Expected %d, got %d", i, expectedDur, actualDur)
		}
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestQueueImmediateCancel(t *testing.T) {
	q := NewQueue(4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	q.RegisterCancel("job-1", cancel)
	if ctx.Err() != nil {
		t.Fatal("取消前 context 不應已取消")
	}

	q.Cancel("job-1")
	if ctx.Err() != context.Canceled {
		t.Fatalf("預期 context.Canceled，實際為 %v", ctx.Err())
	}
	if !q.IsCanceled("job-1") {
		t.Fatal("IsCanceled 應回傳 true")
	}

	q.UnregisterCancel("job-1")
	q.RemoveCancel("job-1")
	if q.IsCanceled("job-1") {
		t.Fatal("RemoveCancel 後 IsCanceled 應回傳 false")
	}

	// 測試先 Cancel 再 RegisterCancel 的情況
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	q.Cancel("job-2")
	q.RegisterCancel("job-2", cancel2)
	if ctx2.Err() != context.Canceled {
		t.Fatalf("先 Cancel 後註冊應立即觸發取消，實際為 %v", ctx2.Err())
	}
}

func TestCleanupJobIntermediates(t *testing.T) {
	base := t.TempDir()

	// 應被保留的檔案
	keepFiles := []string{"output.mp4", "subtitle.ass"}
	for _, name := range keepFiles {
		if err := os.WriteFile(filepath.Join(base, name), []byte("keep"), 0o644); err != nil {
			t.Fatalf("建立保留檔失敗: %v", err)
		}
	}

	// 應被清理的檔案與目錄
	removeFiles := []string{
		"video.mp4",
		"voice.wav",
		"silence.wav",
		"voice_list.txt",
		"cover_reencoded.mp4",
		"final_with_cover.mp4",
		"concat_final.txt",
		"bgm.mp3",
		"progress_bar.png",
	}
	for _, name := range removeFiles {
		if err := os.WriteFile(filepath.Join(base, name), []byte("tmp"), 0o644); err != nil {
			t.Fatalf("建立暫存檔失敗: %v", err)
		}
	}
	for _, dir := range []string{"segments", "cover"} {
		d := filepath.Join(base, dir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建立暫存目錄失敗: %v", err)
		}
		if err := os.WriteFile(filepath.Join(d, "a.tmp"), []byte("tmp"), 0o644); err != nil {
			t.Fatalf("建立目錄內暫存檔失敗: %v", err)
		}
	}

	cleanupJobIntermediates(base)

	for _, name := range keepFiles {
		if _, err := os.Stat(filepath.Join(base, name)); err != nil {
			t.Errorf("應保留的檔案遺失: %s (%v)", name, err)
		}
	}
	for _, name := range append(removeFiles, "segments", "cover") {
		if _, err := os.Stat(filepath.Join(base, name)); !os.IsNotExist(err) {
			t.Errorf("應清理的路徑仍存在: %s", name)
		}
	}
}

func TestDistributeMaterialsBySentences(t *testing.T) {
	makeMats := func(n int) []job.Material {
		mats := make([]job.Material, n)
		for i := range mats {
			mats[i] = job.Material{Type: "image", Path: "m.jpg"}
		}
		return mats
	}

	t.Run("無字幕時退回均分", func(t *testing.T) {
		mats := makeMats(3)
		got := distributeMaterialsBySentences(mats, nil, 9.0)
		for i, m := range got {
			if math.Abs(m.DurationSec-3.0) > 1e-6 {
				t.Errorf("mats[%d].DurationSec = %v, 預期 3.0", i, m.DurationSec)
			}
		}
	})

	t.Run("吸附最接近的字幕句尾且總和精準等於目標時長", func(t *testing.T) {
		mats := makeMats(3)
		// 總語音 9.0s，理想切點為 3.0s 與 6.0s；實際句尾為 2.8s 與 6.3s
		subLines := []media.SubtitleLine{
			{Text: "第一句", Start: 0, End: 1400},
			{Text: "第二句", Start: 1400, End: 2800},
			{Text: "第三句", Start: 2800, End: 4500},
			{Text: "第四句", Start: 4500, End: 6300},
			{Text: "第五句", Start: 6300, End: 9000},
		}
		target := 9.5 // 9.0 + 0.5 尾白
		got := distributeMaterialsBySentences(mats, subLines, target)
		expected := []float64{2.8, 3.5, 3.2}
		var sum float64
		for i, m := range got {
			sum += m.DurationSec
			if math.Abs(m.DurationSec-expected[i]) > 1e-6 {
				t.Errorf("mats[%d].DurationSec = %.3f, 預期 %.3f", i, m.DurationSec, expected[i])
			}
		}
		if math.Abs(sum-target) > 1e-6 {
			t.Errorf("總和 = %.6f, 預期 %.6f", sum, target)
		}
		// 確保未污染原始 slice
		for i, m := range mats {
			if m.DurationSec != 0 {
				t.Errorf("原始 mats[%d].DurationSec 被修改為 %v", i, m.DurationSec)
			}
		}
	})

	t.Run("總長度過短時安全退回均分", func(t *testing.T) {
		mats := makeMats(4)
		subLines := []media.SubtitleLine{{Text: "短句", Start: 0, End: 2000}}
		got := distributeMaterialsBySentences(mats, subLines, 2.0)
		for i, m := range got {
			if math.Abs(m.DurationSec-0.5) > 1e-6 {
				t.Errorf("mats[%d].DurationSec = %v, 預期 0.5", i, m.DurationSec)
			}
		}
	})
}

func TestBuildFinalMixFilter(t *testing.T) {
	t.Run("含 BGM 且音量大於 0 時啟用雙軌 loudnorm、2kHz EQ 與 sidechaincompress 閃避", func(t *testing.T) {
		f := buildFinalMixFilter("[0:v]subtitles='a.ass'", "1:a", "2:a", "0:a", 12.5, 0.3)
		for _, want := range []string{
			"highpass=f=80",
			"acompressor=threshold=0.1:ratio=2.5:attack=8:release=120:makeup=1.4",
			"loudnorm=I=-15:TP=-1.5:LRA=11",
			"loudnorm=I=-16:TP=-2:LRA=11",
			"equalizer=f=2000:t=q:w=1.2:g=-2.5",
			"asplit=2[tts_mix][tts_sc]",
			"sidechaincompress=threshold=0.035:ratio=3:attack=25:release=350",
			"amix=inputs=3:duration=first:dropout_transition=0",
			"alimiter=limit=0.89:attack=5:release=50:level=false",
		} {
			if !strings.Contains(f, want) {
				t.Errorf("濾鏡缺少預期片段 %q，實際輸出：%s", want, f)
			}
		}
		if strings.Contains(f, "normalize=") {
			t.Errorf("不可包含 FFmpeg 4.4+ 的 normalize= 參數：%s", f)
		}
	})

	t.Run("BGM 音量為 0 或無 BGM 時略過 sidechaincompress 並採 2 軌混音", func(t *testing.T) {
		for _, tc := range []struct {
			bgmIdx string
			bgmVol float64
		}{
			{"", 0},
			{"1:a", 0},
		} {
			f := buildFinalMixFilter("[0:v]subtitles='a.ass'", tc.bgmIdx, "1:a", "0:a", 10.0, tc.bgmVol)
			if strings.Contains(f, "sidechaincompress") {
				t.Errorf("bgmIdx=%q bgmVol=%v 時不應包含 sidechaincompress：%s", tc.bgmIdx, tc.bgmVol, f)
			}
			if strings.Contains(f, "loudnorm=I=-16") {
				t.Errorf("無 BGM 時不應包含 BGM loudnorm：%s", f)
			}
			if !strings.Contains(f, "loudnorm=I=-15:TP=-1.5:LRA=11") {
				t.Errorf("預期人聲 loudnorm，實際：%s", f)
			}
			if !strings.Contains(f, "amix=inputs=2:duration=first:dropout_transition=0") {
				t.Errorf("預期 2 軌 amix，實際：%s", f)
			}
			if !strings.Contains(f, "alimiter=limit=0.89:attack=5:release=50:level=false") {
				t.Errorf("預期 alimiter limit=0.89，實際：%s", f)
			}
		}
	})
}
