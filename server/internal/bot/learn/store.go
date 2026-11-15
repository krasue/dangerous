package learn

// 学习条目的存储层。
//
// 三件事在这里落地，每一件都有「写错也不报错」的失败模式，所以逐条写清楚：
//
//  1. **ID 必须是全局 ID**（node_id<<43|seq）。写错的表现是「单节点一切正常，
//     到第二个节点上第一批条目就撞主键」，而 n0 的节点号是 0，本机永远复现不了。
//  2. **必须先分配 id 再加密**：AAD 里含 item_id，没有 id 就没法加密。
//     所以「分配 → 加密 → 写入」是硬顺序，不能写成一条 INSERT ... RETURNING。
//  3. **去重靠部分唯一索引**：撞 23505 不是错误，是「这条已经在库里了」，
//     要查回既有 id 返回 deduped=true。反过来把 23505 当错误抛出去，
//     表现就是「同一条知识喂第二遍报 500」，而管理员会觉得是系统坏了。

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/warnonce"
)

// DB 是本包所需的最小连接池契约（*pgxpool.Pool 满足）。
//
// 只要求 Exec / Query / QueryRow：学习条目的写路径不需要事务
// （一条 insert、一条 update 都是单语句原子操作），多套一层 Begin
// 只会让单测的假实现多一个必须返回 pgx.Tx 的方法。
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Reader 是 bot.Service 侧检索所需的最小契约（*Store 满足）。
//
// 为什么单独抽一个接口、而不是把 *Store 塞进 ServiceDeps：
// 与 PersonaReader 同理 —— 单测注入一个内存假实现就能验「注入顺序 / 无角色卡
// 时的路径 / 检索失败降级」，不必构造真库或 pgx.Rows 假实现。
// nil = 未接线，等价于「这个节点没有学习条目」（v0.50.3 行为）。
type Reader interface {
	PickCandidates(ctx context.Context, botID int64, scope Scope, ownerUserID *int64, limit int) ([]Item, error)
}

// Writer 是写入契约（*Store 满足）。
//
// v0.52.0 抽出来的原因：抽取管线要**沉淀**条目（写），而回话路径只要检索（读）。
// 把写权限单列，能让人一眼看出「谁有权限往记忆里写东西」——
// 目前只有管理端接口与抽取管线两处。
type Writer interface {
	Create(ctx context.Context, it Item) (int64, bool, error)
}

// ReaderWriter 是读 + 写的合并契约，供「既检索又沉淀」的装配点使用
// （v0.52.0 的提取管线：读候选是为了去重语义一致，写是为了落库 ——
// 两者都是同一个 *Store，不能各造一份）。
type ReaderWriter interface {
	Reader
	Writer
}

// 本包的错误分类。HTTP 层按它们映射状态码，绝不把 err.Error() 回给客户端
// （错误串里可能带 SQL 片段或 body 摘要）。
var (
	// ErrUnavailable 表示没有数据库（无 DB 运行模式）。
	ErrUnavailable = errors.New("learning store unavailable")
	// ErrCipherMissing 表示没有消息密码器（未配消息 KEK）。
	ErrCipherMissing = errors.New("learning cipher missing")
	// ErrNotFound 表示条目不存在 / 不属于这个 bot / **已被归档**。
	//
	// 「已被归档」也算不存在，是本层对外的统一口径：Get / List / PickCandidates /
	// Archive 四处都按它执行。v0.51.0 的 Get 漏了 state 过滤（归档后仍能读到全文），
	// v0.51.1 修回 —— 谁的 SQL 少了这个条件，就是谁的 bug。
	ErrNotFound = errors.New("learning item not found")
	// ErrBodyChars 表示正文字符数越界（1..4000，与 0041 的 CHECK 同值）。
	ErrBodyChars = errors.New("learning body chars out of range")
	// ErrScopeInvalid 表示 scope 不是 bot / user。
	ErrScopeInvalid = errors.New("learning scope invalid")
	// ErrKindInvalid 表示 kind 不在四个枚举里。
	ErrKindInvalid = errors.New("learning kind invalid")
	// ErrSourceInvalid 表示 source 不在四个枚举里。
	ErrSourceInvalid = errors.New("learning source invalid")
	// ErrOwnerRequired 表示 scope=user 但没给 owner_user_id。
	ErrOwnerRequired = errors.New("learning owner required for user scope")
	// ErrOwnerForbidden 表示 scope=bot 却给了 owner_user_id。
	ErrOwnerForbidden = errors.New("learning owner forbidden for bot scope")
)

