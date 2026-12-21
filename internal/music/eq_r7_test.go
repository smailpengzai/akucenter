package music

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEQPresets(t *testing.T) {
	if len(EQPresets) < 15 {
		t.Fatalf("预设数量 = %d, want >=15", len(EQPresets))
	}
	seen := map[string]bool{}
	for _, p := range EQPresets {
		if seen[p.ID] {
			t.Fatalf("预设 ID 重复: %s", p.ID)
		}
		seen[p.ID] = true
		if p.Name == "" {
			t.Fatalf("预设 %s 缺少名称", p.ID)
		}
		for i, v := range p.Bands {
			if v < -24 || v > 12 {
				t.Fatalf("预设 %s band%d = %v 超出 -24~12", p.ID, i, v)
			}
		}
	}
}

func TestParseBands(t *testing.T) {
	valid := make([]any, 10)
	for i := range valid {
		valid[i] = float64(i) - 5
	}
	if b, ok := parseBands(valid); !ok || b[9] != 4 {
		t.Fatalf("合法 bands 解析失败: ok=%v b=%v", ok, b)
	}
	if _, ok := parseBands(valid[:9]); ok {
		t.Fatal("只有 9 段却解析成功")
	}
	bad := append([]any(nil), valid...)
	bad[3] = float64(99)
	if _, ok := parseBands(bad); ok {
		t.Fatal("增益 99 超出范围却解析成功")
	}
}

func TestEQStorePersist(t *testing.T) {
	dir := t.TempDir()
	e := newEQStore(dir)
	if got := e.snapshot()["preset"]; got != "flat" {
		t.Fatalf("初始预设 = %v, want flat", got)
	}
	csv, err := os.ReadFile(filepath.Join(dir, "eq.txt"))
	if err != nil || strings.Count(string(csv), ",") != 9 {
		t.Fatalf("eq.txt 内容异常: %q err=%v", csv, err)
	}

	if !e.setPreset("rock") {
		t.Fatal("切换摇滚预设失败")
	}
	if b := e.Current(); b != EQPresets[2].Bands {
		t.Fatalf("摇滚增益不匹配: %v", b)
	}

	custom := EQBands{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	e.setCustom(custom)
	if b := e.Current(); b != custom {
		t.Fatalf("自定义增益不匹配: %v", b)
	}
	csv, _ = os.ReadFile(filepath.Join(dir, "eq.txt"))
	if !strings.HasPrefix(string(csv), "1.0,2.0,3.0") {
		t.Fatalf("eq.txt 未写入自定义值: %q", csv)
	}

	// 重新载入：自定义选择与数值都应保留
	e2 := newEQStore(dir)
	if got := e2.snapshot()["preset"]; got != "custom" {
		t.Fatalf("重载后预设 = %v, want custom", got)
	}
	if b := e2.Current(); b != custom {
		t.Fatalf("重载后自定义增益丢失: %v", b)
	}
}

// r30：EQ 开关只影响生效值，不影响保存的曲线
func TestEQEnabledToggle(t *testing.T) {
	dir := t.TempDir()
	e := newEQStore(dir)
	if !e.setPreset("bass") {
		t.Fatal("切换重低音失败")
	}
	if got := e.snapshot()["enabled"]; got != true {
		t.Fatalf("默认 enabled = %v, want true", got)
	}
	e.setEnabled(false)
	if got := e.snapshot()["enabled"]; got != false {
		t.Fatalf("关闭后 enabled = %v, want false", got)
	}
	if b := e.Current(); b != EQPresets[0].Bands {
		t.Fatalf("关闭后生效值应为全 0: %v", b)
	}
	csv, _ := os.ReadFile(filepath.Join(dir, "eq.txt"))
	// r60：eq.txt 变为两行——第一行十段全 0，第二行是 DSP 增强配置
	lines := strings.Split(strings.TrimSpace(string(csv)), "\n")
	if len(lines) != 2 || lines[0] != "0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0" {
		t.Fatalf("关闭后 eq.txt 第一行应写全 0 且保留 DSP 第二行: %q", csv)
	}
	if !strings.HasPrefix(lines[1], "preamp=0.0;bass=0.0;bassf=100;width=100;out=0.0") {
		t.Fatalf("eq.txt 第二行 DSP 默认值异常: %q", lines[1])
	}
	if got := e.snapshot()["bands"]; got != EQPresets[7].Bands {
		t.Fatalf("关闭后曲线应保留: %v", got)
	}
	// 重载后仍是关闭 + 曲线保留
	e2 := newEQStore(dir)
	if got := e2.snapshot()["enabled"]; got != false {
		t.Fatalf("重载后 enabled = %v, want false", got)
	}
	// 再选预设应当自动恢复启用
	e2.setPreset("rock")
	if got := e2.snapshot()["enabled"]; got != true {
		t.Fatalf("选预设后 enabled = %v, want true", got)
	}
}
