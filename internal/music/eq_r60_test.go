package music

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fptr(v float64) *float64 { return &v }

// r60：eq.txt 第二行 DSP 默认值 + 自定义 / 预设不影响 DSP，DSP 独立持久化。
func TestEQDSPDefaultsAndPersist(t *testing.T) {
	dir := t.TempDir()
	e := newEQStore(dir)
	csv, err := os.ReadFile(filepath.Join(dir, "eq.txt"))
	if err != nil {
		t.Fatalf("读 eq.txt: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(csv)), "\n")
	if len(lines) != 2 {
		t.Fatalf("eq.txt 应为两行: %q", csv)
	}
	wantDefault := "preamp=0.0;bass=0.0;bassf=100;width=100;out=0.0"
	if lines[1] != wantDefault {
		t.Fatalf("DSP 默认行 = %q, want %q", lines[1], wantDefault)
	}
	d, ok := e.snapshot()["dsp"].(DSPConfig)
	if !ok || d.Width != 100 || d.BassFreq != 100 {
		t.Fatalf("snapshot dsp 默认值异常: %+v", d)
	}

	if err := e.setDSP(dspPatch{Preamp: fptr(2.5), Bass: fptr(6), BassFreq: fptr(110), Width: fptr(130), Out: fptr(-1.5)}); err != nil {
		t.Fatalf("setDSP 失败: %v", err)
	}
	csv, _ = os.ReadFile(filepath.Join(dir, "eq.txt"))
	lines = strings.Split(strings.TrimSpace(string(csv)), "\n")
	want := "preamp=2.5;bass=6.0;bassf=110;width=130;out=-1.5"
	if lines[1] != want {
		t.Fatalf("DSP 行 = %q, want %q", lines[1], want)
	}

	// 切预设只改第一行，不动 DSP 第二行
	e.setPreset("rock")
	csv, _ = os.ReadFile(filepath.Join(dir, "eq.txt"))
	if !strings.Contains(string(csv), want) {
		t.Fatalf("切预设后 DSP 行丢失: %q", csv)
	}

	// 关 EQ 后第一行归零，但 DSP 参数保留在第二行
	e.setEnabled(false)
	csv, _ = os.ReadFile(filepath.Join(dir, "eq.txt"))
	lines = strings.Split(strings.TrimSpace(string(csv)), "\n")
	if lines[0] != "0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0" || lines[1] != want {
		t.Fatalf("关闭 EQ 后 eq.txt 异常: %q", csv)
	}

	// 重载后 DSP 仍保留
	e2 := newEQStore(dir)
	d2 := e2.snapshot()["dsp"].(DSPConfig)
	if d2.Preamp != 2.5 || d2.Bass != 6 || d2.BassFreq != 110 || d2.Width != 130 || d2.Out != -1.5 {
		t.Fatalf("重载后 DSP 丢失: %+v", d2)
	}
	if got := e2.snapshot()["enabled"]; got != false {
		t.Fatalf("重载后 enabled = %v, want false", got)
	}
}

// r60：越界参数一律拒绝，不改动已保存值。
func TestEQDSPValidation(t *testing.T) {
	dir := t.TempDir()
	e := newEQStore(dir)
	cases := []struct {
		name string
		p    dspPatch
	}{
		{"preamp too high", dspPatch{Preamp: fptr(12.5)}},
		{"preamp too low", dspPatch{Preamp: fptr(-12.1)}},
		{"bass negative", dspPatch{Bass: fptr(-0.5)}},
		{"bass too high", dspPatch{Bass: fptr(13)}},
		{"bassf too low", dspPatch{BassFreq: fptr(59)}},
		{"bassf too high", dspPatch{BassFreq: fptr(201)}},
		{"width too low", dspPatch{Width: fptr(49)}},
		{"width too high", dspPatch{Width: fptr(201)}},
		{"out too high", dspPatch{Out: fptr(12.1)}},
	}
	for _, c := range cases {
		if err := e.setDSP(c.p); err == nil {
			t.Fatalf("%s: 应被拒绝", c.name)
		}
	}
	d := e.snapshot()["dsp"].(DSPConfig)
	if d != defaultDSP() {
		t.Fatalf("拒绝后不应改动 DSP: %+v", d)
	}
	// 部分更新只改提交的字段
	if err := e.setDSP(dspPatch{Bass: fptr(4)}); err != nil {
		t.Fatalf("部分更新失败: %v", err)
	}
	d = e.snapshot()["dsp"].(DSPConfig)
	if d.Bass != 4 || d.Width != 100 || d.BassFreq != 100 || d.Preamp != 0 || d.Out != 0 {
		t.Fatalf("部分更新污染其它字段: %+v", d)
	}
}

// r60：旧版 eq.json 没有 dsp 字段时补安全默认（宽 100%、低音分频 100Hz）。
func TestEQDSPLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"preset":"custom","custom":[-6,-2,3,2,-2,0.5,2,2.5,2,1.5]}`
	if err := os.WriteFile(filepath.Join(dir, "eq.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEQStore(dir)
	d := e.snapshot()["dsp"].(DSPConfig)
	if d.Width != 100 || d.BassFreq != 100 || d.Preamp != 0 || d.Bass != 0 || d.Out != 0 {
		t.Fatalf("旧版 eq.json 迁移后 DSP 默认值异常: %+v", d)
	}
}
