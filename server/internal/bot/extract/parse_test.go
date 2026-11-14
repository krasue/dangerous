package extract

// 输出解析的单元用例（纯内存，不触库）。
//
// 🔴 本文件里没有任何一句「发给模型的话」：模型的输出都是最小 JSON 形状，
// 标题 / 正文一律用 t1 / b1 这种无意义串。它们只用来证明「解析器认得这个形状」，
// 不是可用的示例内容（示例内容也是提示词的一种，v0.50.3 的教训）。

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// promptFingerprint 是「不该被打印出来的明文」的替身：只给字数与前 8 位 sha256。
//
// 为什么失败分支也不打 %q：`go test -v` 的输出会被整段贴进验收报告、聊天记录、issue，
// 而提示词是**运营方写的产品文案**，不属于程序。一次失败分支就足以把它带出去 ——
// 而且恰恰是在「出问题」的时候，那时人最容易把整段输出原样保存下来。
//
// 指纹够回答「是同一个东西吗」这个问题（诊断需要的正是这个），又不泄漏一个字。
func promptFingerprint(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%d 字/sha %s", len([]rune(s)), hex.EncodeToString(sum[:4]))
}

func TestParseModelOutputAcceptsValidShapes(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantItems int
	}{
		{"标准对象", `{"items":[{"kind":"fact","title":"t1","body":"b1"}]}`, 1},
		{"空数组", `{"items":[]}`, 0},
		{"items 为 null", `{"items":null}`, 0},
		{"空对象", `{}`, 0},
		{"三种 kind 都接受", `{"items":[
			{"kind":"fact","title":"t1","body":"b1"},
			{"kind":"episode","title":"t2","body":"b2"},
			{"kind":"relation","title":"t3","body":"b3"}
		]}`, 3},
		{"markdown 围栏", "```json\n{\"items\":[{\"kind\":\"fact\",\"title\":\"t1\",\"body\":\"b1\"}]}\n```", 1},
		{"前后有废话", `sure: {"items":[{"kind":"fact","title":"t1","body":"b1"}]} done`, 1},
		{"首尾空白", "  \n\t{\"items\":[]}\n  ", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := ParseModelOutput(c.raw)
			if err != nil {
				t.Fatalf("不该失败：%v", err)
			}
			if len(res.Items) != c.wantItems {
				t.Fatalf("条数 = %d，期望 %d", len(res.Items), c.wantItems)
			}
			if res.Dropped != 0 {
				t.Fatalf("合法输入不该有丢弃，实际 %d（%v）", res.Dropped, res.Reasons)
			}
		})
	}
}

func TestParseModelOutputRejectsNonJSON(t *testing.T) {
	for _, raw := range []string{"", "   ", "not json", "<html></html>", "[1,2,3]"} {
		if _, err := ParseModelOutput(raw); !errors.Is(err, ErrParse) {
			t.Fatalf("输入 %q 应返回 ErrParse，实际 %v", raw, err)
		}
	}
}

func TestParseModelOutputDropsSingleBadItem(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantReason string
	}{
		{"kind 缺失", `{"items":[{"title":"t","body":"b"}]}`, DropKindInvalid},
		{"kind 是 knowledge（知识是 bot 级）", `{"items":[{"kind":"knowledge","title":"t","body":"b"}]}`, DropKindInvalid},
		{"kind 大小写不匹配", `{"items":[{"kind":"Fact","title":"t","body":"b"}]}`, DropKindInvalid},
		{"title 空", `{"items":[{"kind":"fact","title":"   ","body":"b"}]}`, DropTitleEmpty},
		{"body 空", `{"items":[{"kind":"fact","title":"t","body":""}]}`, DropBodyEmpty},
		{"title 超长", `{"items":[{"kind":"fact","title":"` + strings.Repeat("t", MaxTitleChars+1) + `","body":"b"}]}`, DropTitleTooLong},
		{"body 超长", `{"items":[{"kind":"fact","title":"t","body":"` + strings.Repeat("b", MaxBodyChars+1) + `"}]}`, DropBodyTooLong},
		{"confidence 为负", `{"items":[{"kind":"fact","title":"t","body":"b","confidence":-0.1}]}`, DropConfidenceRange},
		{"confidence 大于 1", `{"items":[{"kind":"fact","title":"t","body":"b","confidence":1.01}]}`, DropConfidenceRange},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := ParseModelOutput(c.raw)
			if err != nil {
				t.Fatalf("单条非法不该让整批失败：%v", err)
			}
			if len(res.Items) != 0 {
				t.Fatalf("应丢弃该条，实际落了 %d 条", len(res.Items))
			}
			if res.Dropped != 1 {
				t.Fatalf("丢弃数 = %d，期望 1", res.Dropped)
			}
			if len(res.Reasons) != 1 || res.Reasons[0] != c.wantReason+"=1" {
				t.Fatalf("丢弃原因 = %v，期望 [%s=1]", res.Reasons, c.wantReason)
			}
		})
	}
}

