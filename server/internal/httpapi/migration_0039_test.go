// 迁移 0039（v0.47.0 / P1 角色卡）的审计白名单守卫。
//
// 🔴 这个文件为什么必须存在（设计 §5.5 / §8.2 第 4 条，2026-11-14 的规格错误）：
//
//	0039 的任务书与设计文档原本写的是「P1（36 → 40）」，即照 0018 的 36 值重建。
//	但 36 是 0018 当时的数，此后白名单被扩了 6 次：
//	  0018 = 36  →  0020 +site_filing_update  →  0021 +node_/manifest_/federation_
//	  /ticket_/node_drain  →  0032 +node_demote_admins/message_backfill
//	  →  0033 +article_takedown/article_restore  →  0038 +version_announce = 54
//	照 36 值重建会**静默删掉 18 个现存动作** —— 那些路径的 InsertAudit 运行期
//	23514 → 事务整体回滚 → 接口 500，而 fake DB 的单测**不校验 CHECK**，测不出来。
//	也就是 0038 文件头自己警告的那句「迁移绿、功能全崩」。
//
//	所以这条用例的写法必须与出错的方式正相反：**不手抄清单，直接读上游迁移文件**。
//	手抄清单会跟着一起抄错 —— 这次的规格错误就是这么来的。
//
// 写法对照 push_announce_test.go:340 的 TestMigration0038AuditWhitelistKeepsAllPreviousValues，
// 直接复用同包的 readMigration / extractCheckValues 两个助手（不复制、不改写），
// 保证「0038 那条」与「0039 这条」的解析口径完全一致。
package httpapi

import "testing"

// botPersonaAuditActions 是 P1 新增的四个动作（设计 §5.5）。
//
// ⚠️ 刻意**不**扩 bot.go 的 botAuditActions：bot_test.go:196 断言 len==11，
// 加一个就红。新动作独立成切片，接线时由 persona handler 使用（T06）。
var botPersonaAuditActions = []string{
	"bot_persona_import",
	"bot_persona_activate",
	"bot_persona_delete",
	"bot_persona_export",
}

// migration0038AuditBaseline 是 0038 的生效值数。写成一个具名常量是为了让
// 「基线变了」这件事在报错里直接说出来，而不是让人去数 diff。
const migration0038AuditBaseline = 54

// TestMigration0039AuditWhitelistKeepsAllPreviousValues 0039 重建了
// admin_audit_action_check，必须「0038 的 54 值逐字保留 + 只新增 4 个 persona 动作」。
func TestMigration0039AuditWhitelistKeepsAllPreviousValues(t *testing.T) {
	const current = "0039_bot_persona.sql"
	// 上一版生效的白名单：0038 是最后一个重建它的迁移（0035/0036 明确声明本版不动）。
	const previous = "0038_version_announcements.sql"

	cur := extractCheckValues(t, readMigration(t, current), current)
	prev := extractCheckValues(t, readMigration(t, previous), previous)

	// 先钉住基线。如果这里红了，说明 0038 之后又有人改了白名单（或 0039 被插队），
	// 0039 的比对基线要跟着换 —— 而不是把常量改大继续跑。
	if len(prev) != migration0038AuditBaseline {
		t.Fatalf("%s 白名单值数 = %d，期望 %d。基线变了：请确认是否有新迁移重建了白名单，"+
			"并把本用例的 previous 指向那一版", previous, len(prev), migration0038AuditBaseline)
	}

	wantCount := len(prev) + len(botPersonaAuditActions)
	if len(cur) != wantCount {
		t.Fatalf("%s 白名单值数 = %d，期望 %d（%s 的 %d 个 + %d 个 persona 动作）",
			current, len(cur), wantCount, previous, len(prev), len(botPersonaAuditActions))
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

	// 3) 新增值必须**恰好**是这四个，不多不少。
	added := make([]string, 0, len(botPersonaAuditActions))
	for _, v := range cur {
		if !containsString(prev, v) {
			added = append(added, v)
		}
	}
	if len(added) != len(botPersonaAuditActions) {
		t.Fatalf("本次应只新增 %v，实际新增 %v", botPersonaAuditActions, added)
	}
	for _, v := range botPersonaAuditActions {
		if !containsString(added, v) {
			t.Fatalf("新增动作与预期不符：实际 %v，期望 %v", added, botPersonaAuditActions)
		}
		if !have[v] {
			t.Errorf("本次新增动作 %q 不在白名单里，接线后写审计会 23514 → 500", v)
		}
	}

	// 4) 顺序：0039 必须是「0038 原序 + 新值追加在末尾」。
	//    顺序不影响 PG 语义，但它让 diff 一眼可审 —— 顺序一乱，就没人看得出
	//    「到底有没有手抄漏」。这条也是「不手抄」的副产品：手抄的清单顺序必然乱。
	for i, v := range prev {
		if cur[i] != v {
			t.Fatalf("0039 打乱了既有值的顺序：第 %d 个 = %q，期望 %q（应当是 0038 原序逐字保留）",
				i, cur[i], v)
		}
	}
}
