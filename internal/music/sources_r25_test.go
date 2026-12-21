// M22-r25 回归：混淆音源（独家音源 v8 这类）静态搜不到 lx 协议特征，
// 导入时不能再被 looksLikeLXSource 一票否决。
package music

import (
	"net/http"
	"strings"
	"testing"
)

const obfuscatedSample = `/*!
 * @name 独家音源
 * @version 8
 */
globalThis['SERVER_SCRIPT_CONFIG'] = {"apiUrl":"https://example.invalid"};
;(function (a,b,c){return c=function(d,e){return d^e},function(f){var g=function(){return 1};return g}})()
`

func TestLooksLikeObfuscatedJS(t *testing.T) {
	if looksLikeLXSource(obfuscatedSample) {
		t.Fatal("混淆样本不该被认成明文 lx 协议脚本")
	}
	if !looksLikeObfuscatedJS(obfuscatedSample) {
		t.Fatal("混淆样本应被兜底判据接受")
	}
	if looksLikeObfuscatedJS(`<html><body><script>var a=1</script></body></html>`) {
		t.Fatal("HTML 不该被当成 JS 音源")
	}
	if looksLikeObfuscatedJS("PK\x03\x04binary") {
		t.Fatal("zip 不该被当成 JS 音源")
	}
}

func TestAddAcceptsObfuscatedSource(t *testing.T) {
	store := newSourceStore(t.TempDir(), http.DefaultClient)
	src, err := store.add(obfuscatedSample, "", "")
	if err != nil {
		t.Fatalf("混淆音源应可导入，实际报错: %v", err)
	}
	if src.Name != "独家音源" {
		t.Fatalf("name 解析错误: %q", src.Name)
	}
	if got, err := store.Script(src.ID); err != nil || !strings.Contains(got, "SERVER_SCRIPT_CONFIG") {
		t.Fatalf("脚本回读失败: %v", err)
	}
}

func TestAddRejectsGarbage(t *testing.T) {
	store := newSourceStore(t.TempDir(), http.DefaultClient)
	for _, bad := range []string{"", "   ", "<!DOCTYPE html><html></html>", "PK\x03\x04zip"} {
		if _, err := store.add(bad, "", ""); err == nil {
			t.Fatalf("垃圾内容 %q 不应导入成功", bad)
		}
	}
}
