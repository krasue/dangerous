// 迁移 0039（v0.47.0 / P1 角色卡）的**静态**结构契约。
//
// 🔴 本机没有 PostgreSQL，0039 的真库验收（设计 §8.2 的 1–3、5–7：空库跑一次、
// 连跑两次幂等、pg_constraint 计数、23514 / 23505 的实际报错码、存量零变化）
// 必须在 n0 上补。这里能钉的只有「文件里到底写了什么」。
//
// 白名单守卫（§8.2 第 4 条）**不在这里**：它在 internal/httpapi/migration_0039_test.go，
// 那里可以复用 push_announce_test.go 已经写好的 readMigration / extractCheckValues，
// 与 TestMigration0038AuditWhitelistKeepsAllPreviousValues 保持同一解析口径。
// 一个断言只留一处实现，否则两边漂移时不知道该信谁。
package store

import (
	"io/fs"
	"strings"
	"testing"
)

// readMigrationSQL 读内嵌迁移文件。
func readMigrationSQL(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(migrationFiles, "migrations/"+name)
	if err != nil {
		t.Fatalf("读取迁移 %s 失败: %v", name, err)
	}
	return string(data)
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

// TestMigration0039DDLShape 钉住 0039 的结构性契约（设计 §5.1 / §5.4 / §10）。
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
	//    这几条必须与 bot 包的常量对齐：PersonaMaxBytes = 65536、BodySHA256 长度 32、
	//    content_rating 三值。任意一侧改了另一侧没跟，就是「迁移绿、写入 23514」。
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

	// 6) 扫描结果只允许存 rule_id/offset/level，**绝不存命中片段**。
	//    JSONB 结构由应用层保证，库层挡不住；这条至少保证该列不会被改名成
	//    body_text 之类，也不会被改成可空 / 无默认值。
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
