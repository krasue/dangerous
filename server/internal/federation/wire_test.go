package federation

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
)

// TestFriendEventAppliesEverywhere 好友事件的落点：全网广播，每台都应用。
//
// v0.37.0 之前这里是 5×2 的方向矩阵（哪个动作该由哪台处理）。它依赖「用户只在
// 自己家节点登录」，而联邦的核心用途就是异地登录 —— 矩阵一旦成立，异地加好友
// 必然失败，且不报错（申请落在一台他不登录的机器上）。
//
// 所以现在钉的是**反面**：五个动作，只要签名者不是自己，本节点就应当应用。
// 这条断言看着平淡，它的价值在于「谁把方向矩阵加回来，这里就红」。
func TestFriendEventAppliesEverywhere(t *testing.T) {
	const (
		self = int16(0) // 本节点（n0 是合法节点号，不是哨兵）
		peer = int16(1) // 签名者
		third = int16(2) // 第三台节点：三方联邦时，事件也会到这里
	)
	for _, action := range []string{FriendEventRequest, FriendEventAccept,
		FriendEventReject, FriendEventCancel, FriendEventDissolve} {
		ev := PushFriendEvent{Action: action, FromID: 11, ToID: 22}
		if !ev.AppliesHere(self, peer) {
			t.Fatalf("%s：对端发来的事件必须在本节点应用（全网广播）", action)
		}
		// 签名者是谁都不影响：异地登录时签名节点可能是第三台。
		if !ev.AppliesHere(self, third) {
			t.Fatalf("%s：第三台节点代签的事件同样要应用", action)
		}
		// 自签自取：一定是配置事故或冒充。
		if ev.AppliesHere(self, self) {
			t.Fatalf("%s：🔴 签名者等于本节点时必须拒绝", action)
		}
	}
}

// TestKnownFriendAction 动作是闭集：未知动作必须被拒，不能沉默。
//
// 沉默（200）会让「对端把协议改坏了」表现为「好友申请发出去没反应」，
// 而两边日志都干干净净 —— 这类故障只能靠人肉复现，代价极高。
func TestKnownFriendAction(t *testing.T) {
	for _, a := range []string{FriendEventRequest, FriendEventAccept, FriendEventReject,
		FriendEventCancel, FriendEventDissolve} {
		if !KnownFriendAction(a) {
			t.Fatalf("%q 应当被识别", a)
		}
	}
	for _, a := range []string{"", "REQUEST", "block", "unknown", "request "} {
		if KnownFriendAction(a) {
			t.Fatalf("%q 不该被识别为合法动作（大小写与空格都不放宽）", a)
		}
	}
}

// ─────────── 学习条目线上格式的字节级守卫（v0.53.1）───────────
//
// 为什么这一组必须断言**序列化之后的字节**，而不是断言结构体字段：
//
// v0.49.5 的事故——ChatMessage 少了 json tag，发给上游的是 {"Role":"user"}
// 而不是 {"role":"user"}，上游回 422，机器人从 v0.19 起一句话都没发出去过，
// 而单测全绿：单测走 mock provider，从不经过 JSON 往返。教训写进了 CHANGELOG：
// **凡是要发给外部的报文，守卫必须断言序列化后的字节。**
//
// 学习条目比那更容易翻车：它除了键名之外还有两条额外风险
//   ① []byte（密文）必须是 base64 字符串，换成数组/hex 都是线上不兼容；
//   ② 可选字段若把 omitempty 丢了，线上会变成 "title_cipher": null，
//      对端分不清「没有标题」与「字段存在但为空」。
// 两条都不会让 Go 编译失败，也都能让同步"成功、条数对、正文解不开"。