// Store 是学习条目的数据层。零值不可用；用 NewStore 构造。
type Store struct {
	db     DB
	cipher *crypto.MessageCipher
	// nodeID 是本机节点号，写入 home_node 并参与全局 ID 合成。
	// 🔴 0 是合法节点号（n0），绝不能当「未初始化」哨兵。
	nodeID int16
	// pickWarn 是「这条条目解不开」的告警去重表（v0.56.0）。
	//
	// 为什么需要去重：PickCandidates 是**每次回话**都会跑的读路径，一条解不开的
	// 条目会被反复扫到。不去重就是把「一条坏数据」变成「每小时几千行日志」，
	// 而真正的新问题会被埋掉（v0.55.0 之前那条 1307 行的形状就是这件事）。
	//
	// 为什么在 Store 上：它是进程级的（装配期构造一次），表因此跨请求存活。
	// nil 时 warnOnce 的 nil 安全语义是「照说」—— 装配漏了要吵，不要静默。
	pickWarn *warnonce.Table
}

// NewStore 构造学习条目数据层。db 可为 nil（无 DB 模式，所有方法安全降级）。
// nodeID 是 0..1023 的节点号；0 就是 n0，合法。
func NewStore(db DB, cipher *crypto.MessageCipher, nodeID int16) *Store {
	return &Store{
		db:       db,
		cipher:   cipher,
		nodeID:   nodeID,
		pickWarn: warnonce.New(warnonce.DefaultCapacity),
	}
}

// NodeID 返回构造时注入的节点号（供装配期日志核对，不做业务判断）。
func (s *Store) NodeID() int16 {
	if s == nil {
		return 0
	}
	return s.nodeID
}

func (s *Store) available() bool { return s != nil && s.db != nil }

// ── 加解密（全部走 crypto.MessageCipher + LearnAAD 命名空间）──

// sealField 加密一个可空字段；空串返回 nil（落 NULL，不写一段空明文的密文）。
//
// 🔴 空串为什么必须落 NULL 而不是「加密空串」：
// 加密空串会产生 1+12+16=29 字节的合法密文，看起来「这一列有值」，
// 于是「有没有标题」这件事就再也分不清了 —— 管理端会显示一个空标题行，
// 注入路径也会以为有标题可拼。
func (s *Store) sealField(botID, itemID int64, field, plain string) ([]byte, error) {
	if plain == "" {
		return nil, nil
	}
	if s.cipher == nil {
		return nil, ErrCipherMissing
	}
	return s.cipher.Seal([]byte(plain), crypto.LearnAAD(botID, itemID, field))
}

// openField 解密一个可空字段；空密文返回空串。
//
// AAD 与 Seal 时完全一致（learn:<bot_id>:<item_id>:<field>）：
// 换 bot、换 item、换字段都会认证失败，这正是 AAD 存在的意义。
func (s *Store) openField(botID, itemID int64, field string, ct []byte) (string, error) {
	if len(ct) == 0 {
		return "", nil
	}
	if s.cipher == nil {
		return "", ErrCipherMissing
	}
	plain, err := s.cipher.Open(ct, crypto.LearnAAD(botID, itemID, field))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// BodySHA256 返回正文字节摘要（32 字节），与 0041 的 bot_learning_bot_uniq /
// bot_learning_user_uniq 用的是同一份输入：**正文原文的 UTF-8 字节**。
//
// 🔴 不要改成对 title+body 求摘要：去重的语义是「同一段正文不重复存」，
// 标题参与摘要会让「同一条知识补了个标题」变成两条，而它们在 prompt 里
// 是逐字相同的两行 —— 预算被白白吃掉。
func BodySHA256(body string) []byte {
	sum := sha256.Sum256([]byte(body))
	out := make([]byte, len(sum))
	copy(out, sum[:])
	return out
}

// allocateID 按全局 ID 规则分配主键：id = (node_id << 43) | local_seq。
//
// 与 bot/store.go 的 allocatePersonaID 逐字同构（那里用 BIGSERIAL 的隐式序列，
// 这里用 0041 显式建的 bot_learning_items_id_seq —— 因为本表的 id 是裸 BIGINT）。
//
// 🔴 为什么不靠 DEFAULT：BIGINT 列没有 DEFAULT；就算加上，DEFAULT 也只给
// local_seq，不含节点高位。n0 上 `0<<43|seq == seq`，两种写法等价，
// 本机永远看不出来；到 n1 上第一批条目就会与 n0 的行同 id。
func (s *Store) allocateID(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx,
		`SELECT (($1::bigint) << 43) | nextval('bot_learning_items_id_seq')`,
		int64(s.nodeID),
	).Scan(&id)
	return id, err
}

