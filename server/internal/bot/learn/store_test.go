package learn

// 存储层的**纯内存**断言（不连 PostgreSQL）：
//   · AAD 绑定（换 bot / 换 item / 换字段都必须解不开）；
//   · 加密落库（密文里不含明文正文 —— 「加密写成明文」的硬证据）；
//   · 去重（撞 23505 → 查回既有 id、deduped=true、不再写第二行）；
//   · 入参校验（超 4000 字符 / scope 与 owner 不一致）。
//
// 真库的那一半在 store_pg_test.go（未设 DANGEROUS_TEST_DATABASE_URL 时 skip）。

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// ── 测试替身：只实现本包真正用到的两条路径（QueryRow / Exec）──────────

type fakeRow struct {
	scan func(dest ...any) error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.scan == nil {
		return pgx.ErrNoRows
	}
	return r.scan(dest...)
}

type fakeDB struct {
	// insertErr 是 Exec 的返回（用 &pgconn.PgError{Code:"23505"} 模拟重复）。
	insertErr error
	// nextID 是 allocateID 分配到的 id。
	nextID int64
	// existingID / lookupErr 是「撞唯一键之后查回既有 id」这一步的结果。
	existingID int64
	lookupErr  error

	execs     int
	queries   int
	lastSQL   string
	lastArgs  []any
	insertSQL string
}

