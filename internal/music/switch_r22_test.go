package music

// M21-r22 回归测试：
//  1. planExit：下一首已有链接时 Go 直连衔接；没链接才交回控制端；队列到底就停。
//  2. EditQueueSongs add / update：播放列表「＋」按钮与预解析回填。
//  3. audioFlowing：用频谱序号判断"真的在出声"，让起播解锁不必等 ALSA RUNNING。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPlanExit(t *testing.T) {
	now := time.Now().Unix()
	// 下一首没有 URL（搜索结果只有元数据）→ 请控制端解析
	q1 := State{Queue: []Song{{Name: "A"}, {Name: "B"}}, Index: 0}
	plan, _ := planExit(q1, true, false, 0, now)
	if plan.AutoNext != true || plan.DirectNext != false || plan.NextIdx != 1 {
		t.Fatalf("没链接时应交给控制端解析: %+v", plan)
	}

	// 下一首已有「新鲜」URL（预解析回填且未过期）→ Go 直接接着播，不置 auto_next
	q2 := State{Queue: []Song{{Name: "A"}, {Name: "B", URL: "http://cdn/b.mp3", ResolvedAt: now}}, Index: 0}
	plan, _ = planExit(q2, true, false, 0, now)
	if plan.DirectNext != true || plan.AutoNext != false {
		t.Fatalf("有新鲜链接时应直连衔接: %+v", plan)
	}

	// r59：链接已过期（或没有时间戳）→ 不直连硬播，交回控制端用全部音源重新解析
	q2.Queue[1].ResolvedAt = now - queueURLMaxAge - 1
	plan, _ = planExit(q2, true, false, 0, now)
	if plan.DirectNext || !plan.AutoNext {
		t.Fatalf("过期链接应交给控制端重新解析: %+v", plan)
	}
	q2.Queue[1].ResolvedAt = 0
	plan, _ = planExit(q2, true, false, 0, now)
	if plan.DirectNext || !plan.AutoNext {
		t.Fatalf("无时间戳的链接应交给控制端重新解析: %+v", plan)
	}

	// 队列最后一首播完 → 两个都不做，界面停在音乐面板但不再出声
	q3 := State{Queue: []Song{{Name: "A"}}, Index: 0}
	plan, _ = planExit(q3, true, false, 0, now)
	if plan.AutoNext || plan.DirectNext {
		t.Fatalf("队列到底不应再切歌: %+v", plan)
	}

	// 解析失败（非正常播完）且没链接 → 仍然 auto_next，交给控制端重试
	q4 := State{Queue: []Song{{Name: "A"}, {Name: "B"}}, Index: 0}
	plan, streak := planExit(q4, false, true, 0, now)
	if !plan.AutoNext || plan.DirectNext || streak != 1 {
		t.Fatalf("失败续播应走控制端: %+v streak=%d", plan, streak)
	}
}

// r41：单曲模式播完就停。
//
// 现场：让小智「放一首歌」，放完一首又接着放，最后播到了有声剧
// 《第16章 超乎意外的全垒打》—— 因为点歌把整个搜索结果当成了队列。
// 队列要留着（用户还能说「下一首」），但播完不能自动续。
func TestPlanExitSingleShot(t *testing.T) {
	now := time.Now().Unix()
	// 下一首已经有链接，普通模式会直连衔接
	q := State{
		Queue: []Song{{Name: "晴天"}, {Name: "第16章 超乎意外的全垒打", URL: "http://cdn/b.mp3", ResolvedAt: now}},
		Index: 0, SingleShot: true,
	}
	plan, _ := planExit(q, true, false, 0, now)
	if plan.AutoNext || plan.DirectNext {
		t.Fatalf("单曲模式播完不该续播: %+v", plan)
	}

	// 同一个队列，去掉单曲标记就恢复连播
	q.SingleShot = false
	if plan, _ = planExit(q, true, false, 0, now); !plan.DirectNext {
		t.Fatalf("普通模式应直连衔接: %+v", plan)
	}
}

func TestEditQueueAddAndUpdate(t *testing.T) {
	p := &Player{}
	a := Song{ID: "1", Source: "wy", Name: "A"}
	b := Song{ID: "2", Source: "wy", Name: "B"}

	st, first, err := p.EditQueueSongs("add", 0, []Song{a, b, a}, nil)
	if err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	if len(st.Queue) != 2 || first != 0 {
		t.Fatalf("追加应去重成 2 首，first=%d: %+v", first, st.Queue)
	}
	if _, _, err := p.EditQueueSongs("add", 0, []Song{a}, nil); err == nil {
		t.Fatal("重复追加应报错（全部已在列表里）")
	}

	// update 回填 URL / 歌词，不动标题歌手
	st, _, err = p.EditQueueSongs("update", 1, nil, &Song{
		ID: "2", Source: "wy", Name: "", Singer: "",
		URL: "http://cdn/b.flac", Lyric: "[00:01.00]hi", Duration: 180,
	})
	if err != nil {
		t.Fatalf("回填失败: %v", err)
	}
	if st.Queue[1].URL != "http://cdn/b.flac" || st.Queue[1].Lyric == "" ||
		st.Queue[1].Name != "B" || st.Queue[1].Duration != 180 {
		t.Fatalf("回填结果不对: %+v", st.Queue[1])
	}
	if _, _, err := p.EditQueueSongs("update", 9, nil, &Song{URL: "x"}); err == nil {
		t.Fatal("越界回填应报错")
	}
}

func TestAudioFlowingUsesSpectrumSeq(t *testing.T) {
	dir := t.TempDir()
	spec := filepath.Join(dir, "spectrum")
	if err := os.WriteFile(spec, []byte{0, 0, 0, 0}, 0644); err != nil {
		t.Fatal(err)
	}
	p := &Player{specPath: spec}
	p.primeSpectrum()
	if p.audioFlowing() {
		t.Fatal("序号没动时不应判定为正在出声")
	}
	// akuplayer 每 80ms 写一次：序号变化即说明音频数据在流。
	if err := os.WriteFile(spec, []byte{0, 7, 9, 9}, 0644); err != nil {
		t.Fatal(err)
	}
	if !p.audioFlowing() {
		t.Fatal("序号推进时判定为正在出声")
	}
	if !p.audioFlowing() {
		t.Fatal("1.5 秒内的数据仍算新鲜（避免抖动导致状态来回闪）")
	}
	p.specMu.Lock()
	p.specAt = time.Now().Add(-3 * time.Second)
	p.specMu.Unlock()
	if p.audioFlowing() {
		t.Fatal("超过 1.5 秒没有新数据应判为无声")
	}
}

func TestAudibleFallsBackToSpectrum(t *testing.T) {
	old := alsaStatusPath
	alsaStatusPath = filepath.Join(t.TempDir(), "no-such-alsa-status")
	defer func() { alsaStatusPath = old }()

	spec := filepath.Join(t.TempDir(), "spectrum")
	if err := os.WriteFile(spec, []byte{0, 0}, 0644); err != nil {
		t.Fatal(err)
	}
	p := &Player{specPath: spec}
	p.primeSpectrum()
	if p.audible(0) {
		t.Fatal("无声卡状态且频谱未动，不应判定在出声")
	}
	if err := os.WriteFile(spec, []byte{0, 3}, 0644); err != nil {
		t.Fatal(err)
	}
	if !p.audible(0) {
		t.Fatal("USB 等没有 card0 的场景应靠频谱判定出声")
	}
}
