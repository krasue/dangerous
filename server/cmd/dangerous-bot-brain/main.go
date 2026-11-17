// Command dangerous-bot-brain 把某个机器人槽位切换到 CodeBuddy 大脑（运维工具）。
//
// 为什么不用管理 API：本机 admin 密码可能已被用户改过（env 里只剩初始密码），
// 而这个工具在服务器本机用 env 里的 DANGEROUS_MESSAGE_KEK 正确加密 token 写库，
// 不依赖任何账号口令，也不猜密码。
//
// 用法（在机器人所在节点、能读到 server.env 和 psql 的机器上）：
//
//	set -a; source ~/.config/dangerous/server.env; set +a
//	go run ./cmd/dangerous-bot-brain \
//	  -dsn "$DANGEROUS_DB_DSN" -bot 472 -slot 1 \
//	  -url https://<N2_PUBLIC_HOST>/api/brain -token '<BRAIN_TOKEN>' -model hy4flash
//
// 默认 dry-run，只打印将要执行的 SQL；加 -apply 才写库。
// 写库前把原槽位存入备份表 bot_model_slots_cbcli_bak（-rollback 可恢复）。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/crypto"
)

func main() {
	dsn := flag.String("dsn", os.Getenv("DANGEROUS_DB_DSN"), "Postgres DSN（默认读 DANGEROUS_DB_DSN）")
	botID := flag.Int64("bot", 472, "机器人账号 id")
	slot := flag.Int("slot", 1, "模型槽位号")
	url := flag.String("url", "", "桥接口 URL（http(s)://）")
	bin := flag.String("bin", "", "本机 CLI 路径（与 -url 二选一）")
	token := flag.String("token", "", "桥接口 Bearer token（由服务端 KEK 加密存储）")
	model := flag.String("model", "", "模型名（空=沿用原值，再空=hy4flash）")
	apply := flag.Bool("apply", false, "真正写库（默认 dry-run）")
	rollback := flag.Bool("rollback", false, "从备份表恢复原槽位")
	probe := flag.Bool("probe", false, "用真实槽位配置调一次 Provider，验证大脑链路")
	flag.Parse()

	if *dsn == "" {
		log.Fatal("缺 DSN：-dsn 或 DANGEROUS_DB_DSN")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, *dsn)
	if err != nil {
		log.Fatalf("连库失败: %v", err)
	}
	defer conn.Close(ctx)

	// ── probe：读真实槽位 → 解密 token → 用生产同款 Provider 调一次 ──
	if *probe {
		kek := os.Getenv("DANGEROUS_MESSAGE_KEK")
		mc, err := crypto.NewMessageCipher(kek, os.Getenv("DANGEROUS_MESSAGE_KEK_OLD"))
		if err != nil {
			log.Fatalf("构造密码器失败: %v", err)
		}
		store := bot.NewStore(nil, mc)
		var sl bot.BotModelSlot
		err = conn.QueryRow(ctx, `select bot_id,slot,protocol,base_url,model,api_key_cipher,headers_json_cipher,system_prompt
from bot_model_slots where bot_id=$1 and slot=$2`, *botID, *slot).
			Scan(&sl.BotID, &sl.Slot, &sl.Protocol, &sl.BaseURL, &sl.Model, &sl.APIKeyCipher, &sl.HeadersJSONCipher, &sl.SystemPrompt)
		if err != nil {
			log.Fatalf("读槽位失败: %v", err)
		}
		if err := store.DecryptSlot(&sl); err != nil {
			log.Fatalf("解密槽位凭据失败: %v", err)
		}
		fmt.Printf("probe 槽位：protocol=%s base_url=%s model=%s token长度=%d\n",
			sl.Protocol, sl.BaseURL, sl.Model, len(sl.APIKey))
		provider, err := bot.NewProvider(sl.Protocol)
		if err != nil {
			log.Fatalf("构造 Provider 失败: %v", err)
		}
		call := bot.CallParams{
			Model: sl.Model, BaseURL: sl.BaseURL, APIKey: sl.APIKey,
			SystemPrompt: sl.SystemPrompt, Timeout: 120 * time.Second,
			Messages: []bot.ChatMessage{{Role: "user", Content: "只回复两个字：收到"}},
		}
		var answer string
		if err := provider.Complete(ctx, call, func(ch bot.Chunk) error {
			answer += ch.Content
			return nil
		}); err != nil {
			log.Fatalf("Provider 调用失败: %v", err)
		}
		fmt.Printf("✅ Provider 返回：%q\n", answer)
		return
	}

	base := "bot_model_slots_cbcli_bak"
	if *rollback {
		sql := fmt.Sprintf(`UPDATE bot_model_slots s SET protocol=b.protocol, base_url=b.base_url, model=b.model
FROM %s b WHERE s.bot_id=b.bot_id AND s.slot=b.slot AND b.bot_id=$1 AND b.slot=$2`, base)
		fmt.Printf("=== 回滚 SQL ===\n%s;\n", sql)
		if !*apply {
			fmt.Println("(dry-run，加 -apply 生效)")
			return
		}
		if _, err := conn.Exec(ctx, sql, *botID, *slot); err != nil {
			log.Fatalf("回滚失败: %v", err)
		}
		fmt.Println("✅ 已回滚")
		return
	}

	if (*url == "") == (*bin == "") {
		log.Fatal("-url 与 -bin 必须且只能给一个")
	}
	newBase := *url
	if newBase == "" {
		newBase = *bin
	}
	if strings.HasPrefix(newBase, "http://") == false && strings.HasPrefix(newBase, "https://") == false && *url != "" {
		log.Fatal("-url 必须以 http(s):// 开头")
	}

	// 读原值
	var oldProto, oldBase, oldModel string
	err = conn.QueryRow(ctx, `select protocol,base_url,model from bot_model_slots where bot_id=$1 and slot=$2`, *botID, *slot).
		Scan(&oldProto, &oldBase, &oldModel)
	if err != nil {
		log.Fatalf("读原槽位失败（槽位不存在？）: %v", err)
	}
	fmt.Printf("原值：protocol=%s base_url=%s model=%s\n", oldProto, oldBase, oldModel)

	newModel := *model
	if newModel == "" {
		newModel = oldModel
	}
	if newModel == "" {
		newModel = "hy4flash"
	}

	// 加密 token（如有）
	var cipherCT []byte
	var keyVer int
	var last4 string
	if strings.TrimSpace(*token) != "" {
		kek := os.Getenv("DANGEROUS_MESSAGE_KEK")
		oldKEK := os.Getenv("DANGEROUS_MESSAGE_KEK_OLD")
		if kek == "" {
			log.Fatal("给了 -token 但环境里没有 DANGEROUS_MESSAGE_KEK，无法加密")
		}
		mc, err := crypto.NewMessageCipher(kek, oldKEK)
		if err != nil {
			log.Fatalf("构造密码器失败: %v", err)
		}
		cipherCT, keyVer, err = bot.SealCredential(mc, *botID, *slot, "api_key", []byte(*token))
		if err != nil {
			log.Fatalf("加密 token 失败: %v", err)
		}
		last4 = bot.APIKeyLast4(*token)
	}

	fmt.Printf("新值：protocol=codebuddy_cli base_url=%s model=%s token加密=%v\n", newBase, newModel, len(cipherCT) > 0)

	// 备份表 + UPDATE（参数化，避免注入）
	sqlCreateBak := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
  bot_id BIGINT NOT NULL, slot SMALLINT NOT NULL,
  protocol TEXT NOT NULL, base_url TEXT NOT NULL, model TEXT NOT NULL,
  backed_up_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (bot_id,slot)
)`, base)
	sqlBackup := fmt.Sprintf(`INSERT INTO %s (bot_id,slot,protocol,base_url,model)
