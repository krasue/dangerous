// 迁移 0039（v0.47.0 / P1 角色卡）的**静态**契约。
//
// 🔴 本机没有 PostgreSQL，0039 的真库验收（空库跑一次、连跑两次幂等、
// 23514 / 23505 的实际报错码、存量零变化）必须在 n0 上补。这里能钉的只有
// 「文件里到底写了什么」—— 而正是这一类断言最能挡住本项目最贵的那条坑：
//
//   0016/0018/0020/0021/0032/0033/0038 各扩过一次 admin_audit_action_check。
//   每次整体 DROP+ADD 时漏抄一个旧值，运行期就是 23514 → 事务整体回滚 →
//   接口 500 且什么都没做；而 fake DB 的单测不校验 CHECK，测不出来。
//
// 与 push_announce_test.go:340 的 TestMigration0038AuditWhitelistKeepsAllPreviousValues
// 同一手法：**不对比手抄清单，直接读上一个生效的迁移文件来比**（手抄清单会跟着一起抄错）。
// 那条用例注定红在 0039 上（它断言 0038 是最后一版），所以这里补上 0039 的对应版本。
package store

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// botPersonaAuditActions 是 P1 新增的四个审计动作（设计 §5.5）。
// ⚠️ 与 httpapi 的 botAuditActions 分开：那个切片被 bot_test.go:196 钉死为 11 个。
var botPersonaAuditActions = []string{
	"bot_persona_import",
	"bot_persona_activate",
	"bot_persona_delete",
	"bot_persona_export",
}

// readMigrationSQL 读内嵌迁移文件；文件不存在直接 Fatal（迁移是 go:embed 的，
// 缺文件会让编译期就少一个 embed 项，不该走到运行期才发现）。
func readMigrationSQL(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(migrationFiles, "migrations/"+name)
	if err != nil {
		t.Fatalf("读取迁移 %s 失败: %v", name, err)
	}
	return string(data)
}

