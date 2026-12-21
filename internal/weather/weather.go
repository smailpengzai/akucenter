// Package weather 对接中国气象局 nmc.cn，实况缺失时回退到当天预报。
package weather

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Info struct {
	City      string
	Text      string
	Publish   string
	Temp      float64
	Humidity  float64
	Icon      string // 图标代码，如 "7"
	IconPath  string
	UpdatedAt time.Time
	Source    string // real / forecast-day / forecast-night
	Err       string
	OK        bool
}

type strNum string

func (s *strNum) UnmarshalJSON(b []byte) error {
	v := strings.Trim(string(b), `"`)
	if v == "null" {
		v = ""
	}
	*s = strNum(v)
	return nil
}

type wx struct {
	Info        string  `json:"info"`
	Img         strNum  `json:"img"`
	Temperature float64 `json:"temperature"`
	Humidity    float64 `json:"humidity"`
}

type wxPred struct {
	Info        string `json:"info"`
	Img         strNum `json:"img"`
	Temperature string `json:"temperature"`
}

type resp struct {
	Data struct {
		Real struct {
			Station struct {
				City     string `json:"city"`
				Province string `json:"province"`
			} `json:"station"`
			PublishTime string `json:"publish_time"`
			Weather     wx     `json:"weather"`
		} `json:"real"`
		Predict struct {
			PublishTime string `json:"publish_time"`
			Detail      []struct {
				Day struct {
					Weather wxPred `json:"weather"`
				} `json:"day"`
				Night struct {
					Weather wxPred `json:"weather"`
				} `json:"night"`
			} `json:"detail"`
		} `json:"predict"`
	} `json:"data"`
}

type Client struct {
	Station string
	IconDir string
	HTTP    *http.Client
	mu      sync.RWMutex
	cur     Info
	// M20-r2：开机联网慢（DNS 未就绪）时首次 Refresh 会失败，旧逻辑要等
	// 整整一个 -refresh 周期（10 分钟）才再试，这段时间屏幕天气是空的。
	// attempts 记录累计尝试次数；wake 让切城市时立刻打断等待重新拉取。
	attempts int
	wake     chan struct{}
}

func NewClient(station, iconDir string) *Client {
	return &Client{
		Station: station,
		IconDir: iconDir,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
		cur:     Info{City: "—", Text: "获取中…", Temp: 0, Humidity: 0, Err: "尚未获取"},
		wake:    make(chan struct{}, 1),
	}
}

func (c *Client) Current() Info {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cur
}

// Wake 让刷新循环立刻重跑一次（切城市时用），不打断正在进行的请求。
func (c *Client) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// BootStatus 给 /api/state 看开机天气重试进度。
// ready 表示「曾经成功获取过」，之后即使某次刷新失败也会保留上次数据。
func (c *Client) BootStatus() (ready bool, attempts int, lastErr string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cur.OK, c.attempts, c.cur.Err
}

// sleepOrWake 等待 d，被 Wake 打断时返回 false（调用方立即重刷）。
func (c *Client) sleepOrWake(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.wake:
		return false
	case <-t.C:
		return true
	}
}

// Run 是常驻天气刷新循环：
//   - 首次成功前：按 retry 起点指数退避到 maxRetry，一直重试，绝不空等 10 分钟；
//   - 成功后：回到 refresh 周期；
//   - 已有数据但刷新失败：保留上次数据，1 分钟后再试（网络抖动快速恢复）；
//   - Wake()：切城市立即重拉，并重新进入「未就绪就一直重试」的状态。
func (c *Client) Run(refresh, retry, maxRetry time.Duration, logf func(string, ...any)) {
	if refresh < time.Minute {
		refresh = time.Minute
	}
	if retry < time.Second {
		retry = time.Second
	}
	if maxRetry < retry {
		maxRetry = retry
	}
	if maxRetry > refresh {
		maxRetry = refresh
	}
	wait := retry
	for {
		wasOK := c.Current().OK
		// M20-r2：每次尝试先丢掉旧的 keep-alive 连接。开机时 DNS 可能被
		// 劫持 / 解析到门户页 / 指向错误地址，若不清理连接池，网络恢复后
		// Transport 仍会复用那条旧连接，重试再多也拿不到真实天气数据。
		// 天气每 10 分钟才拉一次，重建一次 TCP 连接的开销可以忽略。
		if c.HTTP != nil {
			c.HTTP.CloseIdleConnections()
		}
		info, err := c.Refresh()
		_, n, _ := c.BootStatus()
		if err != nil {
			if !info.OK {
				logf("开机天气获取失败(第 %d 次)，%s 后重试: %v", n, wait, err)
				if c.sleepOrWake(wait) {
					wait *= 2
					if wait > maxRetry {
						wait = maxRetry
					}
				}
				continue
			}
			logf("天气刷新失败(保留上次数据): %v", err)
			c.sleepOrWake(time.Minute)
			continue
		}
		if !wasOK {
			logf("开机天气已就绪(第 %d 次尝试): %s", n, info.String())
		} else {
			logf("天气更新: %s", info.String())
		}
		wait = retry // 下次网络抖动重新从短间隔开始
		c.sleepOrWake(refresh)
	}
}

