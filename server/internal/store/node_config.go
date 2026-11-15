package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// NodeConfig 是本节点的身份（v0.22.0，迁移 0021 的 node_config 单行表）。
//
// 一个进程只可能是网络里的一个节点，所以这张表恒为一行、id 恒为 1。
// 真正让它有意义的不是「存了哪些字段」，而是 NodeID —— 它决定本节点
// 生成的所有全局 ID 落在哪个高位段（newID = NodeID<<43 | local_seq）。
type NodeConfig struct {
	NodeID    int16
	NodeName  string
	Realm     string
	RealmMode string // owner | guest
	Roles     []string
	APIBase   string
	// PubKey 是 ed25519 公钥的 base64。私钥永不入库。
	PubKey    string
	AcceptNew bool
	UpdatedAt time.Time
}

// GetNodeConfig 读取本节点身份。无 DB 模式返回 ErrDisabled。
func (s *Store) GetNodeConfig(ctx context.Context) (NodeConfig, error) {
	var nc NodeConfig
	if s == nil || s.pool == nil {
		return nc, ErrDisabled
	}
	err := s.pool.QueryRow(ctx, `
		SELECT node_id, node_name, realm, realm_mode, roles, api_base, pubkey, accept_new, updated_at
		  FROM node_config WHERE id = 1`).
		Scan(&nc.NodeID, &nc.NodeName, &nc.Realm, &nc.RealmMode, &nc.Roles,
			&nc.APIBase, &nc.PubKey, &nc.AcceptNew, &nc.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return NodeConfig{}, ErrNotFound
	}
	if err != nil {
		return NodeConfig{}, fmt.Errorf("get node config: %w", err)
	}
	return nc, nil
}

