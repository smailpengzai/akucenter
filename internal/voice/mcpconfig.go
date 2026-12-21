package voice

// 小智 MCP 接入点的本地配置。
//
// 地址里带 token（`wss://api.xiaozhi.me/mcp/?token=<JWT>`），原来只写在
// akuzhi.env 的 AKUZHI_MCP 里 —— 改一次要 ssh 上去编辑文件再重启服务，
// 手机上根本改不了。r51 起落到安装目录的 mcp.json，网页保存后热重连：
//
//	文件（网页保存的）  >  AKUZHI_MCP 环境变量  >  空（不启用）
//
// 首次启动时如果文件还没有、env 里却有值，会把 env 的值导入文件（source=env），
// 之后网页改了就是改文件，env 不再覆盖 —— 否则用户改完网页、重启又变回去。

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const mcpConfigFile = "mcp.json"

// MCPConfig 是 mcp.json 的内容。
type MCPConfig struct {
	URL     string `json:"url"`
	Source  string `json:"source,omitempty"`  // env / web：这个值最初从哪来
	Updated string `json:"updated,omitempty"` // 最后保存时间 HH:MM:SS
}

// MCPConfigPath 返回配置文件的绝对路径。
func MCPConfigPath(dir string) string { return filepath.Join(dir, mcpConfigFile) }

// LoadMCPConfig 读配置；文件不存在或损坏都返回零值（不启用），不报错。
func LoadMCPConfig(dir string) MCPConfig {
	var c MCPConfig
	b, err := os.ReadFile(MCPConfigPath(dir))
	if err != nil {
		return MCPConfig{}
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return MCPConfig{}
	}
	c.URL = strings.TrimSpace(c.URL)
	return c
}

// LoadMCPURL 只要地址。
func LoadMCPURL(dir string) string { return LoadMCPConfig(dir).URL }

// SaveMCPConfig 原子写入：先写 .tmp 再 rename，掉电不会留下半截 JSON。
func SaveMCPConfig(dir string, c MCPConfig) error {
	c.URL = strings.TrimSpace(c.URL)
	c.Updated = time.Now().Format("15:04:05")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := MCPConfigPath(dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, MCPConfigPath(dir))
}

// SaveMCPURL 保存网页提交的地址。
func SaveMCPURL(dir, u string) error {
	return SaveMCPConfig(dir, MCPConfig{URL: strings.TrimSpace(u), Source: "web"})
}

// MaskMCP 把 token 值换成 `abcd…wxyz`。日志、状态行都用它 ——
// 整串 JWT 落到日志或屏幕上没有任何好处，反而容易随截图外泄。
func MaskMCP(u string) string {
	if u == "" {
		return ""
	}
	const key = "token="
	i := strings.Index(u, key)
	if i < 0 {
		return u
	}
	start := i + len(key)
	end := len(u)
	if j := strings.IndexByte(u[start:], '&'); j >= 0 {
		end = start + j
	}
	tok := u[start:end]
	if tok == "" {
		return u
	}
	if len(tok) <= 8 {
		return u[:start] + strings.Repeat("*", len(tok)) + u[end:]
	}
	return u[:start] + tok[:4] + "…" + tok[len(tok)-4:] + u[end:]
}

// ValidMCPURL 校验用户填的地址：空串表示关闭，其余必须是 ws:// 或 wss://。
// 只做形状校验，不联网 —— 地址通不通由重连结果说话。
func ValidMCPURL(u string) error {
	u = strings.TrimSpace(u)
	if u == "" {
		return nil
	}
	switch {
	case strings.HasPrefix(u, "wss://"):
		return nil
	case strings.HasPrefix(u, "ws://"):
		return nil
	}
	return errors.New("地址必须以 wss:// 或 ws:// 开头")
}
