// 迁移 0045（v0.54.0 节点号域 CHECK）的**静态**结构契约。
//
// 🔴 本机没有 PostgreSQL，0045 的真库验收必须在 n0/测试库上补：空库跑一次、
// 连跑两次幂等、`ADD CONSTRAINT ... NOT VALID` 是否真的不扫存量、
// convalidated 的初值、以及「存量有脏行时只 WARN 不失败」这条分支。
// 这里能钉的只有「文件里到底写了什么」——但那已经能挡住三类最贵的错误：
//
//  1. **少了 NOT VALID**：变成全表校验 → 存量一行脏就 23514 → 整支迁移回滚
//     → 服务起不来。而这条错误在空测试库上跑一遍**不会暴露**（空表怎么校验都过），
//     只会在有历史数据的那台机器上暴露 —— 也就是在生产上。
//  2. **少了 VALIDATE**：约束永远停在 convalidated = false，存量永远没人验，
//     而「加了约束」和「存量被验过」是两件事（文件头的注释写着这句）。
//  3. **约束没名字**：PG 的 VALIDATE 只认名字，匿名约束根本没法补验。
package store

import (
	"regexp"
	"strings"
	"testing"
)

// addConstraintRe 只匹配**语句行**（行首缩进后紧跟 ADD CONSTRAINT）。
//
// 为什么不能用 strings.Count(body, "ADD CONSTRAINT")：自检段那句
// `RAISE EXCEPTION '...A 段的 ADD CONSTRAINT 没执行...'` 里也有这五个词，
// 于是计数会变成 3 —— 断言被一条**说明文字**带偏，正是这个仓库反复记的
// 「假阳性比没有断言更坏」。
var addConstraintRe = regexp.MustCompile(`(?m)^\s*ADD CONSTRAINT `)