// wireLearningItemJSONKeys 是 WireLearningItem 的**精确**线上键名集合。
//
// 与结构体声明一一对应。线上格式新增字段时，这里必须同时改 —— 这正是它
// 存在的意义：让"加了个字段"从静默发生变成一次必须显式改清单的动作
// （对端是旧版本时，多一个键会被它的 json.Unmarshal 忽略，于是症状是
// "这个字段永远同步不过去"，没有任何报错）。
var wireLearningItemJSONKeys = []string{
	"id", "bot_id", "scope", "owner_user_id", "kind",
	"title_cipher", "body_cipher", "body_sha256",
	"body_chars", "source", "confidence", "state",
	"home_node", "fed_seq", "created_at", "updated_at", "last_used_at",
}

// fullWireLearningItem 造一条**每个字段都填满**的线上学习条目。
//
// 每个字段都填是刻意的：只有全填的报文才能同时验出"键名对不对"与
// "omitempty 有没有误伤"，空字段的报文无法区分这两件事。
func fullWireLearningItem() WireLearningItem {
	owner := int64(999)
	created := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	updated := created.Add(90 * time.Minute)
	lastUsed := updated.Add(2 * time.Hour)
	// 32 字节摘要用递增字节填充：全 0 会让"少搬了一半字节"也看起来正常。
	sha := make([]byte, 32)
	for i := range sha {
		sha[i] = byte(i + 1)
	}
	return WireLearningItem{
		ID:          (int64(1) << 43) | 31,
		BotID:       (int64(1) << 43) | 21,
		Scope:       "user",
		OwnerUserID: &owner,
		Kind:        "fact",
		TitleCipher: []byte{0x10, 0x20, 0x30, 0x40},
		BodyCipher:  []byte{0x00, 0x01, 0xfe, 0xff, 0x7f, 0x80},
		BodySHA256:  sha,
		BodyChars:   42,
		Source:      "chat",
		Confidence:  0.75,
		State:       "active",
		HomeNode:    1,
		FedSeq:      9,
		CreatedAt:   created,
		UpdatedAt:   updated,
		LastUsedAt:  &lastUsed,
	}
}

