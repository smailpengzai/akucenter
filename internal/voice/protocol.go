// Package voice 是 M23 的小智语音客户端：把官方 xiaozhi v1 WebSocket
// 协议接进 akucenter，替掉 /opt/aku/xiaozhi 那三个闭源二进制。
//
// 分工：
//   - audio.go  音频桥子进程（ALSA + libopus，见 deploy/native/akuzhi-audio.c）
//   - client.go WebSocket 握手、hello、listen/tts/iot 状态机
//   - ota.go    官方 OTA 接口，拿 websocket 地址与 token
//   - tools.go  意图路由：把识别文本映射成 akucenter 的动作
//   - api.go    调用本机 akucenter HTTP API 的执行层
package voice

// 官方地址。OTA 会返回同样的 ws 地址 + token，但离线时用这两个兜底。
const (
	DefaultOTA = "https://api.tenclass.net/xiaozhi/ota/"
	DefaultWS  = "wss://api.tenclass.net/xiaozhi/v1/"

	// 上行音频参数：小智 v1 约定 opus / 16kHz / 单声道 / 60ms 帧。
	// 采样率写 16000，带宽由编码器压到中带（见 akuzhi-audio.c 的实测）。
	UpRate        = 16000
	UpChannels    = 1
	UpFrameMS     = 60
	ProtocolVer   = 1
	TransportName = "websocket"
)

// AudioParams 是对端 hello 里带的音频参数。
type AudioParams struct {
	Format        string `json:"format"`
	SampleRate    int    `json:"sample_rate"`
	Channels      int    `json:"channels"`
	FrameDuration int    `json:"frame_duration"`
}

// HelloMessage 客户端首帧。
type HelloMessage struct {
	Type        string      `json:"type"`
	Version     int         `json:"version"`
	Transport   string      `json:"transport"`
	AudioParams AudioParams `json:"audio_params"`
}

// ServerHello 是服务端对我们的 hello 回应，audio_params 给的是下行 TTS 参数。
type ServerHello struct {
	Type        string       `json:"type"`
	Transport   string       `json:"transport"`
	AudioParams *AudioParams `json:"audio_params,omitempty"`
	SessionID   string       `json:"session_id"`
}

// ListenMessage 控制上行录音的开关。
// auto 模式下由服务端判断一句说完没有，我们只管持续送帧。
type ListenMessage struct {
	SessionID string `json:"session_id"`
	Type      string `json:"type"`
	State     string `json:"state"`
	Mode      string `json:"mode,omitempty"`
	Text      string `json:"text,omitempty"`
}

// STTMessage 语音识别结果。拿到它就可以本地执行动作了。
type STTMessage struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	SessionID string `json:"session_id"`
}

// TTSMessage 合成状态：start / sentence_start / sentence_end / stop。
type TTSMessage struct {
	Type      string `json:"type"`
	State     string `json:"state"`
	Text      string `json:"text,omitempty"`
	SessionID string `json:"session_id"`
}

// LLMMessage 表情/情绪，屏上可以顺手用。
type LLMMessage struct {
	Type    string `json:"type"`
	Emotion string `json:"emotion"`
	Text    string `json:"text"`
}

// IoTMessage 双向：我们上报 descriptors / states，服务端下发 commands。
type IoTMessage struct {
	SessionID   string       `json:"session_id,omitempty"`
	Type        string       `json:"type"`
	Update      bool         `json:"update,omitempty"`
	Descriptors []Descriptor `json:"descriptors,omitempty"`
	States      []StateItem  `json:"states,omitempty"`
	Commands    []IoTCommand `json:"commands,omitempty"`
}

// Descriptor 描述一个可被语音控制的「设备」，等价于一份工具声明。
type Descriptor struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Properties  map[string]Property `json:"properties,omitempty"`
	Methods     map[string]Method   `json:"methods,omitempty"`
}

type Property struct {
	Description string `json:"description"`
	Type        string `json:"type"`
}

type Method struct {
	Description string               `json:"description"`
	Parameters  map[string]Parameter `json:"parameters,omitempty"`
}

type Parameter struct {
	Description string `json:"description"`
	Type        string `json:"type"`
}

type StateItem struct {
	Name  string         `json:"name"`
	State map[string]any `json:"state"`
}

// IoTCommand 服务端下发的控制命令：
// {"name":"Speaker","method":"SetVolume","parameters":{"volume":30}}
type IoTCommand struct {
	Name       string         `json:"name"`
	Method     string         `json:"method"`
	Parameters map[string]any `json:"parameters"`
}
