package music

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// r62：队列里下一首链接已过期，但整首已在缓存池里 → 直接衔接本地 file://，
// 不再等控制端/兜底重新取链。
func TestPlanExitCachedR62(t *testing.T) {
	now := int64(1800000000)
	stale := Song{ID: "x", Name: "过期曲", URL: "https://cdn/x.flac", ResolvedAt: now - queueURLMaxAge - 10}
	st := State{Index: 0, Queue: []Song{{ID: "cur"}, stale}}
	// 未缓存且过期 → 仍请控制端解析
	if plan, _ := planExitCached(st, true, false, 0, now, false); !plan.AutoNext || plan.DirectNext {
		t.Fatalf("过期未缓存应 AutoNext: %+v", plan)
	}
	// 已完整缓存 → 直接衔接
	plan, _ := planExitCached(st, true, false, 0, now, true)
	if !plan.DirectNext || plan.AutoNext || plan.NextIdx != 1 {
		t.Fatalf("已缓存应 DirectNext: %+v", plan)
	}
	// URL 为空但已缓存同样直接衔接
	st.Queue[1].URL = ""
	if plan, _ := planExitCached(st, true, false, 0, now, true); !plan.DirectNext || plan.AutoNext {
		t.Fatalf("空链接但已缓存应 DirectNext: %+v", plan)
	}
	// 兜底仍保持原语义（不传 cached）
	if plan, _ := planExit(st, true, false, 0, now); plan.DirectNext {
		t.Fatalf("planExit 不应受缓存影响: %+v", plan)
	}
}

// r62：兜底要同时接管「空链接」和「已过期链接」。
func TestNeedFallbackResolveR62(t *testing.T) {
	now := int64(1800000000)
	if !needFallbackResolve(Song{URL: ""}, now) {
		t.Fatal("空链接需要兜底")
	}
	if !needFallbackResolve(Song{URL: "https://a", ResolvedAt: now - queueURLMaxAge - 1}, now) {
		t.Fatal("过期链接需要兜底")
	}
	if !needFallbackResolve(Song{URL: "https://a", ResolvedAt: 0}, now) {
		t.Fatal("没有解析时间的链接需要兜底")
	}
	if needFallbackResolve(Song{URL: "https://a", ResolvedAt: now - 60}, now) {
		t.Fatal("新鲜链接不需要兜底")
	}
}

// r62：兜底取链期间延长「等下一首」超时，最多延两次。
func TestExtendNextWaitR62(t *testing.T) {
	if !shouldExtendNextWait(true, 0, fallbackMaxExtend) {
		t.Fatal("兜底进行中应延长")
	}
	if shouldExtendNextWait(false, 0, fallbackMaxExtend) {
		t.Fatal("兜底未进行不应延长")
	}
	if shouldExtendNextWait(true, fallbackMaxExtend, fallbackMaxExtend) {
		t.Fatal("超过次数上限不应再延长")
	}
}

// r62：完整缓存条目在 URL 为空 / 过期时仍能被识别并可本地起播。
func TestCompleteEntryForR62(t *testing.T) {
	dir := t.TempDir()
	cm := &cacheManager{
		dir: dir, items: make(map[string]*cacheEntry),
		client: &http.Client{},
	}
	s := Song{ID: "cached-1", Name: "已缓存", Singer: "某人", Source: "wy", Quality: "master"}
	key := songCacheKey(s)
	path := filepath.Join(dir, key+".bin")
	data := []byte("fake-flac-data-1234567890")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	done := path + doneSuffix
	if err := os.WriteFile(done, []byte(strconv.Itoa(len(data))), 0644); err != nil {
		t.Fatal(err)
	}
	cm.scanExisting()
	if e := cm.completeEntryFor(s); e == nil || e.path != path {
		t.Fatalf("应命中完整缓存: %+v", e)
	}
	// URL 为空、过期时间戳都不影响缓存命中（key 与 URL 无关）
	s2 := s
	s2.URL = "https://expired.example/x.flac"
	s2.ResolvedAt = time.Now().Add(-time.Hour).Unix()
	if e := cm.completeEntryFor(s2); e == nil {
		t.Fatal("过期链接也应命中完整缓存")
	}
	// 文件被外部删掉 → 不应误报命中
	_ = os.Remove(path)
	if e := cm.completeEntryFor(s); e != nil {
		t.Fatal("文件被删后不应命中")
	}
}
