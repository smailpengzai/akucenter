package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"
)

// OTA 向官方接口登记一次：既拿「该连哪个 ws / 用什么 token」，也拿
// 「设备是否已绑定到 xiaozhi.me 账号」的激活码。
// 官方对 v1 是放开的（实测 Bearer test-token 也能跑通 ASR/TTS），
// 所以 OTA 失败不应该拦住建连 —— 调用方回落到 DefaultWS 继续。
type otaBody struct {
	FlashSize           int      `json:"flash_size"`
	MinimumFreeHeapSize int      `json:"minimum_free_heap_size"`
	MACAddress          string   `json:"mac_address"`
	UUID                string   `json:"uuid"`
	ChipModelName       string   `json:"chip_model_name"`
	ChipInfo            chipInfo `json:"chip_info"`
	Application         appInfo  `json:"application"`
	PartitionTable      []string `json:"partition_table"`
	OTA                 otaLabel `json:"ota"`
	Board               boardIn  `json:"board"`
}

type chipInfo struct {
	Model    int `json:"model"`
	Cores    int `json:"cores"`
	Revision int `json:"revision"`
	Features int `json:"features"`
}

type appInfo struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	IDFVersion string `json:"idf_version"`
}

type otaLabel struct {
	Label string `json:"label"`
}

type boardIn struct {
	Type string `json:"type"`
	MAC  string `json:"mac"`
}

// Activation 是「设备还没绑定到 xiaozhi.me 账号」时 OTA 下发的绑定凭证。
// 真机实测（2026-12-09）：
//
//	"activation":{"code":"676221","message":"xiaozhi.me\n676221",
//	              "challenge":"6ce929b5-1b51-41a8-af26-77ef099f1cfb"}
//
// 官方同时仍给一个可用的 websocket（test-token），旧版拿它直接连测试服务、
// 把这串码当错误信息吞掉 —— 于是设备能聊天，却永远没绑定到用户账号。
type Activation struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Challenge string `json:"challenge"`
}

// OTAResult 留全 OTA 结果：连接凭证和激活信息都要往后传。
type OTAResult struct {
	WSURL      string
	Token      string
	Activation Activation
}

type otaResp struct {
	Websocket struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	} `json:"websocket"`
	Activation Activation `json:"activation"`
}

// OTAFull 向官方接口登记一次，返回连接凭证和激活信息。
// 即使只拿到激活码、没拿到 websocket 也算一次有效响应（交给上层判断）。
func OTAFull(endpoint, mac, clientID, version, board string) (OTAResult, error) {
	body := otaBody{
		FlashSize:           1 << 23,
		MinimumFreeHeapSize: 8 << 20,
		MACAddress:          mac,
		UUID:                clientID,
		ChipModelName:       "generic",
		ChipInfo: chipInfo{
			Model:    9, // 官方 ESP32-S3 的 model 编号，v1 只做弱校验
			Cores:    runtime.NumCPU(),
			Revision: 2,
			Features: 18,
		},
		Application: appInfo{
			Name: "xiaozhi", Version: version, IDFVersion: "v5.3.2",
		},
		PartitionTable: []string{},
		OTA:            otaLabel{Label: "factory"},
		Board:          boardIn{Type: board, MAC: mac},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return OTAResult{}, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return OTAResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Device-Id", mac)
	req.Header.Set("Client-Id", clientID)
	req.Header.Set("User-Agent", "akuzhi/1.0 (akucenter)")

	c := &http.Client{Timeout: 8 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return OTAResult{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<18))
	if err != nil {
		return OTAResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return OTAResult{}, fmt.Errorf("OTA %d: %s", resp.StatusCode, snippet(data))
	}
	var r otaResp
	if err := json.Unmarshal(data, &r); err != nil {
		return OTAResult{}, fmt.Errorf("OTA 响应解析失败: %w", err)
	}
	return OTAResult{
		WSURL:      r.Websocket.URL,
		Token:      r.Websocket.Token,
		Activation: r.Activation,
	}, nil
}

// OTA 是旧接口，只返回 ws 地址与 token（保留给不需要激活信息的调用方）。
func OTA(endpoint, mac, clientID, version, board string) (string, string, error) {
	res, err := OTAFull(endpoint, mac, clientID, version, board)
	if err != nil {
		return "", "", err
	}
	if res.WSURL == "" {
		msg := res.Activation.Message
		if msg == "" {
			msg = "响应里没有 websocket 地址"
		}
		return "", "", fmt.Errorf("OTA 未返回连接信息: %s", msg)
	}
	return res.WSURL, res.Token, nil
}

func snippet(b []byte) string {
	s := string(b)
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}