// TestWireLearningItemJSONKeys 钉住线上报文的**键名、类型与可选字段语义**。
//
// 这条用例覆盖 v0.49.5 的整个失败面：键名错（PascalCase）、类型错（[]byte
// 不是字符串）、可选字段变成 null。三者都不会编译失败，也都能让对端
// "收到 200、条数也对、内容不可用"。
func TestWireLearningItemJSONKeys(t *testing.T) {
	item := fullWireLearningItem()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("Marshal 失败：%v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("把报文解成 map 失败：%v（raw=%s）", err, raw)
	}

	// ① 精确键集合：既不许少（对端拿不到这个字段），也不许多（清单之外的键
	//    在旧版本对端上会被静默忽略，等于字段永远同步不过去）。
	allowed := make(map[string]bool, len(wireLearningItemJSONKeys))
	for _, k := range wireLearningItemJSONKeys {
		allowed[k] = true
	}
	for k := range got {
		if !allowed[k] {
			t.Errorf("出现清单外的键 %q：线上格式加字段必须同时改 wireLearningItemJSONKeys"+
				"（raw=%s）", k, raw)
		}
	}
	for _, k := range wireLearningItemJSONKeys {
		if _, ok := got[k]; !ok {
			t.Errorf("缺少键 %q：对端读不到这个字段（raw=%s）", k, raw)
		}
	}

	// ② 没有任何 PascalCase 键 —— v0.49.5 那个坑的直接守卫。
	//
	// Go 在缺 tag 时会把字段名原样输出（BotID / BodyCipher / HomeNode …），
	// 而 encoding/json 的反序列化是**大小写不敏感**的，所以在 Go 与 Go 之间
	// 自测永远看不出问题；坏在跨语言/跨版本的对端，以及任何按字面量取键的
	// 中间层（网关规则、审计日志解析器）。
	for k := range got {
		if r := []rune(k); len(r) > 0 && r[0] >= 'A' && r[0] <= 'Z' {
			t.Errorf("键 %q 是 PascalCase：结构体字段缺 json tag 或 tag 被改坏"+
				"（对照 v0.49.5：{\"Role\":\"user\"} 让机器人一句话都没发出去过）", k)
		}
	}

	// ③ []byte 必须是 base64 的 **string**：不能是数组、不能是 null。
	//
	// 解成数组（[]int / 逐字节对象）会让报文体积膨胀 3~4 倍（一条 4000 字的
	// 正文直接顶到隧道单页上限），解成 null 会让对端把"有密文但格式不对"
	// 当成"没有密文"。顺便用 StdEncoding 解回去逐字节比对：换成 hex 或
	// URL-safe 变体也能过类型检查，但解出来的字节就变了。
	byteFields := []struct {
		key  string
		want []byte
	}{
		{"title_cipher", item.TitleCipher},
		{"body_cipher", item.BodyCipher},
		{"body_sha256", item.BodySHA256},
	}
	for _, f := range byteFields {
		v, ok := got[f.key]
		if !ok {
			continue // 由 ① 报过
		}
		s, isString := v.(string)
		if !isString {
			t.Errorf("%q 解出来的类型是 %T，期望 string —— []byte 在 JSON 里必须是"+
				" base64 字符串（数组会让一条 4000 字正文的报文膨胀数倍）", f.key, v)
			continue
		}
		if s == "" {
			t.Errorf("%q 解出来是空串，但源字段非空（body_cipher 为空会被对端判成「缺少正文密文」）", f.key)
			continue
		}
		back, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Errorf("%q 不是标准 base64：%v（换成 hex / URL-safe 变体都会让对端解出别的字节）", f.key, err)
			continue
		}
		if !bytes.Equal(back, f.want) {
			t.Errorf("%q 经 base64 还原后与原字节不同：%x ≠ %x", f.key, back, f.want)
		}
	}

	// ④ time.Time 必须是 RFC3339 字符串。
	//
	// 若有人把 CreatedAt 改成 unix 秒（int64），Go 两侧仍能编译、仍能互解，
	// 但精度语义变了：fed_seq 之外的"这条是什么时候产生的"直接丢失，
	// 而排查「对端那条知识是哪天写的」只能靠它。
	timeFields := []struct {
		key  string
		want time.Time
	}{
		{"created_at", item.CreatedAt},
		{"updated_at", item.UpdatedAt},
		{"last_used_at", *item.LastUsedAt},
	}
	for _, f := range timeFields {
		v, ok := got[f.key]
		if !ok {
			continue
		}
		s, isString := v.(string)
		if !isString {
			t.Errorf("%q 解出来的类型是 %T，期望 RFC3339 字符串", f.key, v)
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Errorf("%q = %q 不是 RFC3339：%v", f.key, s, err)
			continue
		}
		if !parsed.Equal(f.want) {
			t.Errorf("%q 往返后时刻变了：%v ≠ %v", f.key, parsed, f.want)
		}
	}

	// ⑤ omitempty 的语义：可选字段置空后**键必须消失**，而不是变成 null。
	//
	// 为什么不是 null：接收端把 title_cipher 解成 []byte，null 会得到 nil，
	// 于是"没有标题"和"标题字段存在但为空"在类型上无法区分 —— 现在能混过去
	// 是因为两者处理相同，一旦将来要给"空标题"另一种语义，这个歧义就成了
	// 数据丢失点。而 owner_user_id 变 null 更直接：validate 里
	// `w.OwnerUserID != nil` 是"知识带了 owner"的判断依据。
	minimal := fullWireLearningItem()
	minimal.TitleCipher = nil
	minimal.OwnerUserID = nil
	minimal.LastUsedAt = nil
	rawMin, err := json.Marshal(minimal)
	if err != nil {
		t.Fatalf("Marshal（空可选字段）失败：%v", err)
	}
	var gotMin map[string]any
	if err := json.Unmarshal(rawMin, &gotMin); err != nil {
		t.Fatalf("把报文解成 map 失败：%v（raw=%s）", err, rawMin)
	}
	for _, k := range []string{"title_cipher", "owner_user_id", "last_used_at"} {
		if v, present := gotMin[k]; present {
			t.Errorf("可选字段 %q 应当被 omitempty 省略，实际出现且值为 %#v"+
				"（raw=%s）—— 变成 null 会让对端分不清「没有这个值」与「值为空」", k, v, rawMin)
		}
	}
	// 但必填字段不能被顺手 omitempty 掉：body_cipher / body_sha256 为空
	// 在 validate 里是硬拒，静默省略只会把错误从发送端挪到接收端。
	for _, k := range []string{"body_cipher", "body_sha256", "bot_id", "fed_seq"} {
		if _, present := gotMin[k]; !present {
			t.Errorf("必填字段 %q 被省略了：它没有 omitempty，省略说明 tag 被改坏", k)
		}
	}
	// 空切片（非 nil）与 nil 在 omitempty 下同义：都没有标题。
	// 钉住这条约定，免得将来有人为了"保留空标题"改成 json:"title_cipher"。
	emptySlice := fullWireLearningItem()
	emptySlice.TitleCipher = []byte{}
	rawEmpty, err := json.Marshal(emptySlice)
	if err != nil {
		t.Fatalf("Marshal（空切片）失败：%v", err)
	}
	var gotEmpty map[string]any
	if err := json.Unmarshal(rawEmpty, &gotEmpty); err != nil {
		t.Fatalf("把报文解成 map 失败：%v（raw=%s）", err, rawEmpty)
	}
	if v, present := gotEmpty["title_cipher"]; present {
		t.Errorf("空切片 []byte{} 也应被 omitempty 省略，实际 %#v：nil 与空切片在本协议里"+
			"同义（都没有标题），两种形态流出会让对端要写两套判断", v)
	}
}

