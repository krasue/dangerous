package httpapi

// 好友 accept 事件的「账号就绪判据」必须与 store 层一致（v0.49.4）。
//
// 真事故：accept 事件先到、账号行已复制但 status 还是 pending，
// 而接收端当时只判「账号行在不在」→ 判成已就绪 → 回 200 → 事件被标 done
// → 自愈永久错过 → 好友关系缺一半，且再也不重试。
//
// 两处判据不一致比没有判据更坏：它让一次 no-op 看起来像成功。
// 所以这里把「必须用 active 语义」钉在源码上 —— 单测钉不到它，
// 因为用错查询函数不会编译失败、也不会让行为测试变红。

import (
	"os"
	"strings"
	"testing"
)

func TestFriendAcceptEventUsesSameUsabilityPredicate(t *testing.T) {
	raw, err := os.ReadFile("federation_friend_event.go")
	if err != nil {
		t.Fatalf("读 federation_friend_event.go 失败：%v", err)
	}
	src := stripGoLineComments(string(raw))

	// 自毁断言：函数被改名就说明守卫失效，必须让人看见。
	if !strings.Contains(src, "func (app *App) bothAccountsUsable(") {
		t.Fatal("找不到 bothAccountsUsable：判据函数被改名或删除，本守卫已失效，请更新")
	}

	if !strings.Contains(src, "GetActiveAccountByID(") {
		t.Fatal("🔴 判据必须用 GetActiveAccountByID（active 且未软删）：" +
			"只查「行在不在」会把 pending 账号判成已就绪，事件被标 done 后永远不再重试")
	}
	if strings.Contains(src, "GetAccountByID(") {
		t.Fatal("🔴 出现了 GetAccountByID（不过滤状态）：这正是 v0.49.3 的错误版本，" +
			"它让 no-op 看起来像成功")
	}

	// 不可就绪时必须回可重试的状态码，而不是 200。
	if !strings.Contains(src, "accounts_not_synced") {
		t.Fatal("🔴 缺少 accounts_not_synced 错误码：fedsync 侧靠它识别「等一会儿再来」，" +
			"没有它这条事件会被当成永久失败")
	}
	if !strings.Contains(src, "StatusServiceUnavailable") {
		t.Fatal("🔴 必须以 503 返回：4xx 会被 outbox 记成永久失败，直接判死")
	}
}

// stripGoLineComments 抹掉整行注释：本文件里大段注释写着「不要用 GetAccountByID」，
// 不抹会把文档当成代码命中。
func stripGoLineComments(s string) string {
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.Join(kept, "\n")
}