// normalizeForCreate 做一遍入参校验与默认值填充，返回可落库的 Item。
//
// 校验全部在**写库之前**做：库层的 CHECK 是最后一道闸，
// 让 23514 冒到接口上变成 500 只会让人以为是服务端崩了（实际是入参不合规）。
func normalizeForCreate(it Item) (Item, error) {
	if !it.Scope.Valid() {
		return it, ErrScopeInvalid
	}
	if !it.Kind.Valid() {
		return it, ErrKindInvalid
	}
	if !it.Source.Valid() {
		return it, ErrSourceInvalid
	}
	switch it.Scope {
	case ScopeBot:
		if it.OwnerUserID != nil {
			return it, ErrOwnerForbidden
		}
	case ScopeUser:
		if it.OwnerUserID == nil || *it.OwnerUserID <= 0 {
			return it, ErrOwnerRequired
		}
	}
	chars := len([]rune(it.Body))
	if chars < 1 || chars > MaxBodyChars {
		return it, fmt.Errorf("%w: %d", ErrBodyChars, chars)
	}
	it.BodyChars = chars
	// confidence 钳到 [0,1]：越界的入参不该 500，也不该静默按 1.00 存 ——
	// 它是排序权重的一部分，写错只影响排序，不值得为此拒收一条内容。
	if it.Confidence < 0 {
		it.Confidence = 0
	}
	if it.Confidence > 1 {
		it.Confidence = 1
	}
	if it.State == "" {
		it.State = StateActive
	}
	return it, nil
}

// Create 写入一条学习条目，返回 (id, deduped, err)。
//
// 撞唯一索引（bot_learning_bot_uniq / bot_learning_user_uniq）**不是错误**：
// 说明同一 bot（或同一 bot 的同一人）的 active 条目里已有逐字相同的正文。
// 此时查回既有 id 并返回 deduped=true —— 批量导入 500 条里有 400 条重复是
// 常态（同一份 FAQ 换个标题再喂一遍），把它当失败会让「导入」这个功能不可用。
//
// 库层不变量：body 原文只以密文形态落库；body_sha256 是明文的摘要。
func (s *Store) Create(ctx context.Context, it Item) (int64, bool, error) {
	if !s.available() {
		return 0, false, ErrUnavailable
	}
	if s.cipher == nil {
		return 0, false, ErrCipherMissing
	}
	it, err := normalizeForCreate(it)
	if err != nil {
		return 0, false, err
	}

	// ① 先分配 id（AAD 里要用它，不能等 INSERT）。
	id, err := s.allocateID(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("allocate learning id: %w", err)
	}

	// ② 再加密（title 可空 → NULL）。
	bodyCipher, err := s.sealField(it.BotID, id, "body", it.Body)
	if err != nil {
		return 0, false, err
	}
	titleCipher, err := s.sealField(it.BotID, id, "title", it.Title)
	if err != nil {
		return 0, false, err
	}

	digest := BodySHA256(it.Body)
	// fed_seq 由**写路径**赋号（0041 的注释写着「编号由写路径负责」，0044 兑现它）。
	//
	// 🔴 为什么必须在这里显式写 nextval，而不是留给 DEFAULT：
	// 列的 DEFAULT 是 0，而增量导出的条件是 `fed_seq > 游标` —— 0 号行永远落在
	// 游标之后，一条都发不出去。persona 那边就是这个状态（fed_seq 恒为 0），
	// 代价是它只能每轮全量；知识库没有那个体量，必须真增量。
	_, err = s.db.Exec(ctx, `
		INSERT INTO bot_learning_items
			(id, bot_id, scope, owner_user_id, kind, title_cipher, body_cipher,
			 body_sha256, body_chars, source, confidence, state, home_node, fed_seq)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,
		        nextval('bot_learning_fed_seq'))`,
		id, it.BotID, string(it.Scope), it.OwnerUserID, string(it.Kind),
		titleCipher, bodyCipher, digest, it.BodyChars, string(it.Source),
		it.Confidence, string(it.State), s.nodeID,
	)
	if err == nil {
		return id, false, nil
	}

	// ③ 只有 23505 才是「重复」；其余错误原样上抛（连接断了不是重复）。
	if !isUniqueViolation(err) {
		return 0, false, fmt.Errorf("insert learning item: %w", err)
	}
	existing, lookupErr := s.findByDigest(ctx, it.BotID, it.Scope, it.OwnerUserID, digest)
	if lookupErr != nil {
		// 撞了唯一键却查不回那一行：说明并发写方刚把它归档了（部分索引瞬间让位）。
		// 这时**不能**返回 deduped，也不能重试插入（可能又撞）——
		// 返回明确错误，让调用方决定（导入接口会把它计入 failed，而不是静默吞掉）。
		return 0, false, fmt.Errorf("dedup lookup after 23505: %w", lookupErr)
	}
	return existing, true, nil
}