// SetStation 供控制面切换天气城市时调用；与 Refresh 里的读取共用同一把锁。
func (c *Client) SetStation(s string) {
	c.mu.Lock()
	c.Station = s
	c.mu.Unlock()
}

func (c *Client) station() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Station
}

// SetSample 给离线预览用一份固定数据，不发起任何网络请求。
func (c *Client) SetSample(iconPath string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = Info{
		City: "广州", Text: "小雨", Publish: "2026-11-05 12:00",
		Temp: 28.9, Humidity: 72, Icon: "7", IconPath: iconPath,
		UpdatedAt: time.Now(), Source: "sample", OK: true,
	}
}

func validIcon(s string) bool {
	if s == "" || s == "9999" || s == "-" || s == "null" || s == "nan" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validText(s string) bool {
	return s != "" && s != "-" && s != "9999" && s != "null" && s != "nan"
}

// iconPath 先找本地缓存，没有则从 nmc.cn 下载（40x40 PNG）。
func (c *Client) iconPath(code string) string {
	if !validIcon(code) {
		return ""
	}
	p := filepath.Join(c.IconDir, code+".png")
	if st, err := os.Stat(p); err == nil && st.Size() > 128 {
		return p
	}
	url := "http://image.nmc.cn/assets/img/w/40x40/4/" + code + ".png"
	r, err := c.HTTP.Get(url)
	if err != nil {
		return p
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return p
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 256*1024))
	if err != nil || len(b) < 128 {
		return p
	}
	_ = os.MkdirAll(c.IconDir, 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, p)
	}
	return p
}

func (c *Client) Refresh() (Info, error) {
	c.mu.Lock()
	c.attempts++
	c.mu.Unlock()
	url := "http://www.nmc.cn/rest/weather?stationid=" + c.station()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "akucenter/0.1")
	r, err := c.HTTP.Do(req)
	if err != nil {
		return c.fail(err.Error()), err
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		return c.fail(err.Error()), err
	}
	var d resp
	if err := json.Unmarshal(body, &d); err != nil {
		return c.fail("JSON: " + err.Error()), err
	}

	real := d.Data.Real
	info := Info{
		City:      real.Station.City,
		Publish:   real.PublishTime,
		Temp:      real.Weather.Temperature,
		Humidity:  real.Weather.Humidity,
		UpdatedAt: time.Now(),
		Source:    "real",
	}
	if info.City == "" {
		info.City = "—"
	}
	text, icon := string(real.Weather.Info), string(real.Weather.Img)
	if !validText(text) || !validIcon(icon) {
		if len(d.Data.Predict.Detail) > 0 {
			day := d.Data.Predict.Detail[0].Day.Weather
			night := d.Data.Predict.Detail[0].Night.Weather
			if !validText(text) {
				if validText(day.Info) {
					text, info.Source = day.Info, "forecast-day"
				} else if validText(night.Info) {
					text, info.Source = night.Info, "forecast-night"
				}
			}
			if !validIcon(icon) {
				if validIcon(string(day.Img)) {
					icon, info.Source = string(day.Img), "forecast-day"
				} else if validIcon(string(night.Img)) {
					icon, info.Source = string(night.Img), "forecast-night"
				}
			}
			if info.Publish == "" {
				info.Publish = d.Data.Predict.PublishTime
			}
		}
	}
	info.Text = text
	if info.Text == "" {
		info.Text = "—"
	}
	info.Icon = icon
	info.IconPath = c.iconPath(icon)
	info.OK = true
	info.Err = ""

	c.mu.Lock()
	c.cur = info
	c.mu.Unlock()
	return info, nil
}

func (c *Client) fail(msg string) Info {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur.OK {
		c.cur.Err = msg // 保留上一次成功的数据
	} else {
		c.cur.Err = msg
	}
	return c.cur
}

func (i Info) String() string {
	return fmt.Sprintf("%s %s %.1f°C %.0f%% 图标=%s 来源=%s 发布=%s",
		i.City, i.Text, i.Temp, i.Humidity, i.Icon, i.Source, i.Publish)
}