func (d *fakeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.execs++
	d.insertSQL = sql
	d.lastArgs = args
	if d.insertErr != nil {
		return pgconn.CommandTag{}, d.insertErr
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *fakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries++
	return nil, errors.New("fake DB: Query 未实现（本组用例只走 QueryRow / Exec）")
}

func (d *fakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.lastSQL = sql
	switch {
	case strings.Contains(sql, "nextval"):
		return fakeRow{scan: func(dest ...any) error {
			p, ok := dest[0].(*int64)
			if !ok {
				return errors.New("fake DB: nextval 的目标不是 *int64")
			}
			*p = d.nextID
			return nil
		}}
	case strings.Contains(sql, "SELECT id FROM bot_learning_items"):
		if d.lookupErr != nil {
			return fakeRow{scan: func(dest ...any) error { return d.lookupErr }}
		}
		return fakeRow{scan: func(dest ...any) error {
			p, ok := dest[0].(*int64)
			if !ok {
				return errors.New("fake DB: 去重查询的目标不是 *int64")
			}
			*p = d.existingID
			return nil
		}}
	}
	return fakeRow{scan: func(dest ...any) error {
		return errors.New("fake DB: 未预期的查询：" + sql)
	}}
}

func testCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(strings.Repeat("c3", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return c
}

// ── AAD 绑定 ──────────────────────────────────────────────────

// TestSealOpenBindsBotItemAndField 换 bot / 换 item / 换字段都必须认证失败。
//
// 为什么值得单独一条：AAD 写错（比如只绑 item_id 不绑 bot_id）**不会**让任何
// 正常路径失败 —— 加密能过、解密能过，只有在「密文被搬到别的行」时才暴露，
// 而那种暴露是静默的：解出来的是一段完全合法的明文，只是属于别人。
func TestSealOpenBindsBotItemAndField(t *testing.T) {
	st := NewStore(nil, testCipher(t), 0)
	const body = "退款政策：七天内可申请。"

	ct, err := st.sealField(7, 42, "body", body)
	if err != nil {
		t.Fatalf("sealField: %v", err)
	}
	// 同参数解得开。
	plain, err := st.openField(7, 42, "body", ct)
	if err != nil || plain != body {
		t.Fatalf("同参数解密失败：plain=%q err=%v", plain, err)
	}

	// ① 换 bot。
	if _, err := st.openField(8, 42, "body", ct); !errors.Is(err, crypto.ErrMessageAuth) {
		t.Errorf("换 bot_id 解密应认证失败，得到 %v", err)
	}
	// ② 换 item（条目被归档后重建会拿到新 id）。
	if _, err := st.openField(7, 43, "body", ct); !errors.Is(err, crypto.ErrMessageAuth) {
		t.Errorf("换 item_id 解密应认证失败，得到 %v", err)
	}
	// ③ 换字段（标题与正文两列互换）。
	if _, err := st.openField(7, 42, "title", ct); !errors.Is(err, crypto.ErrMessageAuth) {
		t.Errorf("换 field 解密应认证失败，得到 %v", err)
	}
}

// TestSealFieldEmptyStaysNull 空标题落 NULL（不是「加密空串」）。
func TestSealFieldEmptyStaysNull(t *testing.T) {
	st := NewStore(nil, testCipher(t), 0)
	ct, err := st.sealField(1, 2, "title", "")
	if err != nil {
		t.Fatalf("sealField: %v", err)
	}
	if ct != nil {
		t.Fatalf("空标题的密文 = %d 字节，期望 nil（落 NULL）", len(ct))
	}
}

// ── 加密落库 ──────────────────────────────────────────────────

// TestCreateStoresCiphertextNotPlaintext 是「加密写成明文」的硬证据：
// 落库的 body_cipher 字节里**不含**正文原文（用 bytes.Contains 直接查）。
//
// 🔴 为什么不能只断言「能解密回原文」：把明文直接塞进 BYTEA 列，
// 只要解密函数被 mock 过、或读路径根本没用密文，往返断言照样绿。
// 只有「明文不出现在密文里」这一件事，是加密真的发生过的证据。
func TestCreateStoresCiphertextNotPlaintext(t *testing.T) {
	db := &fakeDB{nextID: 1<<43 | 9}
	st := NewStore(db, testCipher(t), 0)
	const body = "退款政策：下单后七天内可申请退款，需要提供订单号。"

	id, deduped, err := st.Create(context.Background(), Item{
		BotID: 7, Scope: ScopeBot, Kind: KindKnowledge, Title: "退款政策",
		Body: body, Source: SourceAdmin, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if deduped {
		t.Fatal("首次写入不该是 deduped")
	}
	if id != db.nextID {
		t.Fatalf("返回 id = %d，期望分配到的 %d（是否漏了 (node<<43)|nextval 合成）", id, db.nextID)
	}

	// args 顺序：id, bot_id, scope, owner, kind, title_cipher, body_cipher, sha, ...
	if len(db.lastArgs) < 8 {
		t.Fatalf("INSERT 参数只有 %d 个：%+v", len(db.lastArgs), db.lastArgs)
	}
	bodyCipher, ok := db.lastArgs[6].([]byte)
	if !ok {
		t.Fatalf("第 7 个参数不是 body_cipher 密文：%T", db.lastArgs[6])
	}
	if bytes.Contains(bodyCipher, []byte(body)) {
		t.Fatal("🔴 body_cipher 里出现了明文正文 —— 加密没有真的发生")
	}
	if len(bodyCipher) <= len(body) {
		t.Fatalf("密文长度 %d 不大于明文 %d：疑似直接存了明文", len(bodyCipher), len(body))
	}
	// 密文必须能用 AAD(bot, id, body) 解回原文。
	plain, err := st.openField(7, id, "body", bodyCipher)
	if err != nil || plain != body {
		t.Fatalf("落库密文解不回原文：plain=%q err=%v", plain, err)
	}
	// 标题同理。
	titleCipher, ok := db.lastArgs[5].([]byte)
	if !ok || len(titleCipher) == 0 {
		t.Fatalf("title_cipher 不是密文：%T", db.lastArgs[5])
	}
	if bytes.Contains(titleCipher, []byte("退款政策")) {
		t.Fatal("🔴 title_cipher 里出现了明文标题")
	}
}

// ── 去重 ──────────────────────────────────────────────────────

// TestCreateDuplicateReturnsExistingID 撞唯一索引不是错误：
// 查回既有 id、deduped=true、**不再写第二行**。
//
// 「不再写第二行」用 execs==1 断言：撞键之后再补一条 INSERT 会把
// 23505 变成 500，而批量导入里重复是常态（同一份 FAQ 换个标题再喂一遍）。
func TestCreateDuplicateReturnsExistingID(t *testing.T) {
	db := &fakeDB{
		nextID:     1<<43 | 10,
		existingID: 1<<43 | 3,
		insertErr:  &pgconn.PgError{Code: "23505", ConstraintName: "bot_learning_bot_uniq"},
	}
	st := NewStore(db, testCipher(t), 0)

	id, deduped, err := st.Create(context.Background(), Item{
		BotID: 7, Scope: ScopeBot, Kind: KindKnowledge,
		Body: "同一条知识", Source: SourceCLI, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("重复写入不该报错：%v", err)
	}
	if !deduped {
		t.Fatal("同 body 第二次 Create 应返回 deduped=true")
	}
	if id != db.existingID {
		t.Fatalf("返回 id = %d，期望既有行的 %d", id, db.existingID)
	}
	if db.execs != 1 {
		t.Fatalf("Exec 次数 = %d，期望 1（撞键后不得再插一行）", db.execs)
	}
}

// TestCreateUserScopePassesOwner 记忆的归属人必须真的写进库里：
// 少了它，「A 的事实」与「B 的事实」正文相同时会互相顶掉去重键。
func TestCreateUserScopePassesOwner(t *testing.T) {
	db := &fakeDB{nextID: 1<<43 | 11, existingID: 0}
	st := NewStore(db, testCipher(t), 0)
	owner := int64(1001)

	_, _, err := st.Create(context.Background(), Item{
		BotID: 7, Scope: ScopeUser, OwnerUserID: &owner, Kind: KindFact,
		Body: "他养了一只叫豆豆的猫", Source: SourceChat, Confidence: 0.6,
	})
	if err != nil {
		t.Fatalf("Create(user): %v", err)
	}
	if !strings.Contains(db.insertSQL, "INSERT INTO bot_learning_items") {
		t.Fatalf("INSERT 语句形态变了：%s", db.insertSQL)
	}
	// 第二参数是 bot_id，第三是 scope，第四是 owner。
	if scope, _ := db.lastArgs[2].(string); scope != "user" {
		t.Fatalf("scope 参数 = %v，期望 user", db.lastArgs[2])
	}
	gotOwner, ok := db.lastArgs[3].(*int64)
	if !ok || gotOwner == nil || *gotOwner != owner {
		t.Fatalf("owner 参数 = %v，期望 %d", db.lastArgs[3], owner)
	}
}

// TestCreateLookupFailureAfterUniqueViolationIsError 撞键却查不回那一行
// （并发写方刚把它归档）→ 必须是错误，不能谎报 deduped。
func TestCreateLookupFailureAfterUniqueViolationIsError(t *testing.T) {
	db := &fakeDB{
		nextID:    1<<43 | 12,
		lookupErr: pgx.ErrNoRows,
		insertErr: &pgconn.PgError{Code: "23505"},
	}
	st := NewStore(db, testCipher(t), 0)
	if _, _, err := st.Create(context.Background(), Item{
		BotID: 7, Scope: ScopeBot, Kind: KindKnowledge,
		Body: "x", Source: SourceCLI, Confidence: 1,
	}); err == nil {
		t.Fatal("撞键后查不回既有行时应报错")
	}
}

// TestCreateNonUniqueErrorPropagates 非 23505 的错误原样上抛（连接断了不是重复）。
func TestCreateNonUniqueErrorPropagates(t *testing.T) {
	db := &fakeDB{nextID: 1<<43 | 13, insertErr: errors.New("connection reset by peer")}
	st := NewStore(db, testCipher(t), 0)
	if _, _, err := st.Create(context.Background(), Item{
		BotID: 7, Scope: ScopeBot, Kind: KindKnowledge,
		Body: "x", Source: SourceCLI, Confidence: 1,
	}); err == nil {
		t.Fatal("非 23505 的写库错误必须上抛")
	}
}

// ── 入参校验 ──────────────────────────────────────────────────

func TestCreateValidation(t *testing.T) {
	owner := int64(1)
	cases := []struct {
		name string
		item Item
		want error
	}{
		{"scope 非法", Item{Scope: "world", Kind: KindKnowledge, Body: "x", Source: SourceCLI}, ErrScopeInvalid},
		{"kind 非法", Item{Scope: ScopeBot, Kind: "rumor", Body: "x", Source: SourceCLI}, ErrKindInvalid},
		{"source 非法", Item{Scope: ScopeBot, Kind: KindKnowledge, Body: "x", Source: "telepathy"}, ErrSourceInvalid},
		{"记忆缺 owner", Item{Scope: ScopeUser, Kind: KindFact, Body: "x", Source: SourceCLI}, ErrOwnerRequired},
		{"知识带 owner", Item{Scope: ScopeBot, OwnerUserID: &owner, Kind: KindKnowledge, Body: "x", Source: SourceCLI}, ErrOwnerForbidden},
		{"正文为空", Item{Scope: ScopeBot, Kind: KindKnowledge, Body: "", Source: SourceCLI}, ErrBodyChars},
		{"正文超 4000", Item{Scope: ScopeBot, Kind: KindKnowledge, Body: strings.Repeat("字", MaxBodyChars+1), Source: SourceCLI}, ErrBodyChars},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := NewStore(&fakeDB{}, testCipher(t), 0).Create(context.Background(), c.item)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v，期望 %v", err, c.want)
			}
		})
	}
	// 边界：正好 4000 字符可以通过校验（库层 CHECK 是 <=4000，两侧同值）。
	if _, err := normalizeForCreate(Item{
		Scope: ScopeBot, Kind: KindKnowledge, Body: strings.Repeat("字", MaxBodyChars),
		Source: SourceCLI,
	}); err != nil {
		t.Fatalf("4000 字符应通过校验，得到 %v", err)
	}
}

// TestNodeIDZeroIsValid n0 是合法节点号：id 的小高位为 0，绝不能当「未初始化」。
func TestNodeIDZeroIsValid(t *testing.T) {
	db := &fakeDB{nextID: 17}
	st := NewStore(db, testCipher(t), 0)
	if st.NodeID() != 0 {
		t.Fatalf("NodeID() = %d，期望 0", st.NodeID())
	}
	id, _, err := st.Create(context.Background(), Item{
		BotID: 1, Scope: ScopeBot, Kind: KindKnowledge, Body: "x", Source: SourceCLI,
	})
	if err != nil {
		t.Fatalf("n0 上 Create 失败：%v", err)
	}
	if id != 17 {
		t.Fatalf("n0 的 id = %d，期望 17（0<<43|17）", id)
	}
	// home_node 必须写 0，不是「NULL / 未设置」。
	gotNode, ok := db.lastArgs[12].(int16)
	if !ok || gotNode != 0 {
		t.Fatalf("home_node 参数 = %v，期望 int16(0)", db.lastArgs[12])
	}
}

// ── 归档即不可读（v0.51.1 修 BUG：Get 曾漏 state 过滤）─────────────

// getDB 只服务 Get：记录 SQL 与参数，并模拟「查不到」（0 行 → pgx.ErrNoRows）。
//
// 为什么不模拟「查到一行」：那需要按 metaColumns 的顺序填 metaScan 的十几个
// 目标，而本用例要证明的是**相反**的事（归档后一行都不该返回）。
type getDB struct {
	fakeDB
	sql  string
	args []any
}

func (d *getDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.sql = sql
	d.args = args
	return fakeRow{} // scan == nil → pgx.ErrNoRows
}

// TestGetFiltersOutArchived 钉住「归档后 Get 必须 404」这条契约。
//
// 背景（v0.51.0 的真 bug，QA 在真库上打出来的）：Get 的 WHERE 只有
// `id = $1 AND bot_id = $2`，没有 state 过滤，于是 DELETE（软删）之后
// `GET .../learning/{id}` 照样 200 并把解密后的全文吐出来 —— 管理端与 CLI 的
// 「删除」形同虚设，而 scope=user 的记忆里可能是住址 / 病史原话。
//
// 两层断言各管一半：
//  1. 行为层：查不到 → ErrNotFound（HTTP 层据此回 404，不再吐正文）；
//  2. SQL 层：WHERE 里必须出现 state = 'active'。fake DB 不执行 SQL，
//     所以「过滤真的生效」只能靠这一条文本判据在单元层表达；
//     真库上「归档 → Get 404」的端到端证据在 store_pg_test.go 第 5 步。
func TestGetFiltersOutArchived(t *testing.T) {
	db := &getDB{}
	st := NewStore(db, testCipher(t), 0)
	const itemID int64 = 1<<43 | 5

	_, err := st.Get(context.Background(), 7, itemID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("查不到时应 ErrNotFound，得到 %v", err)
	}
	if !strings.Contains(db.sql, "state = 'active'") {
		t.Fatalf("🔴 Get 的 SQL 没有 state 过滤 —— 归档条目仍会被读出来（软删失效）\nSQL: %s", db.sql)
	}
	if !strings.Contains(db.sql, "bot_id = $2") {
		t.Fatalf("🔴 Get 的 SQL 没有 bot_id 条件（换个 id 就能读别人的条目）\nSQL: %s", db.sql)
	}
	// 参数顺序必须是 (id, bot_id)：反了就是「按 bot 号查条目 id」。
	if len(db.args) != 2 {
		t.Fatalf("Get 参数个数 = %d，期望 2：%+v", len(db.args), db.args)
	}
	if got, _ := db.args[0].(int64); got != itemID {
		t.Fatalf("Get 第一个参数 = %v，期望 id=%d", db.args[0], itemID)
	}
	if got, _ := db.args[1].(int64); got != 7 {
		t.Fatalf("Get 第二个参数 = %v，期望 bot_id=7", db.args[1])
	}
}