// TestParseModelOutputKeepsGoodItemsBesideBadOnes 一条坏的不能把好的废掉。
func TestParseModelOutputKeepsGoodItemsBesideBadOnes(t *testing.T) {
	raw := `{"items":[
		{"kind":"fact","title":"t1","body":"b1"},
		{"kind":"knowledge","title":"t2","body":"b2"},
		{"kind":"fact","title":"t3","body":"b3","confidence":2}
	]}`
	res, err := ParseModelOutput(raw)
	if err != nil {
		t.Fatalf("不该失败：%v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Title != "t1" {
		t.Fatalf("应只保留 t1，实际 %+v", res.Items)
	}
	if res.Dropped != 2 {
		t.Fatalf("丢弃数 = %d，期望 2", res.Dropped)
	}
	// 原因按「次数降序 + 名称升序」：两条各一次 → 按名称升序。
	if len(res.Reasons) != 2 {
		t.Fatalf("原因分类数 = %d，期望 2：%v", len(res.Reasons), res.Reasons)
	}
}

// TestParseModelOutputCapsResponseSize 超过 MaxItemsPerResponse 的部分按丢弃计。
func TestParseModelOutputCapsResponseSize(t *testing.T) {
	items := make([]string, 0, MaxItemsPerResponse+5)
	for i := 0; i < MaxItemsPerResponse+5; i++ {
		items = append(items, `{"kind":"fact","title":"t","body":"b"}`)
	}
	raw := `{"items":[` + strings.Join(items, ",") + `]}`
	res, err := ParseModelOutput(raw)
	if err != nil {
		t.Fatalf("不该失败：%v", err)
	}
	if len(res.Items) != MaxItemsPerResponse {
		t.Fatalf("接受条数 = %d，期望上限 %d", len(res.Items), MaxItemsPerResponse)
	}
	if res.Dropped != 5 {
		t.Fatalf("丢弃数 = %d，期望 5", res.Dropped)
	}
}

// TestParseModelOutputDefaultsAndTrims 缺省 confidence、首尾空白都要处理。
func TestParseModelOutputDefaultsAndTrims(t *testing.T) {
	res, err := ParseModelOutput(`{"items":[{"kind":" fact ","title":"  t1  ","body":"  b1  "}]}`)
	if err != nil {
		t.Fatalf("不该失败：%v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("条数 = %d，期望 1：%v", len(res.Items), res.Reasons)
	}
	it := res.Items[0]
	if it.Kind != learn.KindFact || it.Title != "t1" || it.Body != "b1" {
		t.Fatalf("归一化不对：%+v", it)
	}
	if it.Confidence != DefaultConfidence {
		t.Fatalf("缺省 confidence = %v，期望 %v", it.Confidence, DefaultConfidence)
	}
}

// TestParseModelOutputBoundaryLengths 恰好等于上限要接受（边界不能差一）。
func TestParseModelOutputBoundaryLengths(t *testing.T) {
	raw := `{"items":[{"kind":"fact","title":"` + strings.Repeat("t", MaxTitleChars) +
		`","body":"` + strings.Repeat("b", MaxBodyChars) + `","confidence":0}]}`
	res, err := ParseModelOutput(raw)
	if err != nil {
		t.Fatalf("不该失败：%v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("恰好等于上限应接受，实际丢弃 %d 条（%v）", res.Dropped, res.Reasons)
	}
	if res.Items[0].Confidence != 0 {
		t.Fatalf("confidence=0 是合法值（模型很不确定），不该被当成缺省：%v", res.Items[0].Confidence)
	}
}

// TestSettingsActiveMatchesLibraryCheck Active 的三个条件与 0042 的 CHECK 同构。
func TestSettingsActiveMatchesLibraryCheck(t *testing.T) {
	ok := Settings{Enabled: true, HasPrompt: true, PromptChars: 10}
	if !ok.Active() {
		t.Fatal("三个条件都满足时必须 Active")
	}
	cases := map[string]Settings{
		"关闭":       {Enabled: false, HasPrompt: true, PromptChars: 10},
		"没有提示词":    {Enabled: true, HasPrompt: false, PromptChars: 0},
		"提示词长度为 0": {Enabled: true, HasPrompt: true, PromptChars: 0},
		"提示词超过上限":  {Enabled: true, HasPrompt: true, PromptChars: MaxPromptChars + 1},
	}
	for name, s := range cases {
		if s.Active() {
			t.Errorf("%s 时不该 Active", name)
		}
	}
	// 恰好等于上限是合法的（库层 CHECK 是 BETWEEN 0 AND 8000）。
	edge := Settings{Enabled: true, HasPrompt: true, PromptChars: MaxPromptChars}
	if !edge.Active() {
		t.Errorf("提示词恰好 %d 字符时应当 Active", MaxPromptChars)
	}
}

// TestDefaultsMatchMigrationDDL 默认值必须与 0042 的 DDL 逐字一致。
//
// 两侧分叉的症状是「配了库的节点行为正常、没配库的节点不一样」，
// 而后者恰恰是本地开发与 CI 的常态。
func TestDefaultsMatchMigrationDDL(t *testing.T) {
	d := Defaults(7)
	if d.BotID != 7 {
		t.Fatalf("BotID = %d", d.BotID)
	}
	if d.Enabled != DefaultEnabled {
		t.Fatalf("默认必须关闭（这个功能会产生模型费用），实际 %v", d.Enabled)
	}
	if d.MinChars != 20 || d.MaxPerTurn != 3 || d.CooldownSec != 300 {
		t.Fatalf("默认值与 DDL 不一致：min=%d max=%d cooldown=%d",
			d.MinChars, d.MaxPerTurn, d.CooldownSec)
	}
	if d.HasPrompt || d.PromptChars != 0 || d.Slot != nil {
		t.Fatalf("默认不该有提示词 / 槽位：%+v", d)
	}
	if d.Active() {
		t.Fatal("默认配置不该 Active")
	}
}

// testCipher 造一个消息密码器（固定 KEK，仅供测试）。
func testCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(strings.Repeat("5a", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return c
}

// TestSealPromptRejectsOversize 超长提示词在加密前就拒绝（别把 20KB 存进库）。
func TestSealPromptRejectsOversize(t *testing.T) {
	cipher := testCipher(t)
	long := strings.Repeat("x", MaxPromptChars+1)
	ct, sha, chars, err := SealPrompt(cipher, 7, long)
	if !errors.Is(err, ErrPromptTooLong) {
		t.Fatalf("应返回 ErrPromptTooLong，实际 %v", err)
	}
	if ct != nil || sha != nil {
		t.Fatal("被拒绝时不该产出密文 / 摘要")
	}
	// 字符数要带回来：接口回显与日志都要说「你给了多少字」。
	if chars != MaxPromptChars+1 {
		t.Fatalf("返回字符数 = %d，期望 %d", chars, MaxPromptChars+1)
	}

	// 没有密码器 → ErrCipherMissing（不是 panic、也不是「静默不加密」）。
	if _, _, _, err := SealPrompt(nil, 1, "x"); !errors.Is(err, ErrCipherMissing) {
		t.Fatalf("没有密码器时应返回 ErrCipherMissing，实际 %v", err)
	}
}

// TestSealPromptIsNonDeterministicAndBound bot 之间不能互相解密（AAD 绑定）。
func TestSealPromptIsNonDeterministicAndBound(t *testing.T) {
	cipher := testCipher(t)
	ct1, sha1, chars, err := SealPrompt(cipher, 7, "p-u-t")
	if err != nil {
		t.Fatalf("SealPrompt: %v", err)
	}
	ct2, sha2, _, err := SealPrompt(cipher, 7, "p-u-t")
	if err != nil {
		t.Fatalf("SealPrompt: %v", err)
	}
	if chars != len("p-u-t") {
		t.Fatalf("字符数 = %d", chars)
	}
	// 同一段明文两次加密：密文必须不同（随机 nonce），摘要必须相同（可比「改没改」）。
	if string(ct1) == string(ct2) {
		t.Fatal("两次加密的密文相同：nonce 没有随机化")
	}
	if string(sha1) != string(sha2) {
		t.Fatal("同一段明文的摘要不相同：无法判断「提示词改没改」")
	}
	if len(sha1) != 32 {
		t.Fatalf("摘要长度 = %d，期望 32（库层 octet_length=32 的 CHECK）", len(sha1))
	}
	// 用另一个 bot 的 AAD 打不开。
	if _, err := cipher.Open(ct1, crypto.ExtractAAD(8, "prompt")); err == nil {
		t.Fatal("别的 bot 的 AAD 也能解开：AAD 没有绑定 bot_id")
	}
	// 用自己的 AAD 能打开。
	plain, err := cipher.Open(ct1, crypto.ExtractAAD(7, "prompt"))
	if err != nil {
		t.Fatalf("自己的 AAD 打不开：%v", err)
	}
	if string(plain) != "p-u-t" {
		t.Fatalf("明文与写入值不同：得到 %s，期望 %s（明文不入日志）",
			promptFingerprint(string(plain)), promptFingerprint("p-u-t"))
	}
	// 同 bot 换个 field 也不行（防止「把提示词当正文用」）。
	if _, err := cipher.Open(ct1, crypto.ExtractAAD(7, "body")); err == nil {
		t.Fatal("换了 field 也能解开：AAD 没有绑定字段名")
	}
}
