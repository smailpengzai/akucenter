package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// r31：/api/power 必须严格校验 action —— 拼错一个字母就下电，
// 事后排查非常痛苦；同时要保证「先停播放（OnPower）再执行」的顺序。
func TestPowerActionValidation(t *testing.T) {
	var fired []string
	oldRun := runPowerFn
	runPowerFn = func(a string) { fired = append(fired, a) }
	defer func() { runPowerFn = oldRun }()

	stopped := 0
	c := &Controller{OnPower: func(string) error {
		stopped++
		return nil
	}}
	m := http.NewServeMux()
	c.registerPower(m)

	post := func(body string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/power", strings.NewReader(body))
		m.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := post(`{"action":"reboot"}`); code != http.StatusOK {
		t.Fatalf("合法 reboot 应 200，得到 %d", code)
	}
	if len(fired) != 1 || fired[0] != "reboot" {
		t.Fatalf("应执行 reboot，得到 %v", fired)
	}
	if stopped != 1 {
		t.Fatalf("执行前必须先停播放，OnPower 调用 %d 次", stopped)
	}

	// 大小写与空格要归一化，避免前端传 "Reboot " 就被拒。
	if code := post(`{"action":" PowerOff "}`); code != http.StatusOK {
		t.Fatalf("大小写/空格应归一化，得到 %d", code)
	}
	if len(fired) != 2 || fired[1] != "poweroff" {
		t.Fatalf("应执行 poweroff，得到 %v", fired)
	}

	// 非法 / 危险动作一律 400，且绝不能落到执行层。
	for _, bad := range []string{`{"action":""}`, `{"action":"halt"}`, `{"action":"rm -rf /"}`} {
		if code := post(bad); code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得到 %d", bad, code)
		}
	}
	if len(fired) != 2 || stopped != 2 {
		t.Fatalf("非法动作不能执行：fired=%v stopped=%d", fired, stopped)
	}
}

// 命令表：reboot / poweroff 都要有 systemctl 与兜底两条，顺序不能反。
func TestPowerCommands(t *testing.T) {
	for action, first := range map[string]string{"reboot": "systemctl", "poweroff": "systemctl"} {
		cmds := powerCommands(action)
		if len(cmds) < 2 {
			t.Fatalf("%s 应有兜底命令，得到 %v", action, cmds)
		}
		if cmds[0][0] != first {
			t.Fatalf("%s 应优先 systemctl，得到 %v", action, cmds[0])
		}
		if cmds[len(cmds)-1][0] != action {
			t.Fatalf("%s 最后一条应是裸 %s，得到 %v", action, action, cmds[len(cmds)-1])
		}
	}
	if powerCommands("halt") != nil {
		t.Fatal("未知动作不应返回命令")
	}
}

// /api/sysload 至少要能返回 200 且字段齐全（非 Linux 下 available=false）。
func TestSysloadEndpoint(t *testing.T) {
	c := &Controller{}
	m := http.NewServeMux()
	c.registerPower(m)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sysload", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("sysload 应 200，得到 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, k := range []string{"cpu_percent", "mem_percent", "mem_total_mb", "load1"} {
		if !strings.Contains(body, k) {
			t.Fatalf("响应缺少 %s: %s", k, body)
		}
	}
}