// isUniqueViolation 判断错误是不是 PG 的 23505（unique_violation）。
//
// 只认 SQLSTATE，不认文本：错误串里含表名 / 索引名 / 值片段，
// 拿字符串匹配既脆（本地化 / 版本差异）又会把值片段带进日志。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}

// findByDigest 在 active 条目里按 (bot, scope, owner, sha256) 找回既有行的 id。
//
// 🔴 必须带 state='active'：唯一索引是部分索引（WHERE state='active'），
// 归档行不占键。少了这个条件，一条已被归档的同正文条目会被当成
// 「你刚插进去的那条」，于是 archived 的行被当成 active 报给调用方。
func (s *Store) findByDigest(ctx context.Context, botID int64, scope Scope, owner *int64, digest []byte) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `
		SELECT id FROM bot_learning_items
		 WHERE bot_id = $1 AND scope = $2 AND state = 'active'
		   AND owner_user_id IS NOT DISTINCT FROM $3::bigint
		   AND body_sha256 = $4`,
		botID, string(scope), owner, digest,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// metaColumns 是**不含密文**的列清单（列表 / 统计用）。
// 标题是密文列，但列表要展示它，所以由 List 单独解密；正文一律不出列表。
const metaColumns = `id, bot_id, scope, owner_user_id, kind, title_cipher,
	body_sha256, body_chars, source, confidence, state,
	home_node, fed_seq, created_at, updated_at, last_used_at`

// metaScan 是 metaColumns 的扫描中转。
//
// 🔴 为什么要这一层：scope / kind / source / state 是具名 string 类型
// （Scope / Kind / Source / State）。pgx 对具名类型的支持依赖反射包装，
// 一旦驱动版本变化就会在**运行期**报「cannot scan text into *learn.Scope」——
// 而本机没有 PG，这类错误在单测里永远看不到。扫描到内置类型再显式转换，
// 成本是三行转换，换来的是不依赖驱动的反射能力。
type metaScan struct {
	id          int64
	botID       int64
	scope       string
	owner       *int64
	kind        string
	titleCipher []byte
	sha         []byte
	chars       int
	source      string
	confidence  float64
	state       string
	homeNode    int16
	fedSeq      int64
	createdAt   time.Time
	updatedAt   time.Time
	lastUsedAt  *time.Time
}

// targets 与 metaColumns 逐列对应。
func (m *metaScan) targets() []any {
	return []any{
		&m.id, &m.botID, &m.scope, &m.owner, &m.kind, &m.titleCipher,
		&m.sha, &m.chars, &m.source, &m.confidence, &m.state,
		&m.homeNode, &m.fedSeq, &m.createdAt, &m.updatedAt, &m.lastUsedAt,
	}
}

