// 迁移 0041（v0.51.0 学习条目）的**静态**结构契约。
//
// 本机没有 PostgreSQL，0041 的真库验收（空库跑通、幂等、23505 去重、
// 部分唯一索引的实际行为）在 learn 包的 *_pg_test.go 里按 DSN 条件跳过，
// 真跑要在 n0 或测试库上做。这里能钉的只有「文件里到底写了什么」。
//
// 白名单守卫不在这里：它在 internal/httpapi/migration_0041_test.go，
// 那里可以复用 readMigration / extractCheckValues，与 0038 / 0039 两条同一解析口径。
package store

import (
	"strings"
	"testing"
)

// TestMigration0041DDLShape 钉住 0041 的结构性契约。
func TestMigration0041DDLShape(t *testing.T) {
	const name = "0041_bot_learning.sql"
	sql := readMigrationSQL(t, name)
	body := stripSQLComments(sql)

	// 1) 幂等 + 只新增：表 / 序列 / 索引 / 约束全部走 IF NOT EXISTS 或 DROP+ADD。
	for _, want := range []string{
		"CREATE SEQUENCE IF NOT EXISTS bot_learning_items_id_seq",
		"CREATE TABLE IF NOT EXISTS bot_learning_items",
		"DROP CONSTRAINT IF EXISTS admin_audit_action_check",
		"ADD CONSTRAINT admin_audit_action_check",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s 缺少片段 %q", name, want)
		}
	}

	// 2) 三条索引：两条部分唯一（去重键）+ 一条检索取候选。
	for _, idx := range []string{
		"bot_learning_bot_uniq", "bot_learning_user_uniq", "bot_learning_pick",
	} {
		if !strings.Contains(sql, "CREATE UNIQUE INDEX IF NOT EXISTS "+idx) &&
			!strings.Contains(sql, "CREATE INDEX IF NOT EXISTS "+idx) {
			t.Errorf("%s 缺少索引 %q", name, idx)
		}
	}

	// 3) 唯一索引必须是**部分**索引且带 state='active'：
	//    归档行不占去重键 —— 否则「删掉一条、再喂同样一条」会撞 23505，
	//    而那条内容明明已经不在 prompt 里了。
	if !strings.Contains(sql,
		"ON bot_learning_items (bot_id, body_sha256) WHERE state = 'active' AND scope = 'bot'") {
		t.Error("bot_learning_bot_uniq 的部分索引条件变了（必须只约束 active 的 bot 级行）")
	}
	if !strings.Contains(sql,
		"ON bot_learning_items (bot_id, owner_user_id, body_sha256) WHERE state = 'active' AND scope = 'user'") {
		t.Error("bot_learning_user_uniq 的部分索引条件变了（owner_user_id 必须在键里，否则 A 的记忆会顶掉 B 的）")
	}

	// 4) 明文列 / 密文列的分界与 0039 同口径：
	//    正文与标题是密文，结构性字段才是明文。
	for _, want := range []string{
		"body_cipher   BYTEA       NOT NULL",
		"title_cipher  BYTEA",
		"body_sha256   BYTEA       NOT NULL",
		"CHECK (body_chars > 0 AND body_chars <= 4000)",
		"CHECK (scope IN ('bot','user'))",
		"CHECK (kind IN ('knowledge','fact','episode','relation'))",
		"CHECK (source IN ('cli','admin','extract','chat'))",
		"CHECK (state IN ('active','archived'))",
		"CHECK (confidence BETWEEN 0 AND 1)",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s 缺少片段 %q", name, want)
		}
	}

	// 5) scope 与 owner 的一致性必须由库层兜住（记忆必须有主 / 知识必须无主）。
	if !strings.Contains(sql, "CONSTRAINT bot_learning_scope_ck CHECK (") {
		t.Error("缺少 bot_learning_scope_ck（scope 与 owner_user_id 的一致性约束）")
	}

	// 6) 零扩展：目标 PG 17 上一个扩展都没装，CREATE EXTENSION 会直接失败
	//    → 整支迁移回滚 → 服务起不来。检索必须是 Go 内实现的。
	if strings.Contains(strings.ToUpper(body), "CREATE EXTENSION") {
		t.Error("0041 不得包含 CREATE EXTENSION（目标库没有任何扩展）")
	}
	if strings.Contains(strings.ToLower(body), "vector(") {
		t.Error("0041 不得引入 vector 列类型（没有 pgvector）")
	}

	// 7) 无 UPDATE 回填、无破坏性改列（ROLLBACK.md「数据层不能自动降级」）。
	if strings.Contains(strings.ToUpper(body), "UPDATE ") {
		t.Error("0041 不得含 UPDATE 回填语句（剔除注释后仍存在 UPDATE）")
	}
	if strings.Contains(strings.ToUpper(body), "DROP COLUMN") {
		t.Error("0041 不得含 DROP COLUMN")
	}

	// 8) 文件末尾要附彻底回退的 DROP 清单，顺序是「先删索引 → 再删表 → 再删序列」。
	dropIdx := strings.Index(sql, "DROP INDEX IF EXISTS bot_learning_bot_uniq")
	dropTbl := strings.Index(sql, "DROP TABLE IF EXISTS bot_learning_items;")
	dropSeq := strings.Index(sql, "DROP SEQUENCE IF EXISTS bot_learning_items_id_seq;")
	if dropIdx < 0 || dropTbl < 0 || dropSeq < 0 {
		t.Fatal("0041 末尾缺少彻底回退的 DROP 清单")
	}
	if !(dropIdx < dropTbl && dropTbl < dropSeq) {
		t.Error("回退清单顺序错误：索引 → 表 → 序列")
	}

	// 9) 自检段必须在文件里（它确认上面几段真的执行过：
	//    applyOne 把整份文件塞进一次 Exec，中间某段被误删时不会有人报错）。
	if !strings.Contains(sql, "DO $$") {
		t.Error("0041 缺少自检 DO 块")
	}
	for _, col := range []string{"'body_cipher'", "'body_chars'", "'home_node'"} {
		if !strings.Contains(sql, col) {
			t.Errorf("自检段缺少列断言 %s", col)
		}
	}
}
