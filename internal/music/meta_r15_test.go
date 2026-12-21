package music

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// r15：handleMeta —— 歌词/封面后台补齐推给设备。
// 设备屏幕每帧从 State() 读歌词，所以补词要写进 state.Lines；
// 同时必须校验当前曲，避免切歌后旧歌词串台。
func TestHandleMeta(t *testing.T) {
	lrc := "[00:10.00]第一句\n[00:20.00]第二句"
	mustBody := func(id, source, lyric, pic string) string {
		b, _ := json.Marshal(map[string]string{
			"id": id, "source": source, "lyric": lyric, "pic": pic,
		})
		return string(b)
	}
	tests := []struct {
		name      string
		playing   bool
		cur       *Song
		body      string
		wantOK    bool
		wantLines int
		wantLyric string
		wantPic   string
	}{
		{
			name:      "正常更新歌词封面",
			playing:   true,
			cur:       &Song{ID: "s1", Source: "wy", Name: "歌1"},
			body:      mustBody("s1", "wy", lrc, "http://img/1.jpg"),
			wantOK:    true,
			wantLines: 2,
			wantLyric: lrc,
			wantPic:   "http://img/1.jpg",
		},
		{
			name:      "切歌后旧歌词串台被拒绝",
			playing:   true,
			cur:       &Song{ID: "s2", Source: "wy", Name: "歌2"},
			body:      mustBody("s1", "wy", lrc, ""),
			wantOK:    false,
			wantLines: 0,
		},
		{
			name:      "source 不匹配被拒绝",
			playing:   true,
			cur:       &Song{ID: "s1", Source: "kg", Name: "歌1"},
			body:      mustBody("s1", "wy", lrc, ""),
			wantOK:    false,
			wantLines: 0,
		},
		{
			name:      "非法歌词被忽略",
			playing:   true,
			cur:       &Song{ID: "s1", Source: "wy"},
			body:      `{"id":"s1","source":"wy","lyric":"<html>503</html>","pic":"http://img/1.jpg"}`,
			wantOK:    true,
			wantLines: 0,
			wantLyric: "",
			wantPic:   "http://img/1.jpg",
		},
		{
			name:      "未播放时拒绝",
			playing:   false,
			cur:       &Song{ID: "s1", Source: "wy"},
			body:      mustBody("s1", "wy", lrc, ""),
			wantOK:    false,
			wantLines: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &Player{}
			p.state = State{Status: "playing", Playing: tc.playing, Song: tc.cur, Lines: []LyricLine{}}
			req := httptest.NewRequest(http.MethodPost, "/api/music/meta", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			p.handleMeta(w, req)

			var got struct {
				OK    bool `json:"ok"`
				Lines int  `json:"lines"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("解析响应失败: %v, body=%s", err, w.Body.String())
			}
			if got.OK != tc.wantOK {
				t.Errorf("ok=%v, want %v (body=%s)", got.OK, tc.wantOK, w.Body.String())
			}
			if got.Lines != tc.wantLines {
				t.Errorf("lines=%d, want %d", got.Lines, tc.wantLines)
			}
			if tc.cur != nil {
				if tc.cur.Lyric != tc.wantLyric {
					t.Errorf("song.lyric=%q, want %q", tc.cur.Lyric, tc.wantLyric)
				}
				if tc.cur.Pic != tc.wantPic {
					t.Errorf("song.pic=%q, want %q", tc.cur.Pic, tc.wantPic)
				}
			}
			if len(p.state.Lines) != tc.wantLines {
				t.Errorf("state.Lines=%d, want %d", len(p.state.Lines), tc.wantLines)
			}
		})
	}
}