// item 把中转结构折成 Item（尚未解密，Title / Body 留空）。
func (m *metaScan) item() Item {
	return Item{
		ID: m.id, BotID: m.botID, Scope: Scope(m.scope), OwnerUserID: m.owner,
		Kind: Kind(m.kind), BodySHA256: m.sha, BodyChars: m.chars,
		Source: Source(m.source), Confidence: m.confidence, State: State(m.state),
		HomeNode: m.homeNode, FedSeq: m.fedSeq,
		CreatedAt: m.createdAt, UpdatedAt: m.updatedAt, LastUsedAt: m.lastUsedAt,
	}
}

// List 返回一页条目（**不含正文**）与总数。
//
// 为什么不返回正文：列表接口是最容易被顺手打进日志 / 被前端整页缓存的地方，
// 而条目正文可能是某个人的住址、病史、抱怨原话。管理端要看正文走详情接口
// （一次一条、有审计）。
func (s *Store) List(ctx context.Context, q ListQuery) ([]Item, int, error) {
	if !s.available() {
		return nil, 0, ErrUnavailable
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	where := make([]string, 0, 3)
	args := make([]any, 0, 4)
	args = append(args, q.BotID)
	where = append(where, "bot_id = $1")
	if q.Scope != "" {
		if !q.Scope.Valid() {
			return nil, 0, ErrScopeInvalid
		}
		args = append(args, string(q.Scope))
		where = append(where, fmt.Sprintf("scope = $%d", len(args)))
	}
	if q.OwnerUserID != nil {
		args = append(args, *q.OwnerUserID)
		where = append(where, fmt.Sprintf("owner_user_id = $%d", len(args)))
	}
	// 列表默认只看 active：归档是软删，管理端要看到它得显式要（本版不给入口），
	// 否则「列表里还有那条，可它根本不生效」会让人以为注入坏了。
	where = append(where, "state = 'active'")
	clause := strings.Join(where, " AND ")

	var total int64
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE `+clause, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count learning items: %w", err)
	}

	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(ctx, `
		SELECT `+metaColumns+` FROM bot_learning_items
		 WHERE `+clause+`
		 ORDER BY created_at DESC, id DESC
		 LIMIT $`+itoa(len(args)+1)+` OFFSET $`+itoa(len(args)+2), pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list learning items: %w", err)
	}
	defer rows.Close()

	out := make([]Item, 0, limit)
	for rows.Next() {
		var m metaScan
		if err := rows.Scan(m.targets()...); err != nil {
			return nil, 0, fmt.Errorf("scan learning item: %w", err)
		}
		it := m.item()
		// 标题解密失败不阻断列表：一条脏数据不该让整页打不开。
		// 解不开就留空串（管理端会显示「（无标题）」），错误交给日志层由调用方记。
		if title, derr := s.openField(it.BotID, it.ID, "title", m.titleCipher); derr == nil {
			it.Title = title
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate learning items: %w", err)
	}
	return out, int(total), nil
}

// Get 按 (bot_id, id) 取一条**未归档**的条目，返回解密后的正文与标题。
//
// 带 bot_id 是权限的一部分：条目 id 是全局唯一的，但「这个 bot 的条目」
// 这个关系必须由 SQL 断言，否则管理端换个路径 id 就能读到别的机器人的知识。
//
// 🔴 必须带 state = 'active'（v0.51.1 修 BUG：此前漏了，软删形同虚设）。
// 归档是**软删**，行的 body_cipher 仍在库 —— 少了这个条件，DELETE 之后
// `GET .../learning/{id}` 照样 200 并把解密后的全文吐出来，于是：
//
//	· 管理端 / CLI 的「删除」不成立（CLI 一边说「已软删、检索不到」，一边还能读全文）；
//	· scope=user 的记忆里可能有住址 / 病史原话，用户要求删掉后任何 admin token
//	  都能无限期读到，与「软删 = 内容下线」的产品语义冲突。
//
// 本包的错误契约（见 ErrNotFound 注释）本来就写着「已被归档」算不存在，
// List / PickCandidates / Archive 三处也都带了 state 过滤 —— 只有这里漏了，是 bug 不是设计。
//
// 为什么不在 SQL 里加一个「取归档也允许」的开关：v0.51.x 没有任何入口需要读归档条目
// （List 也不给管理员看归档），多一个布尔开关只会让下一个人再漏一次。
// 将来真要做「回收站」，请新增一个显式命名的 GetArchived / GetMeta，而不是放宽这里。
func (s *Store) Get(ctx context.Context, botID, id int64) (Item, error) {
	var it Item
	if !s.available() {
		return it, ErrUnavailable
	}
	var m metaScan
	var bodyCipher []byte
	targets := append(m.targets(), &bodyCipher)
	err := s.db.QueryRow(ctx, `
		SELECT `+metaColumns+`, body_cipher FROM bot_learning_items
		 WHERE id = $1 AND bot_id = $2 AND state = 'active'`,
		id, botID,
	).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, fmt.Errorf("get learning item: %w", err)
	}
	it = m.item()
	title, err := s.openField(it.BotID, it.ID, "title", m.titleCipher)
	if err != nil {
		return Item{}, fmt.Errorf("open learning title: %w", err)
	}
	body, err := s.openField(it.BotID, it.ID, "body", bodyCipher)
	if err != nil {
		return Item{}, fmt.Errorf("open learning body: %w", err)
	}
	it.Title = title
	it.Body = body
	return it, nil
}

// Archive 软删一条（state='archived'）。返回是否真的改到了行。
//
// 为什么软删而不是 DELETE：条目正文是密文，删行之后它与审计记录（只记 id）
// 就彻底对不上了；而「谁删了哪条」在事后追查里正是唯一线索。
// 归档同时把它从检索与去重键里摘出去（部分索引 / WHERE state='active'），
// 于是「删掉再喂同样一条」能正常写回去。
func (s *Store) Archive(ctx context.Context, botID, id int64) (bool, error) {
	if !s.available() {
		return false, ErrUnavailable
	}
	// 🔴 `fed_seq = nextval(...)` 与归档在**同一条语句**里，不能拆：
	//
	//	软删是"这条知识没了"的唯一信号，而联邦复制只按 `fed_seq > 游标` 拉增量。
	//	少了这一项，归档事件永远不会离开本节点 —— 对端仍把这一行当 active，
	//	于是用户删掉的知识（可能是某人的住址、病史）会继续被召回、继续被拼进
	//	prompt 念出来。这比"没同步"严重得多：管理端显示"已删除"，而对端的
	//	机器人还在用。
	//
	// WHERE 段（含 bot_id 守卫与 state='active'）一个字都没动：跨 bot 隔离的
	// 判据全部在那里，与本次改动无关。
	tag, err := s.db.Exec(ctx, `
		UPDATE bot_learning_items
		   SET state = 'archived',
		       fed_seq = nextval('bot_learning_fed_seq'),
		       updated_at = now()
		 WHERE id = $1 AND bot_id = $2 AND state = 'active'`, id, botID)
	if err != nil {
		return false, fmt.Errorf("archive learning item: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// Stats 返回后台统计（一条 SQL，四个计数）。
//
// 只统计 state='active'：归档条目既不生效也不该让「知识有 300 条」这个
// 数字虚高 —— 管理员据此判断「还要不要继续喂」，虚高会让他停手。
func (s *Store) Stats(ctx context.Context, botID int64) (Stats, error) {
	var out Stats
	if !s.available() {
		return out, ErrUnavailable
	}
	var botItems, userItems, users, last24h int64
	err := s.db.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE scope = 'bot')                                  AS bot_items,
		  count(*) FILTER (WHERE scope = 'user')                                 AS user_items,
		  count(DISTINCT owner_user_id) FILTER (WHERE scope = 'user')            AS users,
		  count(*) FILTER (WHERE created_at >= now() - interval '24 hours')      AS last_24h
		  FROM bot_learning_items
		 WHERE bot_id = $1 AND state = 'active'`, botID,
	).Scan(&botItems, &userItems, &users, &last24h)
	if err != nil {
		return out, fmt.Errorf("learning stats: %w", err)
	}
	out.BotItems = int(botItems)
	out.UserItems = int(userItems)
	out.Users = int(users)
	out.Last24h = int(last24h)
	return out, nil
}

