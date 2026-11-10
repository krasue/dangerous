package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFederationAcceptsDeputizedSender 钉住 v0.36.1 的关键放宽。
//
// 背景（真跑才暴露的）：用户在 n1 登录、家在 n0，她发的消息由 n1 代签并广播。
// 接收端原来要求「发送者的家节点 == 签名节点」，于是 403 sender_origin_mismatch；
// 而 outbox 把 403 当永久失败、**永不重试** —— 现象是「能登录、能打字、本地显示
// 发送成功，对端永远收不到」。
//
// 这个测试读源码断言，是因为跑通它需要一个能返回「家节点在别的节点」的库；
// 而这条约束一旦被谁"顺手加回去"，任何单测都不会红 —— 只有真实的两台机器会。
func TestFederationAcceptsDeputizedSender(t *testing.T) {
	p := filepath.Join("federation_msg.go")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s: %v", p, err)
	}
	src := string(b)

	// 这两段是"代发放行"的两个落点：消息与撤回。
	for _, need := range []string{
		"接受代发消息（发送者的家节点不是签名节点）",
		"接受代发撤回（撤回人的家节点不是签名节点）",
	} {
		if !strings.Contains(src, need) {
			t.Errorf("缺少代发放行日志 %q —— 异地登录的用户消息会被 403 判死", need)
		}
	}

	// 绝不能再出现「用 FedErrSenderOrigin 回 403」的写法。
	// 允许它在注释里出现（说明历史），所以查的是实际的 writeError 调用。
	if strings.Contains(src, "writeError(w, http.StatusForbidden, federation.FedErrSenderOrigin") {
		t.Error("发现 writeError(403, FedErrSenderOrigin)：代发又被拒绝了，" +
			"异地登录的用户将无法发送消息（且 outbox 会把任务判死、永不重试）")
	}

	// 会话键自洽仍然必须校验（放宽不能连它一起放宽）。
	if !strings.Contains(src, "会话标识不匹配") {
		t.Error("会话键校验不见了：代发放宽的前提是「只能写进发送者参与的会话」")
	}
}
