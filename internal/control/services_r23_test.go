// Package control 的 r23 回归测试：服务状态查询不许再逐单元 fork systemctl。
package control

import (
	"testing"
	"time"
)

// r23：一次 systemctl 查多个单元，输出按入参顺序逐行返回。
// 这里只校验「不存在的命令 / 空单元列表」的兜底，真机行为在部署自检里验。
func TestSystemctlStatesEmpty(t *testing.T) {
	if got := systemctlStates("is-active", nil); len(got) != 0 {
		t.Fatalf("空单元列表应返回空 map，得到 %v", got)
	}
}

// r23：某个单元查不到时必须回落 unknown，而不是把整项丢掉或写空。
func TestServicesStatusNeverEmpty(t *testing.T) {
	c := New()
	st := c.ServicesStatus()
	if len(st) != len(c.Services) {
		t.Fatalf("返回项数 %d 与配置 %d 不一致", len(st), len(c.Services))
	}
	for _, s := range st {
		if s.Name == "" {
			t.Fatalf("存在空服务名: %+v", st)
		}
		if s.Status == "" {
			t.Fatalf("%s 状态为空，应回落 unknown", s.Name)
		}
	}
}

// r23：3 秒内重复查询必须命中缓存（不再起 systemctl），
// 缓存失效后 invalidateServices 能立刻让它重新采样。
func TestServicesCacheHit(t *testing.T) {
	c := New()
	first := c.ServicesStatus()

	start := time.Now()
	second := c.ServicesStatus()
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("缓存命中耗时 %v，说明又去 fork systemctl 了", d)
	}
	if len(second) != len(first) {
		t.Fatalf("缓存前后项数不一致: %d vs %d", len(first), len(second))
	}

	c.invalidateServices()
	c.svcMu.Lock()
	at := c.svcAt
	c.svcMu.Unlock()
	if !at.IsZero() {
		t.Fatalf("invalidateServices 后 svcAt 应清零，实际 %v", at)
	}
	if again := c.ServicesStatus(); len(again) != len(first) {
		t.Fatalf("失效后重查项数不一致: %d vs %d", len(again), len(first))
	}
}
