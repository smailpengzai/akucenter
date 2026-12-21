package music

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Source 是一条自定义音源。脚本本体存在 sources/<ID>.js，
// 索引存 sources.json，升级包覆盖时不会丢用户自己导入的音源。
type Source struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Author      string   `json:"author"`
	Homepage    string   `json:"homepage"`
	Description string   `json:"description"`
	URL         string   `json:"url"`  // 导入来源，可为空（本地上传）
	File        string   `json:"file"` // 脚本文件名（不含目录）
	Enabled     bool     `json:"enabled"`
	Platforms   []string `json:"platforms"`
	Size        int      `json:"size"`
	AddedAt     string   `json:"added_at"`
	Error       string   `json:"error,omitempty"`
}

type sourceIndex struct {
	List []Source `json:"list"`
}

// SourceStore 管理自定义音源脚本。
type SourceStore struct {
	mu      sync.Mutex
	dir     string
	idxPath string
	list    []Source
	client  *http.Client
}

func newSourceStore(dir string, client *http.Client) *SourceStore {
	s := &SourceStore{
		dir:     filepath.Join(dir, "sources"),
		idxPath: filepath.Join(dir, "sources.json"),
		client:  client,
	}
	_ = os.MkdirAll(s.dir, 0o755)
	s.load()
	// M22-r24：不再自动导入任何默认音源。空库就让它是空的，
	// 控制台会提示去「导入音源」，用哪个版本由用户决定。
	return s
}

func (s *SourceStore) load() {
	b, err := os.ReadFile(s.idxPath)
	if err != nil {
		return
	}
	var idx sourceIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		log.Printf("[music] 音源索引解析失败: %v", err)
		return
	}
	s.mu.Lock()
	s.list = idx.List
	s.mu.Unlock()
}

func (s *SourceStore) saveLocked() {
	b, err := json.MarshalIndent(sourceIndex{List: s.list}, "", "  ")
	if err != nil {
		return
	}
	tmp := s.idxPath + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		log.Printf("[music] 写音源索引失败: %v", err)
		return
	}
	_ = os.Rename(tmp, s.idxPath)
}

// looksLikeLXSource 粗判一段脚是不是 LX 自定义音源：
// 既要有 lx 句柄（globalThis.lx / globalThis["lx"] / 解构后的裸 lx），
// 又要有事件协议痕迹（EVENT_NAMES / inited / request / on(send)）。
// 只做宽松筛查，真正的成败由浏览器宿主执行 handler 时决定。
func looksLikeLXSource(script string) bool {
	hasLX := strings.Contains(script, "globalThis.lx") ||
		strings.Contains(script, `globalThis["lx"]`) ||
		strings.Contains(script, "globalThis['lx']") ||
		strings.Contains(script, "global.lx")
	if !hasLX {
		// 混淆脚本常写成 const { EVENT_NAMES, request, on, send } = lx;
		if !strings.Contains(script, "= lx") && !strings.Contains(script, "(lx)") {
			return false
		}
	}
	for _, token := range []string{"EVENT_NAMES", "inited", "musicUrl", "'request'", `"request"`} {
		if strings.Contains(script, token) {
			return true
		}
	}
	return false
}

// looksLikeObfuscatedJS 是混淆音源的兜底判据：javascript-obfuscator 这类工具会把
// lx 句柄、事件名、接口名全部编码进字符串表，静态一个都搜不到（独家音源 v8 就是），
// 但脚本本身仍然是「往 globalThis 挂东西 + 一堆函数」的普通 JS。
func looksLikeObfuscatedJS(script string) bool {
	if strings.Contains(script, "<script") || strings.Contains(script, "</html>") {
		return false
	}
	hasGlobal := strings.Contains(script, "globalThis") || strings.Contains(script, "window.") ||
		strings.Contains(script, `["lx"]`) || strings.Contains(script, `['lx']`)
	hasCode := strings.Contains(script, "function") || strings.Contains(script, "=>") ||
		strings.Contains(script, "var ")
	return hasGlobal && hasCode
}

var metaRE = regexp.MustCompile(`(?m)^\s*(?://|\*|/\*)?\s*@(name|version|author|homepage|description)\s+(.+?)\s*$`)

func parseSourceMeta(script string) map[string]string {
	out := map[string]string{}
	head := script
	if len(head) > 4096 {
		head = head[:4096]
	}
	for _, m := range metaRE.FindAllStringSubmatch(head, -1) {
		key := m[1]
		if _, ok := out[key]; !ok {
			out[key] = strings.TrimSpace(m[2])
		}
	}
	return out
}

func sourceID(script string) string {
	h := sha1.Sum([]byte(script))
	return hex.EncodeToString(h[:])[:12]
}

