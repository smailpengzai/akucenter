// Package uac 管理「USB 声卡直放」：把 AKU 变成电脑的 USB 音箱
// （建立 UAC gadget + arecord | aplay 环回）。
//
// M20-r2 之前这个功能只能由原厂 sys_boot 的 GAudio 按键页拉起；
// sysboot.service 停用后按键不再有进程接管，USB 音箱就再也叫不醒了。
// 现在改成一条独立的启动路径：优先用 aku-uac.service（systemd 管生命周期，
// akucenter 重启也不会把它带走），单元不存在时（测试机 / 虚拟画布）退回
// 直接跑包内脚本。控制台按钮、机身电源键四连击、Web API 都走这里。
package uac

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

type Manager struct {
	Unit string // systemd 单元名，如 "aku-uac"
	Dir  string // 脚本目录（单元不存在时的回退）
	mu   sync.Mutex
}

func New(unit, dir string) *Manager {
	return &Manager{Unit: unit, Dir: dir}
}

func unitAvailable(unit string) bool {
	if unit == "" {
		return false
	}
	return exec.Command("systemctl", "cat", unit).Run() == nil
}

// Running 通过 /proc 找 arecord 进程，和仲裁器对 UAC 的探测口径一致。
func (m *Manager) Running() bool {
	ds, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, d := range ds {
		if !d.IsDir() || !allDigits(d.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", d.Name(), "comm"))
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == "arecord" {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (m *Manager) Mode() string {
	if unitAvailable(m.Unit) {
		return "systemd"
	}
	return "script"
}

func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Running() {
		return nil
	}
	if unitAvailable(m.Unit) {
		out, err := exec.Command("systemctl", "start", m.Unit).CombinedOutput()
		if err != nil {
			return fmt.Errorf("启动 %s 失败: %v %s", m.Unit, err, strings.TrimSpace(string(out)))
		}
		log.Printf("USB 声卡直放: 已启动 %s", m.Unit)
		return nil
	}
	// 回退：直接跑包内 audio_start.sh（后台常驻，日志落到临时文件）
	sh := filepath.Join(m.Dir, "audio_start.sh")
	if _, err := os.Stat(sh); err != nil {
		return fmt.Errorf("找不到 %s，且没有 %s 单元", sh, m.Unit)
	}
	f, err := os.OpenFile(filepath.Join(os.TempDir(), "aku-uac.log"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	cmd := exec.Command("bash", sh)
	cmd.Dir = m.Dir
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		f.Close()
		return fmt.Errorf("启动 audio_start.sh 失败: %w", err)
	}
	go func() {
		defer f.Close()
		_ = cmd.Wait()
	}()
	log.Printf("USB 声卡直放: 无 %s 单元，已按脚本方式启动", m.Unit)
	return nil
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if unitAvailable(m.Unit) {
		out, err := exec.Command("systemctl", "stop", m.Unit).CombinedOutput()
		if err != nil {
			return fmt.Errorf("停止 %s 失败: %v %s", m.Unit, err, strings.TrimSpace(string(out)))
		}
		log.Printf("USB 声卡直放: 已停止 %s", m.Unit)
		return nil
	}
	sh := filepath.Join(m.Dir, "aku-uac-stop.sh")
	if _, err := os.Stat(sh); err == nil {
		if err := exec.Command("bash", sh).Run(); err != nil {
			return fmt.Errorf("停止脚本失败: %w", err)
		}
	} else {
		sh = filepath.Join(m.Dir, "audio_stop.sh")
		if err := exec.Command("bash", sh).Run(); err != nil {
			return fmt.Errorf("audio_stop.sh 失败: %w", err)
		}
	}
	log.Printf("USB 声卡直放: 已按脚本方式停止")
	return nil
}

func (m *Manager) Toggle() (bool, error) {
	if m.Running() {
		return false, m.Stop()
	}
	return true, m.Start()
}

func (m *Manager) State() map[string]any {
	return map[string]any{
		"running":        m.Running(),
		"unit":           m.Unit,
		"unit_available": unitAvailable(m.Unit),
		"mode":           m.Mode(),
		"script_dir":     m.Dir,
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// Register 挂到 akucenter 共用的 mux 上，:8090 与 :8080 都能调。
func (m *Manager) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/uac/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, m.State())
	})
	mux.HandleFunc("POST /api/uac/start", func(w http.ResponseWriter, r *http.Request) {
		if err := m.Start(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": "USB 声卡直放已启动", "state": m.State()})
	})
	mux.HandleFunc("POST /api/uac/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := m.Stop(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": "USB 声卡直放已停止", "state": m.State()})
	})
}
