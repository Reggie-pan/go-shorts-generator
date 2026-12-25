package job

import (
	"encoding/json"
	"testing"
)

func TestMaterialEffectiveVolume(t *testing.T) {
	tests := []struct {
		name     string
		jsonStr  string
		expected float64
	}{
		{
			name:     "未傳入 volume 時預設為 1.0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5}`,
			expected: 1.0,
		},
		{
			name:     "明確傳入 volume 為 0 時保留 0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"volume":0}`,
			expected: 0.0,
		},
		{
			name:     "明確傳入 volume 為 0.5 時回傳 0.5",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"volume":0.5}`,
			expected: 0.5,
		},
		{
			name:     "明確傳入 volume 超出上限時 clamp 為 1.0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"volume":1.8}`,
			expected: 1.0,
		},
		{
			name:     "明確傳入 volume 為負數時 clamp 為 0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"volume":-0.5}`,
			expected: 0.0,
		},
		{
			name:     "volume 為 null 時視為未傳入回傳 1.0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"volume":null}`,
			expected: 1.0,
		},
		{
			name:     "mute 為 true 時強制回傳 0",
			jsonStr:  `{"type":"video","source":"upload","path":"a.mp4","duration_sec":5,"mute":true,"volume":0.8}`,
			expected: 0.0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var m Material
			if err := json.Unmarshal([]byte(tc.jsonStr), &m); err != nil {
				t.Fatalf("Unmarshal 失敗: %v", err)
			}
			if got := m.EffectiveVolume(); got != tc.expected {
				t.Errorf("EffectiveVolume() = %v, 預期 %v", got, tc.expected)
			}
		})
	}

	// 測試 Go struct 直接賦值（非 JSON 反序列化）
	direct := Material{Volume: 0.5}
	if got := direct.EffectiveVolume(); got != 0.5 {
		t.Errorf("直接賦值 EffectiveVolume() = %v, 預期 0.5", got)
	}
	directZero := Material{}
	if got := directZero.EffectiveVolume(); got != 1.0 {
		t.Errorf("未賦值 struct EffectiveVolume() = %v, 預期 1.0", got)
	}
}

func TestSubtitleStyleEffectiveOutlineWidth(t *testing.T) {
	tests := []struct {
		name       string
		jsonStr    string
		defaultVal float64
		expected   float64
	}{
		{
			name:       "未傳入 outline_width 時回傳預設值",
			jsonStr:    `{"font":"NotoSansTC","size":36}`,
			defaultVal: 2.0,
			expected:   2.0,
		},
		{
			name:       "明確傳入 outline_width 為 0 時保留 0",
			jsonStr:    `{"font":"NotoSansTC","size":36,"outline_width":0}`,
			defaultVal: 2.0,
			expected:   0.0,
		},
		{
			name:       "明確傳入 outline_width 為負數時 clamp 為 0",
			jsonStr:    `{"font":"NotoSansTC","size":36,"outline_width":-1.5}`,
			defaultVal: 2.0,
			expected:   0.0,
		},
		{
			name:       "明確傳入 outline_width 為正數時回傳該值",
			jsonStr:    `{"font":"NotoSansTC","size":36,"outline_width":3.5}`,
			defaultVal: 2.0,
			expected:   3.5,
		},
		{
			name:       "outline_width 為 null 時回傳預設值",
			jsonStr:    `{"font":"NotoSansTC","size":36,"outline_width":null}`,
			defaultVal: 2.0,
			expected:   2.0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var s SubtitleStyle
			if err := json.Unmarshal([]byte(tc.jsonStr), &s); err != nil {
				t.Fatalf("Unmarshal 失敗: %v", err)
			}
			if got := s.EffectiveOutlineWidth(tc.defaultVal); got != tc.expected {
				t.Errorf("EffectiveOutlineWidth(%v) = %v, 預期 %v", tc.defaultVal, got, tc.expected)
			}
		})
	}
}

func TestBGMSettingAndValidate(t *testing.T) {
	baseJSON := func(bgmJSON string, subJSON string) string {
		return `{
			"script": "測試腳本",
			"materials": [{"type":"image","source":"upload","path":"a.jpg","duration_sec":3}],
			"bgm": ` + bgmJSON + `,
			"subtitle_style": ` + subJSON + `
		}`
	}

	t.Run("BGM 未傳 volume 時 Validate 預設為 0.25", func(t *testing.T) {
		var req JobCreateRequest
		if err := json.Unmarshal([]byte(baseJSON(`{"source":"none"}`, `{}`)), &req); err != nil {
			t.Fatalf("Unmarshal 失敗: %v", err)
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate 失敗: %v", err)
		}
		if req.BGM.Volume != 0.25 {
			t.Errorf("BGM.Volume = %v, 預期 0.25", req.BGM.Volume)
		}
		if req.SubtitleStyle.OutlineWidth != 0.1 {
			t.Errorf("SubtitleStyle.OutlineWidth = %v, 預期 0.1", req.SubtitleStyle.OutlineWidth)
		}
	})

	t.Run("BGM 明確傳 volume 0 時 Validate 保留 0", func(t *testing.T) {
		var req JobCreateRequest
		if err := json.Unmarshal([]byte(baseJSON(`{"source":"none","volume":0}`, `{"outline_width":0}`)), &req); err != nil {
			t.Fatalf("Unmarshal 失敗: %v", err)
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate 失敗: %v", err)
		}
		if req.BGM.Volume != 0 {
			t.Errorf("BGM.Volume = %v, 預期 0", req.BGM.Volume)
		}
		if req.SubtitleStyle.OutlineWidth != 0 {
			t.Errorf("SubtitleStyle.OutlineWidth = %v, 預期 0", req.SubtitleStyle.OutlineWidth)
		}
	})

	t.Run("BGM 傳負數 volume 時 Validate 歸零", func(t *testing.T) {
		var req JobCreateRequest
		if err := json.Unmarshal([]byte(baseJSON(`{"source":"none","volume":-0.5}`, `{"outline_width":-2}`)), &req); err != nil {
			t.Fatalf("Unmarshal 失敗: %v", err)
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate 失敗: %v", err)
		}
		if req.BGM.Volume != 0 {
			t.Errorf("BGM.Volume = %v, 預期 0", req.BGM.Volume)
		}
		if req.SubtitleStyle.OutlineWidth != 0 {
			t.Errorf("SubtitleStyle.OutlineWidth = %v, 預期 0", req.SubtitleStyle.OutlineWidth)
		}
	})
}