func (s *SourceStore) add(script, fromURL, fallbackName string) (Source, error) {
	// M22-r25：不能 TrimSpace——混淆音源会把整段脚本文本（含首尾空白）做哈希当密钥
	// 签名发给服务端，少一个换行就会被判成「脚本被篡改」。
	if strings.TrimSpace(script) == "" {
		return Source{}, errors.New("音源脚本为空")
	}
	if len(script) > 2<<20 {
		return Source{}, errors.New("音源脚本超过 2MB")
	}
	meta := parseSourceMeta(script)
	name := meta["name"]
	if name == "" {
		name = fallbackName
	}
	if name == "" {
		name = "自定义音源"
	}
	// 音源脚本靠 lx 事件协议注册，做一次粗校验避免误传 HTML / zip / 二进制。
	// 混淆脚本常用 globalThis["lx"] 或全局 lx 变量，仅匹配字面量 globalThis.lx
	// 会误杀；这里放宽到「出现 lx + 事件/请求协议特征」，同时挡住 PK(zip) 与 HTML。
	if strings.HasPrefix(script, "PK\x03\x04") || strings.HasPrefix(strings.TrimSpace(script), "<!DOCTYPE") ||
		strings.HasPrefix(strings.TrimSpace(script), "<html") {
		return Source{}, errors.New("下载到的是 zip / HTML，不是有效的 JS 音源脚本")
	}
	if strings.ContainsRune(script, 0) {
		return Source{}, errors.New("下载到的是二进制文件，不是 JS 音源脚本")
	}
	// M22-r25：混淆过的音源静态搜不到 lx 协议特征，不能再一票否决，
	// 否则独家音源 v8 这种「落雪能用」的脚本会被挡在导入这一步。
	if !looksLikeLXSource(script) && !looksLikeObfuscatedJS(script) {
		return Source{}, errors.New("这不像 LX Music 自定义音源脚本（既没有 lx 事件协议，也不像被混淆的 JS）")
	}
	id := sourceID(script)
	file := id + ".js"
	path := filepath.Join(s.dir, file)
	if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
		return Source{}, fmt.Errorf("保存音源失败: %w", err)
	}
	platforms := []string{}
	for _, p := range []string{"wy", "tx", "kg", "kw", "mg", "qs", "local"} {
		if strings.Contains(script, "'"+p+"'") || strings.Contains(script, `"`+p+`"`) {
			platforms = append(platforms, p)
		}
	}
	v := Source{
		ID: id, Name: name, Version: meta["version"], Author: meta["author"],
		Homepage: meta["homepage"], Description: meta["description"],
		URL: fromURL, File: file, Enabled: true, Platforms: platforms,
		Size: len(script), AddedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	s.mu.Lock()
	for i := range s.list {
		if s.list[i].ID == id {
			s.list[i] = v
			s.saveLocked()
			s.mu.Unlock()
			return v, nil
		}
	}
	s.list = append(s.list, v)
	s.saveLocked()
	s.mu.Unlock()
	return v, nil
}

func (s *SourceStore) importURL(url, fallbackName string) (Source, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return Source{}, errors.New("音源地址必须是 http/https")
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return Source{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; akucenter/1.0)")
	resp, err := s.client.Do(req)
	if err != nil {
		return Source{}, fmt.Errorf("下载音源失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Source{}, fmt.Errorf("下载音源失败: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return Source{}, err
	}
	return s.add(string(b), url, fallbackName)
}

// List 返回音源列表副本。
func (s *SourceStore) List() []Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Source, len(s.list))
	copy(out, s.list)
	return out
}

// Script 读取某条音源的脚本内容。
func (s *SourceStore) Script(id string) (string, error) {
	s.mu.Lock()
	var file string
	for _, v := range s.list {
		if v.ID == id {
			file = v.File
			break
		}
	}
	s.mu.Unlock()
	if file == "" {
		return "", errors.New("音源不存在")
	}
	// 只允许索引里登记过的文件名，杜绝路径穿越。
	if filepath.Base(file) != file || !strings.HasSuffix(file, ".js") {
		return "", errors.New("非法音源文件")
	}
	b, err := os.ReadFile(filepath.Join(s.dir, file))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (s *SourceStore) toggle(id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.list {
		if s.list[i].ID == id {
			s.list[i].Enabled = enabled
			s.saveLocked()
			return nil
		}
	}
	return errors.New("音源不存在")
}

func (s *SourceStore) remove(id string) error {
	s.mu.Lock()
	for i, v := range s.list {
		if v.ID == id {
			s.list = append(s.list[:i], s.list[i+1:]...)
			s.saveLocked()
			s.mu.Unlock()
			_ = os.Remove(filepath.Join(s.dir, v.File))
			return nil
		}
	}
	s.mu.Unlock()
	return errors.New("音源不存在")
}

func (s *SourceStore) reorder(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rank := map[string]int{}
	for i, id := range ids {
		rank[id] = i
	}
	sort.SliceStable(s.list, func(i, j int) bool {
		ri, oki := rank[s.list[i].ID]
		rj, okj := rank[s.list[j].ID]
		if !oki && !okj {
			return false
		}
		if !oki {
			return false
		}
		if !okj {
			return true
		}
		return ri < rj
	})
	s.saveLocked()
}

func (p *Player) registerSources(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "list": p.sources.List()})
	})
	m.HandleFunc("POST /api/music/sources/import", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL    string `json:"url"`
			Name   string `json:"name"`
			Script string `json:"script"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var v Source
		var err error
		if body.Script != "" {
			v, err = p.sources.add(body.Script, body.URL, body.Name)
		} else if body.URL != "" {
			v, err = p.sources.importURL(body.URL, body.Name)
		} else {
			err = errors.New("请提供音源 URL 或脚本内容")
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "source": v, "list": p.sources.List()})
	})
	m.HandleFunc("POST /api/music/sources/toggle", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := p.sources.toggle(body.ID, body.Enabled); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": p.sources.List()})
	})
	m.HandleFunc("POST /api/music/sources/delete", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := p.sources.remove(body.ID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": p.sources.List()})
	})
	m.HandleFunc("POST /api/music/sources/reorder", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs []string `json:"ids"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		p.sources.reorder(body.IDs)
		writeJSON(w, map[string]any{"ok": true, "list": p.sources.List()})
	})
	// 返回脚本文本给浏览器宿主执行。Content-Type 用 javascript 便于调试。
	m.HandleFunc("GET /api/music/script", func(w http.ResponseWriter, r *http.Request) {
		b, err := p.sources.Script(r.URL.Query().Get("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, b)
	})
}
