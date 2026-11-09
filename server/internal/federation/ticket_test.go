package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func newTestKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	return pub, priv
}

func sampleTicket(now time.Time) SwitchTicket {
	return SwitchTicket{
		V:     SwitchTicketVersion,
		JTI:   "0123456789abcdef0123456789abcdef",
		Acc:   "8796093022233", // n1 上的账号：跨节点 id，正是 32 位守卫会判死的那个数量级
		From:  "n0",
		To:    "n1",
		Realm: "main",
		Exp:   now.Add(SwitchTicketTTL).Unix(),
	}
}

func TestSwitchTicketRoundTrip(t *testing.T) {
	pub, priv := newTestKey(t)
	in := sampleTicket(time.Now())
	raw, err := in.Encode(priv)
	if err != nil {
		t.Fatalf("Encode 失败：%v", err)
	}

	// 票据会被塞进 URL query，必须整串 URL-safe：
	// 出现 + / = 时前端一旦忘了 encodeURIComponent，票就在半路被截断，
	// 而解码失败的表现是「切换永远 400 bad_ticket」。
	if strings.ContainsAny(raw, "+/=") {
		t.Fatalf("票据不是 URL-safe：%s", raw)
	}

	out, sig, err := DecodeSwitchTicket(raw)
	if err != nil {
		t.Fatalf("Decode 失败：%v", err)
	}
	if out != in {
		t.Fatalf("往返后字段变了：\n in=%+v\nout=%+v", in, out)
	}
	if !VerifySwitchTicket(out, sig, base64.StdEncoding.EncodeToString(pub)) {
		t.Fatal("用签发方公钥验签失败")
	}
}

func TestSwitchTicketTamperRejected(t *testing.T) {
	pub, priv := newTestKey(t)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	raw, err := sampleTicket(time.Now()).Encode(priv)
	if err != nil {
		t.Fatalf("Encode 失败：%v", err)
	}
	parts := strings.Split(raw, ".")

	// 逐个字段篡改：任何一个改了都必须验不过。
	// 这类用例的价值不在「签名实现有没有 bug」，而在于**规范化串漏了字段**——
	// 比如哪天有人给 SwitchTicket 加了字段却忘了写进 Canonical()，
	// 那么改那个字段就完全不影响验签，等于票据可以被改写。
	cases := map[string]SwitchTicket{}
	base, _, _ := DecodeSwitchTicket(raw)
	for name, mutate := range map[string]func(*SwitchTicket){
		"acc":   func(x *SwitchTicket) { x.Acc = "242" },
		"from":  func(x *SwitchTicket) { x.From = "n2" },
		"to":    func(x *SwitchTicket) { x.To = "n3" },
		"realm": func(x *SwitchTicket) { x.Realm = "other" },
		"jti":   func(x *SwitchTicket) { x.JTI = "ffffffffffffffffffffffffffffffff" },
		"exp":   func(x *SwitchTicket) { x.Exp += 3600 },
	} {
		tt := base
		mutate(&tt)
		cases[name] = tt
	}
	for name, tt := range cases {
		body := tt.Canonical()
		if body == base.Canonical() {
			t.Errorf("%s 改了但规范化串没变：Canonical() 漏了这个字段", name)
			continue
		}
		// 用原签名配新 body：必须失败。
		if VerifySwitchTicket(tt, parts[2], pubB64) {
			t.Errorf("%s 被篡改后仍然验签通过（Canonical 漏字段）", name)
		}
	}

	// 签名本身改一个字节也要验不过。
	sigBytes, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sigBytes[0] ^= 0xff
	if VerifySwitchTicket(base, base64.RawURLEncoding.EncodeToString(sigBytes), pubB64) {
		t.Fatal("篡改签名后仍然验签通过")
	}
	// 换一把公钥也要验不过（防止实现里回退成「随便什么公钥都行」）。
	otherPub, _ := newTestKey(t)
	if VerifySwitchTicket(base, parts[2], base64.StdEncoding.EncodeToString(otherPub)) {
		t.Fatal("用无关公钥验签通过")
	}
}

