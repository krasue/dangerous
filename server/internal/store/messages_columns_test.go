package store

import (
	"reflect"
	"strings"
	"testing"
)

// TestMessageColumnsMatchScanTargets 守的是本项目最容易漏、且只会在运行期
// 炸掉的一处：messageColumns 与 scanMessageRow 必须**逐列对字段**。
//
// 为什么值得一个专门的用例：
//   - messageColumns 是共享常量，被 4 条 SQL 用（messages.go 3 条 + mentions.go 1 条），
//     加一列就全部生效 —— 这是好事，也是最容易让人以为「改一处就够了」的地方；
//   - scanMessageRow 返回的 []any 必须同序同类型，漏一处/错一处的后果不是编译错误，
//     而是**所有消息读取**时 panic 或静默错列；
//   - 错列不会让任何现有测试变红，除非有人在真机上看到「一条文字消息标着 12 秒」。
//
// 🔴 v0.39.0 修：原来这个用例只比**数量**，于是 QA 做了一个变异 ——
// 把 `&m.KeyVersion` 与 `&m.HitCount` 互换（数量不变）—— 整套 `go test ./...`
// 15 个包全绿，没有任何测试抓到。实际后果是每条消息的 key_version 被读进
// hit_count，解密全挂或静默错数据。
//
// 现在不只比数量，而是逐列算出**它应该落到哪个字段**，并核对扫描目标
// 真的指向那个字段的地址。换位、漏列、错类型全部会红。
func TestMessageColumnsMatchScanTargets(t *testing.T) {
	cols := parseMessageColumns(t)
	var m MessageRow
	targets := scanMessageRow(&m)

	if len(targets) != len(cols) {
		t.Fatalf("列数 %d 与扫描目标数 %d 不一致：\n列=%v", len(cols), len(targets), cols)
	}

	// duration_ms 必须在列里（v0.39.0 新增）。单独断言一次是因为它最容易被
	// 后面的人当成「只属于语音」而漏在共享常量外面 —— 而那种漏法是**对称**的
	// （列和扫描目标一起漏），上面的映射检查发现不了。
	foundDuration := false
	for _, c := range cols {
		if c == "duration_ms" {
			foundDuration = true
		}
	}
	if !foundDuration {
		t.Fatalf("messageColumns 缺少 duration_ms：%v", cols)
	}

	// v.Field(i) 的地址与扫描目标指针比较，反推出「这一列实际扫进了哪个字段」。
	v := reflect.ValueOf(&m).Elem()
	for i, col := range cols {
		rv := reflect.ValueOf(targets[i])
		if rv.Kind() != reflect.Ptr || rv.IsNil() {
			t.Fatalf("第 %d 列 %s 的扫描目标不是非空指针（%T）", i+1, col, targets[i])
		}
		addr := rv.Pointer()

		actual := ""
		for j := 0; j < v.NumField(); j++ {
			f := v.Field(j)
			if f.CanAddr() && f.Addr().Pointer() == addr {
				actual = v.Type().Field(j).Name
				break
			}
		}
		if actual == "" {
			t.Fatalf("第 %d 列 %s 的扫描目标不是 MessageRow 的字段（是不是扫进了临时变量？）", i+1, col)
		}

		want := fieldNameForColumn(col)
		if _, ok := v.Type().FieldByName(want); !ok {
			t.Fatalf("第 %d 列 %s 推出字段名 %s，但 MessageRow 没有这个字段", i+1, col, want)
		}
		if actual != want {
			t.Fatalf("第 %d 列 %s 扫进了 %s，应为 %s —— 列序与 scanMessageRow 错位了", i+1, col, actual, want)
		}
	}
}

// parseMessageColumns 把 messageColumns 拆成列名（去掉 m. 前缀）。
func parseMessageColumns(t *testing.T) []string {
	t.Helper()
	cols := make([]string, 0, 20)
	for _, part := range strings.Split(messageColumns, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		cols = append(cols, strings.TrimPrefix(name, "m."))
	}
	if len(cols) == 0 {
		t.Fatal("messageColumns 解析为空，常量格式变了？")
	}
	return cols
}

// fieldNameForColumn 把 snake_case 列名推成 Go 字段名（message_id → MessageID）。
//
// 这份「命名约定」是**独立于扫描代码**的另一处知识，正是它能抓住换位：
// 若有人把 &m.KeyVersion 与 &m.HitCount 对调，两列推出的期望字段不变，
// 而实际扫进的字段变了，立刻红。
//
// 缩写词按项目既有风格全大写（ID / MS / URL / IP）。新增列若带别的缩写，
// 在这里补一项即可 —— 补错会立刻被这条用例发现，而不是等到线上错列。
func fieldNameForColumn(col string) string {
	acronyms := map[string]bool{
		"id": true, "ms": true, "url": true, "ip": true,
		"uri": true, "json": true, "api": true, "html": true, "ttl": true,
	}
	var b strings.Builder
	for _, seg := range strings.Split(col, "_") {
		if seg == "" {
			continue
		}
		if acronyms[strings.ToLower(seg)] {
			b.WriteString(strings.ToUpper(seg))
			continue
		}
		b.WriteString(strings.ToUpper(seg[:1]))
		b.WriteString(seg[1:])
	}
	return b.String()
}

// TestFieldNameForColumn 锁住上面那个约定本身（它错了，前一条用例会给出
// 误导性的错误信息 —— 把「约定写错」误报成「扫描错位」）。
func TestFieldNameForColumn(t *testing.T) {
	cases := map[string]string{
		"id":                "ID",
		"message_id":        "MessageID",
		"client_msg_id":     "ClientMsgID",
		"conversation_type": "ConversationType",
		"conversation_key":  "ConversationKey",
		"sender_id":         "SenderID",
		"peer_id":           "PeerID",
		"room_id":           "RoomID",
		"kind":              "Kind",
		"content_cipher":    "ContentCipher",
		"blob_id":           "BlobID",
		"duration_ms":       "DurationMS",
		"key_version":       "KeyVersion",
		"hit_count":         "HitCount",
		"created_at":        "CreatedAt",
		"recalled_at":       "RecalledAt",
		"quoted_message_id": "QuotedMessageID",
	}
	for col, want := range cases {
		if got := fieldNameForColumn(col); got != want {
			t.Fatalf("fieldNameForColumn(%q) = %q，应为 %q", col, got, want)
		}
	}
}
