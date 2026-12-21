package music

import (
	"strings"
	"testing"
)

func TestLooksLikeLXSource(t *testing.T) {
	cases := []struct {
		name string
		code string
		want bool
	}{
		{"标准解构", `const { EVENT_NAMES, request, on, send } = globalThis.lx;`, true},
		{"globalThis.lx 直接", `globalThis.lx.on(globalThis.lx.EVENT_NAMES.request, h)`, true},
		{"括号写法", `globalThis["lx"].on(EVENT_NAMES.request, h)`, true},
		{"单引号括号", `globalThis['lx'].on(EVENT_NAMES.request, h)`, true},
		{"裸 lx 解构", `const { EVENT_NAMES, request, on, send } = lx;`, true},
		{"混淆无事件名", `const l=globalThis["lx"]; l.on("request",h)`, true},
		{"普通 JS", `function add(a,b){return a+b}`, false},
		{"HTML", `<html><body>404</body></html>`, false},
		{"空", ``, false},
	}
	for _, c := range cases {
		if got := looksLikeLXSource(c.code); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestBuiltinRepoIntegrity(t *testing.T) {
	if len(BuiltinRepo) != 20 {
		t.Fatalf("期望 20 条仓库音源，实际 %d", len(BuiltinRepo))
	}
	seen := map[string]bool{}
	groups := map[string]int{}
	for _, it := range BuiltinRepo {
		if !strings.HasPrefix(it.URL, "http") {
			t.Errorf("%s 的 URL 非法: %s", it.Name, it.URL)
		}
		if seen[it.URL] {
			t.Errorf("重复 URL: %s", it.URL)
		}
		seen[it.URL] = true
		groups[it.Group]++
	}
	if groups["推荐"] == 0 || groups["其他"] == 0 {
		t.Errorf("分组缺失: %v", groups)
	}
}

func TestAddRejectsZipAndAcceptsObfuscated(t *testing.T) {
	store := &SourceStore{dir: t.TempDir()}
	if _, err := store.add("PK\x03\x04garbage", "", "野花"); err == nil {
		t.Error("zip 内容应被拒绝")
	}
	v, err := store.add("/*!\n * @name 混淆源\n */\n const { EVENT_NAMES, request, on, send } = globalThis[\"lx\"]; on(EVENT_NAMES.request, h)", "", "")
	if err != nil {
		t.Fatalf("混淆写法应可接受: %v", err)
	}
	if v.Name != "混淆源" {
		t.Errorf("name=%q", v.Name)
	}
}