VALUES ($1,$2,$3,$4,$5) ON CONFLICT (bot_id,slot) DO NOTHING`, base)
	sqlUpdate := `UPDATE bot_model_slots
SET protocol='codebuddy_cli', base_url=$1, model=$2,
    api_key_cipher=CASE WHEN $3::bytea IS NULL THEN api_key_cipher ELSE $3::bytea END,
    api_key_last4=CASE WHEN $4::text IS NULL THEN api_key_last4 ELSE $4::text END,
    api_key_version=CASE WHEN $5::smallint IS NULL THEN api_key_version ELSE $5::smallint END
WHERE bot_id=$6 AND slot=$7`

	fmt.Println("=== 将执行（token 密文不打印）===")
	fmt.Println(sqlCreateBak)
	fmt.Println(sqlBackup)
	fmt.Println(sqlUpdate)
	if !*apply {
		fmt.Println("(dry-run，加 -apply 生效)")
		return
	}
	var ctArg any
	if len(cipherCT) > 0 {
		ctArg = cipherCT
	}
	var last4Arg any
	if last4 != "" {
		last4Arg = last4
	}
	var verArg any
	if len(cipherCT) > 0 {
		verArg = keyVer
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		log.Fatalf("开事务失败: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, sqlCreateBak); err != nil {
		log.Fatalf("建备份表失败: %v", err)
	}
	if _, err := tx.Exec(ctx, sqlBackup, *botID, *slot, oldProto, oldBase, oldModel); err != nil {
		log.Fatalf("备份失败: %v", err)
	}
	if _, err := tx.Exec(ctx, sqlUpdate, newBase, newModel, ctArg, last4Arg, verArg, *botID, *slot); err != nil {
		log.Fatalf("写槽位失败: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		log.Fatalf("提交失败: %v", err)
	}
	fmt.Println("✅ 已切换（无需重启服务，槽位实时读库）")
}