// TestMigration0045DDLShape 钉住 0045 的结构性契约。
func TestMigration0045DDLShape(t *testing.T) {
	const name = "0045_home_node_range.sql"
	sql := readMigrationSQL(t, name)
	// 一律在**剥掉注释**的正文上断言：文件头为了讲清楚「为什么 NOT VALID」
	// 必然出现 NOT VALID / VALIDATE 这些词，拿全文匹配等于让注释替我通过。
	body := stripSQLComments(sql)

	// 1) 两条约束都在，且名字是显式给的（VALIDATE 的唯一入口）。
	for _, ck := range []string{"accounts_home_node_ck", "bot_learning_items_home_node_ck"} {
		if !strings.Contains(body, "ADD CONSTRAINT "+ck) {
			t.Errorf("%s 缺少 ADD CONSTRAINT %s", name, ck)
		}
		if !strings.Contains(body, "DROP CONSTRAINT IF EXISTS "+ck) {
			t.Errorf("%s 缺少 DROP CONSTRAINT IF EXISTS %s（ADD CONSTRAINT 没有 IF NOT EXISTS，"+
				"不先 DROP 就不可重跑）", name, ck)
		}
	}

	// 2) 取值域必须是节点号域，且恰好两条。
	if got := strings.Count(body, "BETWEEN 0 AND 1023"); got != 2 {
		t.Fatalf("%s 里 `BETWEEN 0 AND 1023` 出现 %d 次，期望 2 次"+
			"（两列各一条；多一处说明有人顺手改了别的列，少一处说明有一列没加）", name, got)
	}

	// 3) 🔴 两条都必须是 NOT VALID —— 这是「一条脏行不能让服务起不来」的全部保证。
	if got := len(addConstraintRe.FindAllString(body, -1)); got != 2 {
		t.Fatalf("%s 里 ADD CONSTRAINT 语句出现 %d 次，期望 2 次", name, got)
	}
	if got := strings.Count(body, "NOT VALID"); got != 2 {
		t.Fatalf("🔴 %s 里 NOT VALID 出现 %d 次，期望 2 次（与 ADD CONSTRAINT 同数）。"+
			"少一处 = 那条约束加的时候会**立刻全表校验**：存量只要有一行越界就 23514，"+
			"applyOne 回滚整支迁移，服务起不来 —— 而空测试库上跑一遍看不出这个问题", name, got)
	}

	// 4) DROP 必须在 ADD 之前（否则重跑时第二次 ADD 直接撞 duplicate_object）。
	dropAt := strings.Index(body, "DROP CONSTRAINT IF EXISTS accounts_home_node_ck")
	addAt := strings.Index(body, "ADD CONSTRAINT accounts_home_node_ck")
	if dropAt < 0 || addAt < 0 || dropAt > addAt {
		t.Errorf("%s：accounts 那一对必须先 DROP 再 ADD（顺序错了迁移不可重跑）", name)
	}

	// 5) 存量必须被验：两条 VALIDATE 都要有，且必须走 EXECUTE
	//    （PL/pgSQL 的 DO 块里不能直接写 DDL，这一点是语法硬约束）。
	for _, stmt := range []string{
		"EXECUTE 'ALTER TABLE accounts VALIDATE CONSTRAINT accounts_home_node_ck'",
		"EXECUTE 'ALTER TABLE bot_learning_items VALIDATE CONSTRAINT bot_learning_items_home_node_ck'",
	} {
		if !strings.Contains(body, stmt) {
			t.Errorf("%s 缺少 %q —— 没有它，约束永远停在 convalidated = false，"+
				"存量越界行永远没人验（「加了约束」≠「存量被验过」）", name, stmt)
		}
	}

	// 6) 脏行分支只能 WARN，不能 EXCEPTION：
	//    VALIDATE 失败一次就等于整台服务起不来，而这正是本迁移刻意避开的形态。
	//    同时 WARN 里必须给出「修完脏行后手工执行」的路 —— 否则跳过 VALIDATE
	//    这件事只会留在一次性的启动日志里，没人会再想起来。
	if got := strings.Count(body, "RAISE WARNING"); got != 2 {
		t.Fatalf("%s 里 RAISE WARNING 出现 %d 次，期望 2 次（两表各一处脏行提示）", name, got)
	}
	if !strings.Contains(body, "手工执行 ALTER TABLE accounts VALIDATE CONSTRAINT") {
		t.Error("0045 的 WARN 里缺少「修完脏行后手工执行 VALIDATE」的人工补救路径")
	}

	// 7) 不得有 UPDATE 回填、不得 DROP 列（ROLLBACK.md「数据层不能自动降级」）。
	if strings.Contains(strings.ToUpper(body), "UPDATE ") {
		t.Error("0045 不得含 UPDATE 回填语句（剔除注释后仍存在 UPDATE）")
	}
	if strings.Contains(strings.ToUpper(body), "DROP COLUMN") {
		t.Error("0045 不得含 DROP COLUMN")
	}

	// 8) 自检段要在（applyOne 把整份文件塞进一次 Exec，中间某段被误删时没人报错）。
	if !strings.Contains(body, "RAISE EXCEPTION") {
		t.Error("0045 缺少自检段（约束缺失/定义不对时应当 RAISE EXCEPTION）")
	}

	// 9) 🔴 自检的判据必须钉住**两个边界的具体值**，不许退回宽松匹配。
	//
	// 反面教材（v0.54.0 第一版就在这里栽了，真库实测）：C 段原来写
	// `def NOT LIKE '%0%'`，而 `%0%` 能匹配 "10"/"20"/"100"/"1020" 里的那个 0 ——
	// 把下界改成 `BETWEEN 10 AND 1023` 时自检**照样放行**，等于没有自检。
	// 一个能匹配到不该匹配的东西的判据，比没有判据更坏：它给的是「验过了」的错觉。
	if strings.Contains(body, "'%0%'") {
		t.Error("🔴 0045 的 C 段又出现了 LIKE '%0%' 这种宽松判据：它会匹配 10/20/100/1020 " +
			"里的 0，下界被改成 10 时自检照样放行（这不是推演，n0/n1 真库上实测过）。" +
			"判据必须写成 '%home_node >= 0%' 与 '%home_node <= 1023%'")
	}
	for _, want := range []string{"'%home_node >= 0%'", "'%home_node <= 1023%'"} {
		if !strings.Contains(body, want) {
			t.Errorf("0045 的 C 段缺少边界判据 %s —— 自检必须同时钉住下界与上界的具体值", want)
		}
	}

	// 10) 🔴 「NOT VALID = 不锁表」这个理由是**错的**，不许写回来。
	//
	// 反面教材（v0.54.0 第一版）：文件头写着「NOT VALID：对新写入立刻生效、
	// 不扫存量、不锁表、不会失败」。QA 在 PG 17.11 上实测：`DROP CONSTRAINT` /
	// `ADD CONSTRAINT ... NOT VALID` 取的是 **ACCESS EXCLUSIVE**，而整份 0045
	// 在一个事务里（applyOne），所以这把锁**持有到 COMMIT** —— 她甚至观测到
	// 「跑 0045 期间另一个会话纯读 accounts 被挡 5 秒」。
	// NOT VALID 真正省掉的是**校验扫描**（于是存量脏行不会 23514 → 迁移不会
	// 因此失败），与锁无关。
	//
	// ⚠️ 这条断言的**真实能力只有一个**：钉住那句**已经出现过一次的原话**。
	// 它会在 `git revert`、从旧快照复制粘贴、合并老分支把它带回来时逐字命中。
	// **换一种说法的错论据它抓不到** —— QA 实测三种绕过，全部绿：
	//   · 「不锁表」→「不加表锁」
	//   · 整句换成「只改元数据，不影响任何并发读写」
	//   · 「不扫存量、不锁表」→「**不扫存量**、不锁表」（只加了个粗体标记）
	// 所以**别把它当语义检查**：锁这件事没有被测试守住，只被「有人把它写清楚」
	// 守住。这条断言的价值是让**已知错误论据的回归**不沉默，不是让新写的错论据
	// 闭嘴 —— 把它的能力写大，等于在这个位置上重新制造一次「以为验过了」。
	//
	// 判据只看**文件头**（第一个 ALTER TABLE 语句之前）：断言的意图是「文件头
	// 必须写明」，判据就必须与之一致 —— 否则把那句话挪到 D 段回退清单里，
	// 断言照样绿，而失败信息还在说「文件头」。
	header := sqlHeader(sql)
	if strings.Contains(header, "不扫存量、不锁表") {
		t.Error("🔴 0045 的文件头又出现了「不扫存量、不锁表」这个错论据：" +
			"NOT VALID 省的是校验扫描，不是锁。ADD CONSTRAINT 取 ACCESS EXCLUSIVE " +
			"且持到 COMMIT（QA 在 PG 17.11 实测，含「纯读 accounts 被挡 5 秒」）")
	}
	if !strings.Contains(header, "ACCESS EXCLUSIVE") {
		t.Error("0045 的文件头（第一个 ALTER TABLE 之前）必须写明真实的锁级别 " +
			"ACCESS EXCLUSIVE 与「持到 COMMIT」，否则后人读到的只有「不锁表」这个错误印象")
	}
}

// firstAlterTableRe 抓的是**语句行**（行首 `ALTER TABLE`），注释里的 `--   ALTER TABLE`
// 与 DO 块里的 `EXECUTE 'ALTER TABLE ...'` 都不匹配。
var firstAlterTableRe = regexp.MustCompile(`(?m)^ALTER TABLE `)

// sqlHeader 返回迁移文件**第一个 ALTER TABLE 语句之前**的全部文本（含注释）。
//
// 没有 `ALTER TABLE` 时返回全文 —— 那种情况下「文件头」就是全文，断言不至于
// 因为找不到锚点而静默通过。
func sqlHeader(sql string) string {
	if loc := firstAlterTableRe.FindStringIndex(sql); loc != nil {
		return sql[:loc[0]]
	}
	return sql
}
