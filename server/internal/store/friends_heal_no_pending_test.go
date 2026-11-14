package store

// 「机器人所在节点自愈」的**源码级**守卫（v0.49.0）。
//
// 背景：A 在 n1 加机器人 B（home_node=0）时，n1 本地建好双向好友行后广播 accept；
// n0 上根本没有那条 friend_requests（它不参与联邦复制），旧实现在
// `tag.RowsAffected() == 0` 处直接 return false，于是 n0 缺好友行，
// 用户从 n0 入口发单聊被 messages.go 判 403 not_friend。
//
// 修法只有一个分支，但它同时踩四颗雷，每一颗都**不会编译失败、也不会让假数据测试变红**：
//
//	① 复活 dissolved（把用户删掉的好友又加回来）
//	② 对端目录慢一步时撞 23503，把整批好友同步打红
//	③ 顺手改了有 pending 的老路径（返回值语义一变，调用方的 notice 就错乱）
//	④ 信任面变宽：没有 bot 前提时，任意一台清单内节点签一条 accept 就能把
//	   两个素不相识的真人变成好友（这是 v0.49.0 收窄的那条安全边界）
//
// 真库行为在 friends_heal_no_pending_pg_test.go（无 DSN 时 SKIP）。
// 本文件只钉结构 —— 必须在没有数据库的机器上也能跑，否则它就是一个 SKIP。
//
// 🔴 所有断言都先抹掉整行注释：项目里出过多次「注释里的字样满足了正则」的假绿
// （见 internal/bot/patch_wiring_test.go 的说明），而本文件要匹配的正是
// 注释里反复提到的 ON CONFLICT / DO NOTHING 这些词 —— 不抹注释等于自欺。
// 辅助函数带 heal 前缀，避免与同包其他人的测试辅助撞名。

import (
	"strings"
	"testing"
)