// PickCandidates 取检索候选集（**已解密**），按 created_at DESC 限 limit 行。
//
// 这是运行时（每次回话）唯一的读路径，三件事必须同时成立：
//   - state='active'：归档条目不参与；
//   - scope 匹配：知识与记忆分开取，注入时是两块、两套预算；
//   - owner 精确匹配（scope=user 时）：A 的记忆绝不能出现在 B 的 prompt 里。
//     用 `IS NOT DISTINCT FROM` 而不是 `=`：nil 时也能比（知识块 owner 恒为 NULL）。
//
// limit 缺省 / 越界时取 MaxCandidates（400）：候选集就是解密次数，
// 没有上限的「全表解密」会在条数上来之后把每次回话都拖成秒级。
func (s *Store) PickCandidates(ctx context.Context, botID int64, scope Scope, ownerUserID *int64, limit int) ([]Item, error) {
	if !s.available() {
		return nil, ErrUnavailable
	}
	if !scope.Valid() {
		return nil, ErrScopeInvalid
	}
	if scope == ScopeUser && (ownerUserID == nil || *ownerUserID <= 0) {
		// 没有主人的记忆块没有任何意义：调用方（service）在自己那边就该跳过，
		// 走到这里说明是程序错误，直接给空集合而不是报错（不阻断回话）。
		return []Item{}, nil
	}
	if limit <= 0 || limit > MaxCandidates {
		limit = MaxCandidates
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+metaColumns+`, body_cipher FROM bot_learning_items
		 WHERE bot_id = $1 AND scope = $2 AND state = 'active'
		   AND owner_user_id IS NOT DISTINCT FROM $3::bigint
		 ORDER BY created_at DESC, id DESC
		 LIMIT $4`,
		botID, string(scope), ownerUserID, limit)
	if err != nil {
		return nil, fmt.Errorf("pick learning candidates: %w", err)
	}
	defer rows.Close()

	out := make([]Item, 0, 16)
	for rows.Next() {
		var m metaScan
		var bodyCipher []byte
		targets := append(m.targets(), &bodyCipher)
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan learning candidate: %w", err)
		}
		it := m.item()
		body, berr := s.openField(it.BotID, it.ID, "body", bodyCipher)
		if berr != nil {
			// 单条解不开（密钥轮换错位 / 密文被搬过）就跳过这一条：
			// 一次检索里一条坏数据不该让整块知识与记忆消失。
			//
			// 🔴 v0.56.0：这里**不再静默**。这个 continue 的后果是「机器人少知道
			// 一条」，而它在日志、指标、返回体里原本都没有任何痕迹 —— 最坏形态是
			// 「运营方特意教过的那条被稳定跳过，机器人照常给出相反的回答」。
			// 告警去重与措辞见 warnUndecryptOnce。
			s.warnUndecryptOnce(it.BotID, it.ID, berr)
			continue
		}
		it.Body = body
		if title, terr := s.openField(it.BotID, it.ID, "title", m.titleCipher); terr == nil {
			it.Title = title
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate learning candidates: %w", err)
	}
	return out, nil
}