// testKEKHex 是**测试专用**的 32 字节 hex KEK（0x00..0x1f），
// 写死在这里：不读环境变量、不读配置文件、不连任何库。
// 与 crypto/message_test.go 的 testKEKA 同值 —— 复制而没有导出，是因为
// 那边的常量属于 crypto 包的测试文件（包外不可见），为了测试去导出生产
// 包里的测试夹具是本末倒置。
const testKEKHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// TestWireLearningItemSealOpenRoundTrip 走一遍**真的**加密 → JSON → 解密。
//
// 这是这一组里唯一能证明"对端真的解得开"的用例。前一条只断言键名与类型：
// 键名全对、类型全对、密文在搬运途中被改了一个字节，前一条依然全绿，而线上
// 表现为「同步成功、条数对、正文解不开（GCM 认证失败）」。
//
// 反向对照（item_id 差 1 / field 换成 title 必须报错）不是锦上添花：
// 没有它，一个"把 aad 参数丢掉、直接 Seal(plaintext, nil)"的实现同样会让
// 正向断言通过，而那时密文可以在条目之间、title 与 body 之间任意搬运。
func TestWireLearningItemSealOpenRoundTrip(t *testing.T) {
	const (
		botID  = (int64(1) << 43) | 21
		itemID = (int64(1) << 43) | 31
	)
	c, err := crypto.NewMessageCipher(testKEKHex, "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败：%v", err)
	}

	// 明文刻意混入多字节 UTF-8、换行、emoji、转义字符：JSON 字符串往返
	// 只做转义不做规范化，任何"顺手清洗"都会在这里暴露。
	body := "记忆：他住在杭州，母亲有糖尿病，上週说自己月底要离职。\n" +
		"第二行：ASCII + emoji 🙂 + 引号 \"x\" + 反斜杠 \\ + 制表符\t。"
	title := "关于这个人"

	bodyCT, err := c.Seal([]byte(body), crypto.LearnAAD(botID, itemID, "body"))
	if err != nil {
		t.Fatalf("加密正文失败：%v", err)
	}
	titleCT, err := c.Seal([]byte(title), crypto.LearnAAD(botID, itemID, "title"))
	if err != nil {
		t.Fatalf("加密标题失败：%v", err)
	}

	item := fullWireLearningItem()
	item.ID = itemID
	item.BotID = botID
	item.Scope = "bot"       // 知识：必须无 owner，否则 validate 拒
	item.OwnerUserID = nil   // 同上
	item.Kind = "knowledge"  // 与 scope=bot 配套
	item.BodyCipher = bodyCT // 归属节点原样搬运的那段密文
	item.TitleCipher = titleCT
	item.BodySHA256 = item.BodySHA256[:32]
	item.BodyChars = len([]rune(body))

	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("Marshal 失败：%v", err)
	}
	var back WireLearningItem
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal 失败：%v（raw=%s）", err, raw)
	}

	// 先确认密文本身逐字节没被 JSON 层改写（截断 / 转义 / 换行折叠都会
	// 在这里先红，比 GCM 的"认证失败"更好定位）。
	if !bytes.Equal(back.BodyCipher, bodyCT) {
		t.Fatalf("正文密文经 JSON 往返后字节变了：%d 字节 → %d 字节", len(bodyCT), len(back.BodyCipher))
	}
	if !bytes.Equal(back.TitleCipher, titleCT) {
		t.Fatalf("标题密文经 JSON 往返后字节变了：%d 字节 → %d 字节", len(titleCT), len(back.TitleCipher))
	}

	// 接收端：用**从线上格式解出来的**密文与 AAD 解一次。
	gotBody, err := c.Open(back.BodyCipher, crypto.LearnAAD(back.BotID, back.ID, "body"))
	if err != nil {
		t.Fatalf("对端解不开正文：%v（两端共享同一把消息 KEK 是复制的硬前提）", err)
	}
	if string(gotBody) != body {
		t.Fatalf("正文解出来不等于原文：\n got=%q\nwant=%q", string(gotBody), body)
	}
	gotTitle, err := c.Open(back.TitleCipher, crypto.LearnAAD(back.BotID, back.ID, "title"))
	if err != nil {
		t.Fatalf("对端解不开标题：%v", err)
	}
	if string(gotTitle) != title {
		t.Fatalf("标题解出来不等于原文：got=%q want=%q", string(gotTitle), title)
	}

	// 反向对照 ①：item_id 差 1 必须解不开。
	//
	// 这一条区分「AAD 真的被绑定了」与「AAD 参数根本没被用上」—— 后者在
	// 正向断言下完全看不出问题。线上后果：条目被归档后重新喂同样一条会拿到
	// 新 id，若 AAD 不含 item_id，新行会解出旧字节，用户看到的是上一版内容。
	if _, err := c.Open(back.BodyCipher, crypto.LearnAAD(botID, itemID+1, "body")); err == nil {
		t.Fatal("🔴 item_id 差 1 仍然解得开：LearnAAD 没被绑定，密文可以在条目之间搬运" +
			"（归档后重新导入会读到上一版的字节）")
	} else if !errors.Is(err, crypto.ErrMessageAuth) {
		t.Fatalf("item_id 不匹配时报的不是认证失败而是 %v：本用例可能失效", err)
	}

	// 反向对照 ②：正文密文不能在 title 的 AAD 下解开。
	//
	// title / body 互换的后果是「形状对、内容错」：标题栏显示正文、prompt 里
	// 出现标题，而所有日志都正常。
	if _, err := c.Open(back.BodyCipher, crypto.LearnAAD(botID, itemID, "title")); err == nil {
		t.Fatal("🔴 正文密文在 title 的 AAD 下解得开：title 与 body 两列可以互换")
	}
}