func TestSwitchTicketDecodeRejectsMalformed(t *testing.T) {
	_, priv := newTestKey(t)
	good, err := sampleTicket(time.Now()).Encode(priv)
	if err != nil {
		t.Fatalf("Encode 失败：%v", err)
	}
	if _, _, err := DecodeSwitchTicket(good); err != nil {
		t.Fatalf("正常票据被判非法：%v", err)
	}
	bad := []string{
		"",
		"v1",
		"v1..",
		"v2." + strings.Split(good, ".")[1] + "." + strings.Split(good, ".")[2],
		"v1.not-base64!.x",
		"v1." + strings.Split(good, ".")[1],
	}
	for _, s := range bad {
		if _, _, err := DecodeSwitchTicket(s); err == nil {
			t.Errorf("畸形票据 %q 被接受了", s)
		}
	}

	// 多出来的字段必须拒：否则「加个字段试试会不会被忽略」永远没有答案。
	extra := SwitchTicket{V: 1, JTI: "0123456789abcdef0123456789abcdef", Acc: "1",
		From: "n0", To: "n1", Realm: "main", Exp: time.Now().Add(time.Minute).Unix()}
	if err := extra.Validate(); err != nil {
		t.Fatalf("基准票据被判非法：%v", err)
	}
	raw := "v1." + base64.RawURLEncoding.EncodeToString(
		[]byte(`{"v":1,"jti":"0123456789abcdef0123456789abcdef","acc":"1","from":"n0","to":"n1","realm":"main","exp":9999999999,"evil":1}`),
	) + ".AAAA"
	if _, _, err := DecodeSwitchTicket(raw); err == nil {
		t.Fatal("带未知字段的票据被接受了")
	}
}

func TestSwitchTicketValidate(t *testing.T) {
	base := sampleTicket(time.Now())
	mutate := map[string]func(*SwitchTicket){
		"版本 0":    func(x *SwitchTicket) { x.V = 0 },
		"jti 太短":  func(x *SwitchTicket) { x.JTI = "abc" },
		"acc 为 0":  func(x *SwitchTicket) { x.Acc = "0" },
		"acc 非数字": func(x *SwitchTicket) { x.Acc = "12a" },
		"from 非法": func(x *SwitchTicket) { x.From = "node0" },
		"to 空":    func(x *SwitchTicket) { x.To = "" },
		"realm 空": func(x *SwitchTicket) { x.Realm = "" },
		"exp 为 0": func(x *SwitchTicket) { x.Exp = 0 },
		"jti 含换行": func(x *SwitchTicket) { x.JTI = "0123456789abcde\n0123456789abcdef" },
		"realm 含换行": func(x *SwitchTicket) { x.Realm = "main\nother" },
	}
	for name, f := range mutate {
		tt := base
		f(&tt)
		if err := tt.Validate(); err == nil {
			t.Errorf("%s：应当判非法，却通过了", name)
		}
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("合法票据被判非法：%v", err)
	}
}

func TestSwitchTicketFresh(t *testing.T) {
	now := time.Now()
	fresh := sampleTicket(now)
	if !SwitchTicketFresh(fresh, now) {
		t.Fatal("刚签发的票被判过期")
	}
	// 恰好在边界上过期：往后 1 秒就死。
	if SwitchTicketFresh(fresh, now.Add(SwitchTicketTTL+time.Second)) {
		t.Fatal("过期后被判有效")
	}
	// 签发方时钟快了：exp 远超 now+TTL+grace 时判死（防「签了 30 天有效期的票」）。
	far := fresh
	far.Exp = now.Add(30 * 24 * time.Hour).Unix()
	if SwitchTicketFresh(far, now) {
		t.Fatal("远超 TTL 的票据被判有效（签发方时钟或实现有 bug）")
	}
	// 时钟慢一点（exp 略超 TTL 但在 grace 内）应当仍然可用。
	grace := fresh
	grace.Exp = now.Add(SwitchTicketTTL + SwitchTicketTTLGrace/2).Unix()
	if !SwitchTicketFresh(grace, now) {
		t.Fatal("grace 窗口内的票据被判过期（树莓派无 RTC，断电后时间会偏）")
	}
}

func TestSwitchTicketAllowsNodeZero(t *testing.T) {
	// 🔴 n0 是合法节点号。这条用例存在的原因是：本项目已经五次把 0 当哨兵。
	_, priv := newTestKey(t)
	tk := SwitchTicket{V: 1, JTI: "0123456789abcdef0123456789abcdef", Acc: "242",
		From: "n0", To: "n1", Realm: "main", Exp: time.Now().Add(time.Minute).Unix()}
	if err := tk.Validate(); err != nil {
		t.Fatalf("from=n0 被判非法：%v", err)
	}
	if _, err := tk.Encode(priv); err != nil {
		t.Fatalf("from=n0 的票签不出来：%v", err)
	}
	tk.From, tk.To = "n1", "n0"
	if err := tk.Validate(); err != nil {
		t.Fatalf("to=n0 被判非法：%v", err)
	}
}