// UpsertNodeConfig 覆盖写入本节点身份，返回落库后的结果。
//
// 用 upsert 而不是先查后插：迁移不 seed 这一行（node_id 来自环境变量），
// 所以「行不存在」是首次启动的正常状态，不是错误。
func (s *Store) UpsertNodeConfig(ctx context.Context, nc NodeConfig) (NodeConfig, error) {
	var out NodeConfig
	if s == nil || s.pool == nil {
		return out, ErrDisabled
	}
	roles := nc.Roles
	if len(roles) == 0 {
		roles = []string{"relay"}
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO node_config (id, node_id, node_name, realm, realm_mode, roles, api_base, accept_new, updated_at)
		VALUES (1, $1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (id) DO UPDATE
		   SET node_id    = EXCLUDED.node_id,
		       node_name  = EXCLUDED.node_name,
		       realm      = EXCLUDED.realm,
		       realm_mode = EXCLUDED.realm_mode,
		       roles      = EXCLUDED.roles,
		       api_base   = EXCLUDED.api_base,
		       accept_new = EXCLUDED.accept_new,
		       updated_at = now()
		RETURNING node_id, node_name, realm, realm_mode, roles, api_base, pubkey, accept_new, updated_at`,
		nc.NodeID, nc.NodeName, nc.Realm, nc.RealmMode, roles, nc.APIBase, nc.AcceptNew).
		Scan(&out.NodeID, &out.NodeName, &out.Realm, &out.RealmMode, &out.Roles,
			&out.APIBase, &out.PubKey, &out.AcceptNew, &out.UpdatedAt)
	if err != nil {
		return NodeConfig{}, fmt.Errorf("upsert node config: %w", err)
	}
	return out, nil
}

// SetNodePubKey 单独写公钥：密钥在 store 之后才加载（文件 I/O 不该压在迁移上），
// 所以身份 upsert 时 pubkey 还拿不到，这里补一刀。
func (s *Store) SetNodePubKey(ctx context.Context, pubKey string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE node_config SET pubkey = $1, updated_at = now() WHERE id = 1`, pubKey)
	if err != nil {
		return fmt.Errorf("set node pubkey: %w", err)
	}
	return nil
}

// GlobalIDShift 是全局 ID 里留给节点号的位数：node_id 占高 10 位，local_seq 占低 43 位。
const GlobalIDShift = 43

// globalIDBase 返回节点号对应的全局 ID 起点。
//
// 上限校验放在这里而不是调用点，判据写成**不依赖手算**的等价式：
//
//	(1023<<43) + (1<<43 - 1) == 2^53-1 == Number.MAX_SAFE_INTEGER (9007199254740991)
//	1024<<43                 == 2^53   —— **第一个**溢出值
//
// 也就是说 10 位节点号是**紧的**：一个 bit 都不能多给。整个方案能被浏览器无损
// 处理，靠的就是这一条 —— 一旦溢出，前端会把两个不同的 id 判成相等
// （Map key 相等，表现为「消息莫名其妙少了」）。
//
// 🔴 不要再往这里写手算常数。旧注释写的是 `1023<<43 = 8998093269532672`，
// 真值是 8998403161718784，差了 309892186112 —— 而 `echo $(( 1023 << 43 ))`
// 一行就能核。这类错误的杀伤力不在于数字本身，而在于下一个人会拿它去和
// 9007199254740991 比大小，然后得出"还富余很多"的错误结论。
func globalIDBase(nodeID int16) int64 { return int64(nodeID) << GlobalIDShift }

// needsRaise 判断序列当前值是否需要被抬到 base。
//
// 幂等的关键：只抬不降。已涨过 base 的序列（说明节点已经跑了一段时间）
// 再执行一次 RESTART 会把计数器拉回起点，下一条插入直接主键冲突。
func needsRaise(last, base int64) bool { return last < base }

// EnsureGlobalIDBase 把会被跨节点引用的序列抬到 node_id<<43。
//
// 🔴 为什么这段逻辑不在迁移文件里：setval() 不随事务回滚；而
// ALTER SEQUENCE RESTART 虽然事务安全，**重复执行会把已经涨上去的序列拉回起点**，
// 下一次插入直接主键冲突。所以放在启动流程里，并以「当前值 < 起点」为守卫，
// 天然幂等：跑一百次结果都一样。
//
// 🔴 白名单的判据只有一条：**这个 id 会不会出现在发给别的节点的数据里**。
// accounts / messages / rooms 的 id 会出现在 conversation_key（'d:<lo>:<hi>'）、
// peer_id、room_id 里；room_invitations 的 id 从 v0.30.0 起随房间目录复制过去。
// sessions / devices / admin_audit 等是本节点私有的，抬了只会让 id 变丑，
// 而且会把「这个数字是全局的还是本地的」这件事搞混。
func (s *Store) EnsureGlobalIDBase(ctx context.Context, nodeID int16) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	// 0 号节点的起点 base = 0<<43 = 0，而序列从 1 开始，needsRaise(1,0) 为假 ——
	// 这里提前返回只是省掉三次查询，不是「0 号不用抬」的特例。
	// （历史备注：这句原本的注释写的是「node 0 就是现有部署」，后来被当成
	//  「0 不是正式节点号」的依据抄进了四处，见迁移 0024 的说明。）
	if nodeID <= 0 {
		return nil
	}
	base := globalIDBase(nodeID)
	targets := []struct{ table, seq string }{
		{"accounts", "accounts_id_seq"},
		{"messages", "messages_id_seq"},
		{"rooms", "rooms_id_seq"},
		// v0.30.0：邀请行会随房间目录复制到别的节点，所以它的 id 也会被跨节点引用。
		// 不加这一行，n0 的第 7 条邀请与 n1 的第 7 条邀请撞号 ——
		// 复制过去会覆盖别人的行，而现象是「某些邀请莫名其妙消失了」。
		{"room_invitations", "room_invitations_id_seq"},
	}
	for _, t := range targets {
		var last int64
		// pg_sequences.last_value 在「序列从未被取过」时是 NULL，COALESCE 成 0。
		err := s.pool.QueryRow(ctx,
			`SELECT COALESCE(last_value, 0) FROM pg_sequences
			  WHERE schemaname = 'public' AND sequencename = $1`, t.seq).Scan(&last)
		if errors.Is(err, pgx.ErrNoRows) {
			// 序列不存在（表还没建）：跳过，不是错误。
			continue
		}
		if err != nil {
			return fmt.Errorf("read sequence %s: %w", t.seq, err)
		}
		if !needsRaise(last, base) {
			continue
		}
		// ALTER SEQUENCE 不接受参数占位，表名/序列名全部来自上面的白名单常量，
		// 不含任何外部输入。
		if _, err := s.pool.Exec(ctx,
			fmt.Sprintf(`ALTER SEQUENCE %s RESTART WITH %d`, t.seq, base)); err != nil {
			return fmt.Errorf("raise %s to %d: %w", t.seq, base, err)
		}
		slog.Warn("federation: sequence base raised",
			"seq", t.seq, "from", last, "to", base,
			"why", "node id 占用全局 ID 高 10 位，避免跨节点主键冲突")
	}
	return nil
}
