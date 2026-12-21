package voice

import "testing"

// r45：会话进行中，云端下发的切页请求只允许 chat / music。
//
// 真机事故：讲睡前故事时云端下发 Screen.SetPage("blank")，屏幕离开聊天页后
// 本地轮询把会话判成孤儿并 Stop，结果故事断掉、屏幕全黑、喊小智没反应。
func TestScreenPageAllowedDuringSession(t *testing.T) {
	blocked := []string{"blank", "clock", "pet", "radio", "test", ""}
	for _, page := range blocked {
		if err := screenPageAllowed(true, page); err == nil {
			t.Errorf("会话中切到 %q 应当被拒绝", page)
		}
	}
	allowed := []string{"chat", "music"}
	for _, page := range allowed {
		if err := screenPageAllowed(true, page); err != nil {
			t.Errorf("会话中切到 %q 不该拒绝: %v", page, err)
		}
	}

	// 没有会话时是正常功能：用户说「关屏」就该关，不能拦。
	for _, page := range append(blocked, allowed...) {
		if err := screenPageAllowed(false, page); err != nil {
			t.Errorf("无会话时切到 %q 不该拒绝: %v", page, err)
		}
	}
}