// extractAuditCheckValues 抽取 ADD CONSTRAINT admin_audit_action_check 里 IN (...) 的单引号值。
// 与 httpapi 的同名助手取同一区间（首个 ADD CONSTRAINT 到首个 "));"），保证两边结论可比。
func extractAuditCheckValues(t *testing.T, sql, name string) []string {
	t.Helper()
	start := strings.Index(sql, "ADD CONSTRAINT admin_audit_action_check")
	if start < 0 {
		t.Fatalf("%s 缺少整体重建的 admin_audit_action_check", name)
	}
	segment := sql[start:]
	end := strings.Index(segment, "));")
	if end < 0 {
		t.Fatalf("%s 的 CHECK 语句未闭合", name)
	}
	matches := regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(segment[:end], -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// stripSQLComments 去掉整行注释（以 -- 开头的行），用于「不得含 UPDATE 回填」这类断言。
//
// 🔴 为什么需要它：0039 的注释里出现了 `UPDATE bot_profiles SET persona_id = NULL`
// （回滚说明）。直接 strings.Contains(sql, "UPDATE") 会把这句注释当成真的回填语句，
// 于是「断言通过但语义相反」。这类假阳性比没有断言更坏 —— 它教人相信一条错的东西。
func stripSQLComments(sql string) string {
	lines := strings.Split(sql, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// TestMigration0039AuditWhitelistKeepsAllPreviousValues 0039 重建了
// admin_audit_action_check，必须「0038 的 54 值逐字保留 + 只新增 4 个 persona 动作」。
//
// ⚠️ 设计文档 §5.5 写的是「P1（36 → 40）」，那是照 0018 当时的数写的，**已过期**：
// 0018 之后白名单被 0020/0021/0032/0033/0038 扩到 54 值。照 36 值重建会静默删掉
// 18 个现存动作（site_filing_update / node_* / manifest_* / federation_* /
// ticket_revoke / node_drain / node_demote_admins / message_backfill /
// article_takedown / article_restore / version_announce），那些路径的 InsertAudit
// 会在运行期 23514 → 500。正确目标是 54 + 4 = 58。
func TestMigration0039AuditWhitelistKeepsAllPreviousValues(t *testing.T) {
	const current = "0039_bot_persona.sql"
	// 生效中的上一版：0038 是最后一次重建白名单的迁移。
	const previous = "0038_version_announcements.sql"

	cur := extractAuditCheckValues(t, readMigrationSQL(t, current), current)
	prev := extractAuditCheckValues(t, readMigrationSQL(t, previous), previous)

	if len(prev) != 54 {
		t.Fatalf("%s 基线值数 = %d，期望 54（若这里变了，说明 0038 之后有人又改了白名单，"+
			"0039 的比对基线要跟着换）", previous, len(prev))
	}
	if len(cur) != len(prev)+len(botPersonaAuditActions) {
		t.Fatalf("%s 白名单值数 = %d，期望 %d（%s 的 %d 个 + %d 个 persona 动作）",
			current, len(cur), len(prev)+len(botPersonaAuditActions), previous, len(prev),
			len(botPersonaAuditActions))
	}

	have := make(map[string]bool, len(cur))
	for _, v := range cur {
		if have[v] {
			t.Errorf("%s 里出现重复值 %q（重建白名单时漏删旧行会这样）", current, v)
		}
		have[v] = true
	}
	for _, v := range prev {
		if !have[v] {
			t.Errorf("%s 丢失了既有动作 %q —— 运行期会 23514 → 事务回滚 → 接口 500", current, v)
		}
	}
	for _, v := range botPersonaAuditActions {
		if !have[v] {
			t.Errorf("%s 缺少本次新增动作 %q", current, v)
		}
	}

	added := make([]string, 0, len(botPersonaAuditActions))
	for _, v := range cur {
		if !containsString(prev, v) {
			added = append(added, v)
		}
	}
	if len(added) != len(botPersonaAuditActions) {
		t.Fatalf("本次只应新增 %v，实际新增 %v", botPersonaAuditActions, added)
	}
	for _, v := range botPersonaAuditActions {
		if !containsString(added, v) {
			t.Fatalf("本次新增动作与预期不符：实际 %v，期望 %v", added, botPersonaAuditActions)
		}
	}

	// 顺序也要保住：0039 的值列表必须是「0038 原序 + 新值追加在末尾」。
	// 顺序本身不影响 PG 语义，但它让 diff 一眼可审 —— 顺序一乱，就没人看得出手抄漏没漏。
	if !equalStringSlices(cur[:len(prev)], prev) {
		t.Error("0039 打乱了既有值的顺序：应当是 0038 的原序逐字保留，新值追加在末尾")
	}
}

// TestMigration0039DDLShape 钉住 0039 的结构性契约（设计 §5.1 / §5.4 / §8.2）。
func TestMigration0039DDLShape(t *testing.T) {
	const name = "0039_bot_persona.sql"
	sql := readMigrationSQL(t, name)
	body := stripSQLComments(sql)

	// 1) 幂等 + 只新增：表 / 列 / 索引 / 约束全部走 IF NOT EXISTS 或 DROP+ADD。
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS bot_personas",
		"ALTER TABLE bot_profiles\n  ADD COLUMN IF NOT EXISTS persona_id BIGINT",
		"DROP CONSTRAINT IF EXISTS admin_audit_action_check",
		"ADD CONSTRAINT admin_audit_action_check",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s 缺少片段 %q", name, want)
		}
	}

	// 2) 四条索引（1 条唯一版本键 + 2 条部分唯一 + 1 条联邦游标）。
	for _, idx := range []string{
		"bot_personas_slug_version_uniq",
		"bot_personas_one_active_uniq",
		"bot_personas_active_slug_uniq",
		"bot_personas_fed_seq_idx",
	} {
		if !strings.Contains(sql, "CREATE UNIQUE INDEX IF NOT EXISTS "+idx) &&
			!strings.Contains(sql, "CREATE INDEX IF NOT EXISTS "+idx) {
			t.Errorf("%s 缺少索引 %q", name, idx)
		}
	}

	// 3) 「同一 bot 只有一张 active 卡」必须是**部分唯一索引**，
	//    且过滤条件要带 deleted_at IS NULL（只算没被软删的行）。
	if !strings.Contains(sql, "ON bot_personas (bot_id)\n  WHERE is_active AND deleted_at IS NULL") {
		t.Error("bot_personas_one_active_uniq 的部分索引条件变了：必须只约束 is_active 且未软删的行")
	}

	// 4) persona_id 的外键必须是 ON DELETE SET NULL ——
	//    删卡不能连带删掉 bot 配置（那会让 bot 直接消失）。
	if !strings.Contains(sql, "REFERENCES bot_personas(id) ON DELETE SET NULL") {
		t.Error("bot_profiles.persona_id 的外键不是 ON DELETE SET NULL")
	}

	// 5) 三份密文列 + 评级 CHECK + 64 KiB 硬上限 + sha256 长度。
	for _, want := range []string{
		"body_cipher     BYTEA       NOT NULL",
		"parsed_cipher   BYTEA       NOT NULL",
		"front_cipher    BYTEA,",
		"CHECK (content_rating IN ('general', 'teen', 'mature'))",
		"CHECK (byte_size BETWEEN 0 AND 65536)",
		"CHECK (octet_length(body_sha256) = 32)",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s 缺少片段 %q", name, want)
		}
	}

	// 6) 扫描结果只允许存 rule_id/offset，**绝不存命中片段** ——
	//    这里是「列名就叫 scan_result，注释里写死不许存片段」的静态提醒位：
	//    JSONB 结构由应用层保证，库层挡不住，但至少保证这列不会被改名成 body_text 之类。
	if !strings.Contains(sql, "scan_result     JSONB       NOT NULL DEFAULT '{}'::jsonb") {
		t.Error("scan_result 列定义变了（它是唯一的危险内容落点，必须 JSONB 且默认空对象）")
	}

	// 7) 无 UPDATE 回填、无破坏性改列（ROLLBACK.md「数据层不能自动降级」）。
	if strings.Contains(strings.ToUpper(body), "UPDATE ") {
		t.Error("0039 不得含 UPDATE 回填语句（剔除注释后仍存在 UPDATE）")
	}
	if strings.Contains(strings.ToUpper(body), "DROP COLUMN") {
		t.Error("0039 不得含 DROP COLUMN（只允许加列）")
	}

	// 8) 文件末尾要附彻底回退的 DROP 清单（设计 §10），且顺序是
	//    「先撤 persona_id → 再删表 → 最后退回 54 值白名单」。
	dropCol := strings.Index(sql, "ALTER TABLE bot_profiles DROP COLUMN IF EXISTS persona_id")
	dropTbl := strings.Index(sql, "DROP TABLE IF EXISTS bot_personas;")
	if dropCol < 0 || dropTbl < 0 {
		t.Fatal("0039 末尾缺少彻底回退的 DROP 清单")
	}
	if dropCol > dropTbl {
		t.Error("回退清单顺序错误：必须先撤 persona_id（它引用 bot_personas）再删表")
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
