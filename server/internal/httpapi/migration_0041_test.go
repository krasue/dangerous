// 迁移 0041（v0.51.0 学习条目）的审计白名单守卫。
//
// 与 migration_0039_test.go 完全同一套写法，理由也一样（那段注释值得再读一遍）：
//
//	0039 的规格原本写「P1（36 → 40）」，照 0018 的 36 值重建会**静默删掉**
//	18 个现存动作 —— 那些路径的 InsertAudit 运行期 23514 → 事务整体回滚 → 500，
//	而 fake DB 的单测不校验 CHECK，测不出来。
//
// 所以这里**不手抄清单**，直接读上游迁移文件（0039）比对；新增值从生产代码
// （bot_learning.go 的 botLearningAuditActions）读，而不是在本文件里再写一份。
package httpapi

import "testing"

// migration0039FinalAuditCount 是 0039 生效后的白名单值数（54 + 4 个 persona 动作）。
// 写成一个具名常量，是为了让「基线变了」这件事在报错里直接说出来。
const migration0039FinalAuditCount = 58

// TestMigration0041AuditWhitelistKeepsAllPreviousValues 0041 重建了
// admin_audit_action_check，必须「0039 的 58 值逐字保留 + 只新增 3 个 learning 动作」。
func TestMigration0041AuditWhitelistKeepsAllPreviousValues(t *testing.T) {
	const current = "0041_bot_learning.sql"
	// 上一版生效的白名单：0039 是最后一个重建它的迁移（0040 只改默认值）。
	const previous = "0039_bot_persona.sql"

	cur := extractCheckValues(t, readMigration(t, current), current)
	prev := extractCheckValues(t, readMigration(t, previous), previous)

	// 先钉住基线。如果这里红了，说明 0039 之后又有人改了白名单（或 0041 被插队），
	// 比对基线要跟着换 —— 而不是把常量改大继续跑。
	if len(prev) != migration0039FinalAuditCount {
		t.Fatalf("%s 白名单值数 = %d，期望 %d。基线变了：请确认是否有新迁移重建了白名单，"+
			"并把本用例的 previous 指向那一版", previous, len(prev), migration0039FinalAuditCount)
	}

	wantCount := len(prev) + len(botLearningAuditActions)
	if len(cur) != wantCount {
		t.Fatalf("%s 白名单值数 = %d，期望 %d（%s 的 %d 个 + %d 个 learning 动作）",
			current, len(cur), wantCount, previous, len(prev), len(botLearningAuditActions))
	}

	// 1) 无重复。重建时「旧行没删干净」会表现为重复值 —— PG 不会报错，
	//    但 CHECK 的语义已经变成「至少匹配其中之一」，删值时会漏。
	have := make(map[string]bool, len(cur))
	for _, v := range cur {
		if have[v] {
			t.Errorf("%s 里出现重复值 %q（重建白名单时漏删旧行会这样）", current, v)
		}
		have[v] = true
	}

	// 2) 旧值一个不漏。这是本用例的核心：漏掉的值对应「某条现存功能运行期 500」。
	for _, v := range prev {
		if !have[v] {
			t.Errorf("%s 丢失了既有动作 %q —— 运行期会 23514 → 事务整体回滚 → 接口 500", current, v)
		}
	}

	// 3) 新增值必须**恰好**是这三个，不多不少。
	added := make([]string, 0, len(botLearningAuditActions))
	for _, v := range cur {
		if !containsString(prev, v) {
			added = append(added, v)
		}
	}
	if len(added) != len(botLearningAuditActions) {
		t.Fatalf("本次应只新增 %v，实际新增 %v", botLearningAuditActions, added)
	}
	for _, v := range botLearningAuditActions {
		if !containsString(added, v) {
			t.Fatalf("新增动作与预期不符：实际 %v，期望 %v", added, botLearningAuditActions)
		}
		if !have[v] {
			t.Errorf("本次新增动作 %q 不在白名单里，接线后写审计会 23514 → 500", v)
		}
	}

	// 4) 顺序：0041 必须是「0039 原序 + 新值追加在末尾」。
	//    顺序不影响 PG 语义，但它让 diff 一眼可审 —— 顺序一乱，
	//    就没人看得出「到底有没有手抄漏」。
	for i, v := range prev {
		if cur[i] != v {
			t.Fatalf("0041 打乱了既有值的顺序：第 %d 个 = %q，期望 %q（应当是 0039 原序逐字保留）",
				i, cur[i], v)
		}
	}

	// 5) 不许扩 botAuditActions（bot_test.go:196 断言它的长度是 11）。
	if len(botAuditActions) != 11 {
		t.Fatalf("botAuditActions 长度 = %d，期望 11 —— learning 动作必须放在独立切片里",
			len(botAuditActions))
	}
}