// warnUndecryptOnce 是「这条正文解不开、召回时已跳过」的唯一告警点（v0.56.0）。
//
// ── 为什么必须有它（而不是继续用裸 continue）──
// PickCandidates 是**每次回话**都会跑的读路径。一条解不开的条目在这里被跳过，
// 后果是「机器人少知道一条」—— 没有错误、没有日志、返回体里也没有痕迹。
// 最坏形态：运营方特意教过的那条被稳定跳过，机器人照常给出相反的回答，
// 而两端日志全绿（A-3 的 phase 4 已把这条链验成实测）。
//
// ── 为什么按 (bot, 条目) 去重 ──
// 不去重就是把「一条坏数据」变成「每小时几千行日志」，真正的新问题会被埋掉
// （v0.55.0 之前那 1307 行日志的形状）。表在 Store 上，所以跨请求存活。
//
// ── 为什么只打 id 与错误，不打正文 / 标题 ──
// 这条条目的正文是运营方的知识与真人的记忆。一旦进了日志，就等于绕过了
// 整套加密存储 —— 那比"少一条知识"严重得多。
//
// nil Store / nil 表都安全，且语义是**照说**（装配漏了要吵，不要静默）。
func (s *Store) warnUndecryptOnce(botID, itemID int64, err error) {
	if s != nil && s.pickWarn != nil && !s.pickWarn.First(warnonce.Key(botID, itemID)) {
		return
	}
	slog.Warn("学习条目正文解不开，召回时已跳过（其余条目照常参与）",
		"bot", botID, "item", itemID, "err", err)
}

// itoa 是 strconv.Itoa 的极小替身（本文件只需拼占位符序号）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