// healStripLineComments 抹掉「整行以 // 开头」的注释。
//
// 与 bot/patch_wiring_test.go 的 stripLineComments 同款：只抹整行，不处理行尾。
// 行尾剥离需要识别字符串字面量里的 //，为测试引一套半吊子词法不划算。
func healStripLineComments(src string) string {
	lines := strings.Split(src, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.Join(kept, "\n")
}

// healFuncBody 取出以 signature 开头的函数体（到下一个顶层 "\n}\n" 为止）。
func healFuncBody(t *testing.T, src, signature string) string {
	t.Helper()
	start := strings.Index(src, signature)
	if start < 0 {
		t.Fatalf("源码里找不到 %s（改名请同步本测试）", signature)
	}
	body := src[start:]
	if end := strings.Index(body, "\n}\n"); end > 0 {
		body = body[:end]
	}
	return body
}

// healConstBlock 取出以 decl 开头的反引号常量块的**内容**（不含声明行与收尾反引号）。
func healConstBlock(t *testing.T, src, decl string) string {
	t.Helper()
	start := strings.Index(src, decl)
	if start < 0 {
		t.Fatalf("源码里找不到常量 %s", decl)
	}
	rest := src[start+len(decl):]
	end := strings.Index(rest, "`")
	if end < 0 {
		t.Fatalf("常量 %s 的反引号没有闭合", decl)
	}
	return rest[:end]
}

// TestHealSQLNeverUpdatesExistingRows 坑 1 的证据：自愈语句不许出现任何「置 active」的写法。
//
// 用 insertFriendshipPair（ON CONFLICT DO UPDATE SET status='active'）在这里是**错的**：
// 它的语义是「把关系恢复成 active」，正是「删了好友再加回来」要的；
// 而联邦事件会重试、关系表还有每轮全量拉取，只要有一次走到它，
// 用户主动删掉的好友就会自己回来 —— 最伤信任的一类 bug。
func TestHealSQLNeverUpdatesExistingRows(t *testing.T) {
	code := healStripLineComments(mustReadFriendsSource(t))
	sql := healConstBlock(t, code, "const insertFriendshipPairIfAbsentSQL = `")

	if !strings.Contains(sql, "ON CONFLICT (owner_id, friend_id) DO NOTHING") {
		t.Fatalf("🔴 冲突时必须 DO NOTHING：DO UPDATE 会把 dissolved 翻回 active，用户会看到「删了又自己回来」\nSQL:\n%s", sql)
	}
	for _, banned := range []string{"DO UPDATE", "SET status"} {
		if strings.Contains(sql, banned) {
			t.Fatalf("🔴 自愈语句里出现了 %q：这条语句唯一被允许做的动作是「插两行」，任何 UPDATE 都是复活\ndissolved 的入口\nSQL:\n%s",
				banned, sql)
		}
	}
	if !strings.Contains(sql, "INSERT INTO friendships") {
		t.Fatalf("自愈语句应当自己插行，实际没有 INSERT：\n%s", sql)
	}
}

// TestHealSQLRequiresBothDirectionsAbsent 自愈语句必须「逐行判断、但不产生半关系」。
//
// 这条断言钉了两次改动，两次都是真跑出来的：
//
//	v0.49.0：只有 DO NOTHING 不够 —— 它逐行判定。若 a→b 已 dissolved、b→a 没有行，
//	         a→b 被挡下而 b→a 插进去 → 「一方已删除、另一方 active」，
//	         而 AreFriends 是单向判定，b 反而能给刚删掉他的 a 发消息。
//	         所以必须有 NOT EXISTS。
//
//	v0.49.2：「任一方向存在就两行都不插」在**复制先到**的时序下会漏行。
//	         联邦好友行复制把 a→b 先带过来，accept 事件随后到达 → 谓词为假 →
//	         零行插入，b→a 永远缺失。实测现场（n0）只剩 `8796093022331|472`，
//	         缺 `472|8796093022331`。事件走 outbox（秒级）、关系表另有全量复制，
//	         两条路都到同一个人，谁先到不由我们决定。
//
// 所以现在的判据是三条，缺一条就会退化成已知缺陷：
//  1. 本方向不存在才插（幂等）
//  2. 反方向**不存在**才插（两行同来同去）
//  3. 反方向存在且 status <> 'active' 时**不插**（不复活、不产生半关系）
func TestHealSQLRequiresBothDirectionsAbsent(t *testing.T) {
	code := healStripLineComments(mustReadFriendsSource(t))
	sql := healConstBlock(t, code, "const insertFriendshipPairIfAbsentSQL = `")

	if !strings.Contains(sql, "WHERE NOT EXISTS") {
		t.Fatalf("🔴 缺少 WHERE NOT EXISTS：已存在的关系行（尤其 dissolved）必须原样不动\nSQL:\n%s", sql)
	}
	// 谓词必须按 v 的每一行判定（v.o / v.f），而不是拿 $1/$2 写死一个方向。
	// 写死 $1/$2 就退化成「任一方向存在 → 两行都不插」，也就是 v0.49.2 修掉的那个漏行。
	if !strings.Contains(sql, "x.owner_id = v.o AND x.friend_id = v.f") {
		t.Fatalf("🔴 第一条 NOT EXISTS 必须逐行判定（用 v.o / v.f），拿 $1/$2 写死方向会在复制先到时漏行\nSQL:\n%s", sql)
	}
	if !strings.Contains(sql, "y.owner_id = v.f AND y.friend_id = v.o") {
		t.Fatalf("🔴 第二条 NOT EXISTS 必须查反方向：少了它就会出现「单边 dissolved、单边 active」的半关系\nSQL:\n%s", sql)
	}
	if !strings.Contains(sql, "y.status <> 'active'") {
		t.Fatalf("🔴 反方向判定必须带 `status <> 'active'`：反方向是 active 时应当补全缺失行，\n"+
			"只有反方向非 active（dissolved）才拦住。少了这个条件会把 v0.49.2 的修复又退回去\nSQL:\n%s", sql)
	}
	// 两行必须来自同一条语句（VALUES 两行）：补全要落在同一个快照里。
	if strings.Count(sql, "INSERT INTO friendships") != 1 ||
		!strings.Contains(sql, "(VALUES ($1::bigint, $2::bigint), ($2::bigint, $1::bigint))") {
		t.Fatalf("🔴 双向两行必须是同一条 INSERT 的两行 VALUES：拆成两条语句就会出现半关系，\n"+
			"而 NOT EXISTS 也无法让两次判定共享同一个快照\nSQL:\n%s", sql)
	}
}

// healBranchOf 切出 ConfirmRemoteFriendAccept 里 `tag.RowsAffected() == 0` 那个分支块。
//
// 内层 if 的收尾是两个制表符（"\t\t}"），所以第一个单制表符收尾（"\n\t}\n"）
// 就是这个分支的末尾 —— 比手数括号简单，也不会被 gofmt 打乱。
func healBranchOf(t *testing.T, body string) (branch, after string) {
	t.Helper()
	at := strings.Index(body, "if tag.RowsAffected() == 0 {")
	if at < 0 {
		t.Fatal("找不到 `if tag.RowsAffected() == 0`：pending 判据被改了，本测试的锚点失效")
	}
	rest := body[at:]
	end := strings.Index(rest, "\n\t}\n")
	if end < 0 {
		t.Fatal("找不到自愈分支的收尾括号：结构变了，本测试的切片失效")
	}
	return rest[:end], rest[end:]
}

// TestConfirmRemoteAcceptChecksAccountsBeforeHeal 坑 2：自愈前必须用 accountActiveFilter 判两账号。
//
// 手抄 `account_status='active' AND deleted_at IS NULL` 也能跑，
// 但准入判据就变成两处定义：将来加一种「不可交互」状态时，一定会漏掉这里。
func TestConfirmRemoteAcceptChecksAccountsBeforeHeal(t *testing.T) {
	code := healStripLineComments(mustReadFriendsSource(t))
	body := healFuncBody(t, code, "func (s *Store) ConfirmRemoteFriendAccept(")

	if !strings.Contains(body, "accountActiveFilter") {
		t.Fatalf("🔴 自愈前没有复用 accountActiveFilter：对端目录还没同步过来时会撞 23503，整批好友同步变红")
	}
	if !strings.Contains(body, "FROM accounts WHERE id IN ($1, $2)") ||
		!strings.Contains(body, "FILTER (WHERE `+accountActiveFilter+`)") {
		t.Fatalf("🔴 必须用一次查询同时取两个账号的可交互计数（count = 2），且条件复用 accountActiveFilter；" +
			"只查一侧会漏掉另一侧的外键")
	}
	branch, _ := healBranchOf(t, body)
	accIf := strings.Index(branch, "if activeAccounts != 2 {")
	if accIf < 0 {
		t.Fatalf("🔴 账号不齐时必须直接返回，不能继续插")
	}
	// 光有 if 不够 —— 直接把 return 删掉（或者改成只打日志）是最容易发生的「优化」。
	block := branch[accIf:]
	if end := strings.Index(block, "\n\t\t}"); end > 0 {
		block = block[:end]
	}
	if !strings.Contains(block, "return false, nil") {
		t.Fatalf("🔴 账号不齐的分支里没有 return false, nil：会继续插下去，撞 23503 把整批同步打红")
	}
	// 顺序：先查账号再插。反过来等于没防 —— 插入先撞外键，错误已经发生了。
	accAt := strings.Index(branch, "accountActiveFilter")
	insAt := strings.Index(branch, "insertFriendshipPairIfAbsentSQL")
	if accAt < 0 || insAt < 0 || accAt > insAt {
		t.Fatalf("🔴 账号检查必须排在自愈插入之前")
	}
}

// TestConfirmRemoteAcceptHealRequiresBot 坑 4（v0.49.0 收窄）：自愈只许给机器人路径。
//
// 🔴 这是安全边界，不是优化。判据从「本地有一条 pending」换成「一行 friendships
// 都没有」之后，「这件事在本地发生过」这个证据就没了，而好友关系是所有私聊权限
// 的根 —— 不加 bot 前提，清单里任意一台节点签一条 accept(A,B) 就能把两个素不相识
// 的真人变成好友。
//
// 只有在自愈前挡住两个真人，才等价于「回到有 pending 的原严格度」：真人之间的
// accept 一定对应一条真申请（申请会复制），不需要自愈。
func TestConfirmRemoteAcceptHealRequiresBot(t *testing.T) {
	code := healStripLineComments(mustReadFriendsSource(t))
	body := healFuncBody(t, code, "func (s *Store) ConfirmRemoteFriendAccept(")
	branch, _ := healBranchOf(t, body)

	if !strings.Contains(branch, "account_kind = 'bot'") {
		t.Fatalf("🔴 自愈分支里没有 account_kind = 'bot' 判据：任意一台清单内节点签一条 accept " +
			"就能把两个毫无关系的真人变成好友，而好友关系是所有私聊权限的根")
	}
	// 必须是「等于 0 就不干」的正向判据，不能写成反向（!= 'bot' 之类容易在新枚举值上翻车）。
	botAt := strings.Index(branch, "botAccounts == 0")
	if botAt < 0 {
		t.Fatalf("🔴 必须有 `if botAccounts == 0 { return false, nil }`：只查不判等于没查")
	}
	botBlock := branch[botAt:]
	if end := strings.Index(botBlock, "\n\t\t}"); end > 0 {
		botBlock = botBlock[:end]
	}
	if !strings.Contains(botBlock, "return false, nil") {
		t.Fatalf("🔴 两个真人（bot 计数为 0）时必须直接返回，不能继续插")
	}
	// 顺序：bot 判据也要排在插入之前。
	insAt := strings.Index(branch, "insertFriendshipPairIfAbsentSQL")
	if insAt < 0 || botAt > insAt {
		t.Fatalf("🔴 bot 判据必须排在自愈插入之前")
	}
}

// TestConfirmRemoteAcceptHealOnlyWhenNoPending 坑 1 / 坑 3 的分支结构。
//
// 要同时成立三件事：
//   - 自愈只在 `tag.RowsAffected() == 0` 的分支里（有 pending 时一个字都不许改）；
//   - 有 pending 的老路径仍然用 insertFriendshipPair（DO UPDATE 在这里是对的：
//     用户确实重新申请了，复活 dissolved 正是期望行为）；
//   - 返回值语义不变：真建了关系 → true，什么都没做 → false。
func TestConfirmRemoteAcceptHealOnlyWhenNoPending(t *testing.T) {
	code := healStripLineComments(mustReadFriendsSource(t))
	body := healFuncBody(t, code, "func (s *Store) ConfirmRemoteFriendAccept(")

	healBranch, afterBranch := healBranchOf(t, body)

	// 老路径：INSERT 完之后才是 insertFriendshipPair（RowsAffected != 0 时落到这里）。
	oldAt := strings.Index(afterBranch, "insertFriendshipPair(ctx, tx, requesterID, targetID)")
	if oldAt < 0 {
		t.Fatalf("🔴 有 pending 的老路径不见了：insertFriendshipPair 是「用户重新申请后复活关系」的唯一正确写法")
	}
	if strings.Contains(healBranch, "insertFriendshipPair(ctx, tx, requesterID, targetID)") {
		t.Fatalf("🔴 insertFriendshipPair（DO UPDATE）出现在自愈分支里：它会把 dissolved 翻回 active，" +
			"用户刚删掉的好友会自己回来")
	}
	if !strings.Contains(healBranch, "insertFriendshipPairIfAbsentSQL") {
		t.Fatalf("🔴 自愈分支里没有调 insertFriendshipPairIfAbsentSQL")
	}
	if !strings.Contains(healBranch, "healTag.RowsAffected() == 0") {
		t.Fatalf("🔴 自愈插入后没有判生效行数：已存在关系时会错报 changed=true，调用方会多推一条 NoticeFriendAccepted")
	}
	// 两条成功路径都要 return true；三条「什么都不做」的路径都要 return false。
	if strings.Count(body, "return true, nil") != 2 {
		t.Fatalf("🔴 返回 true 的路径应当恰好两条（pending 落实 / 自愈建关系），实际 %d 条",
			strings.Count(body, "return true, nil"))
	}
	if strings.Count(body, "return false, nil") < 4 {
		t.Fatalf("🔴 「什么都没做」的返回点变少了：账号不齐、两个真人（无 bot）、关系已存在（幂等命中）都必须回 false 而不是报错")
	}
	// 账号不齐是**瞬时**状态，绝不能报错（报了就会让对端把整批好友同步记成失败）。
	if strings.Contains(body, `return false, errors.New`) {
		t.Fatalf("🔴 自愈分支里不该构造新错误：目录慢一步 / 账号被删都是「下一轮再说」，不是失败")
	}
}
