package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DirectoryAccount 是跨节点复制的一条账号记录（v0.23.0 / P1）。
//
// 🔴 这里定义的是**线上格式**，字段名一改，老节点就解析不了新节点的响应。
// 加字段可以（对方忽略未知字段），改语义必须加版本。
//
// 刻意不同步的几列，每条都有理由：
//   - phone_cipher / phone_hash：各节点 KEK 不同，密文搬过去解不开，
//     查重键也不是同一把钥匙算出来的。搬过去只会得到「一列解不开的字节」，
//     还会让管理员看到乱码。手机号留在归属节点，跨节点要看由 home 节点负责。
//   - last_seen_at：这是「在线位置」，不是身份。同步它会让两台机器互相覆盖
//     「谁最后见过这个人」，而两边都可能是对的。
//   - is_admin：派生列，恒等于 role == "admin"，同步它等于给了两个真相。
type DirectoryAccount struct {
	ID                 int64      `json:"id"`
	Username           string     `json:"username"`
	UsernameNorm       string     `json:"username_norm"`
	PasswordHash       string     `json:"password_hash"`
	Nickname           string     `json:"nickname"`
	Gender             *int16     `json:"gender,omitempty"`
	AvatarObject       string     `json:"avatar_object,omitempty"`
	CoverObject        string     `json:"cover_object,omitempty"`
	Status             string     `json:"status"`
	Role               string     `json:"role"`
	Kind               string     `json:"kind"`
	MustChangePassword bool       `json:"must_change_password"`
	ApprovedAt         *time.Time `json:"approved_at,omitempty"`
	ApprovedBy         *int64     `json:"approved_by,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	DeletedAt          *time.Time `json:"deleted_at,omitempty"`
	SearchByUsername   bool       `json:"search_by_username"`
	SearchByNickname   bool       `json:"search_by_nickname"`
	SearchByPhone      bool       `json:"search_by_phone"`
	ApplyNote          string     `json:"apply_note"`
	HomeNode           int16      `json:"home_node"`
	HomeRealm          string     `json:"home_realm"`
	// FedSeq 是本节点的变更序号，供对端判断游标走到哪。
	FedSeq int64 `json:"fed_seq"`
}

// DirectoryDigest 返回本节点目录的指纹（"行数:最大序号"）。
//
// 为什么用这个当指纹而不是对内容做哈希：
//   - 它只需要一次索引扫描，几十万行也是毫秒级；
//   - 行数能抓到「硬删」（序号最大值可能不变），最大序号能抓到「任何改动」；
//   - 拼接字符串做 md5 会把整张表读一遍，对一张只增不改的目录是浪费。
//
// 只统计 home_node = 自己 的行：别的节点复制过来的副本不算「我的目录」，
// 否则 A 的变更会经 B 反弹回 A，两个节点就会永远在互相同步。
func (s *Store) DirectoryDigest(ctx context.Context, nodeID int16) (string, int64, error) {
	if s == nil || s.pool == nil {
		return "", 0, ErrDisabled
	}
	var n int64
	var maxSeq int64
	err := s.pool.QueryRow(ctx,
		`SELECT count(*), COALESCE(max(fed_seq), 0) FROM accounts WHERE home_node = $1`,
		nodeID).Scan(&n, &maxSeq)
	if err != nil {
		return "", 0, fmt.Errorf("directory digest: %w", err)
	}
	return formatDirectoryDigest(n, maxSeq), maxSeq, nil
}

// formatDirectoryDigest 单独提出来只为让单测能锁住格式。
//
// 这个字符串会被写进 federation_peers.digest 存盘，**跨版本、跨机器比较**。
// 换个分隔符（比如 ": " 或 "-"）不会让任何测试变红，但会让所有老节点的
// 已存指纹永远对不上新节点 —— 表现为「每次同步都判定漂移、每次全量重拉」，
// 而且没人看得出原因。所以它必须被钉死。
func formatDirectoryDigest(rows, maxSeq int64) string {
	return strconv.FormatInt(rows, 10) + ":" + strconv.FormatInt(maxSeq, 10)
}

// ListDirectory 增量列出本节点自己的账号（fed_seq 升序）。
//
// 只列 home_node = nodeID 的行：每个节点只对「自己的」账号负责。
// 让节点转发别人的账号会形成环（A→B→A），而且一旦某个节点数据被改坏，
// 污染会沿着转发链扩散到全网络。
func (s *Store) ListDirectory(ctx context.Context, nodeID int16, since int64, limit int) ([]DirectoryAccount, int64, bool, error) {
	if s == nil || s.pool == nil {
		return nil, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, username, username_norm, password_hash, nickname, gender,
		       COALESCE(avatar_object, ''), COALESCE(cover_object, ''),
		       account_status, role, account_kind, must_change_password,
		       approved_at, approved_by, created_at, updated_at, deleted_at,
		       searchable_by_username, searchable_by_nickname, searchable_by_phone,
		       apply_note, home_node, home_realm, fed_seq
		  FROM accounts
		 WHERE home_node = $1 AND fed_seq > $2
		 ORDER BY fed_seq
		 LIMIT $3`, nodeID, since, limit)
	if err != nil {
		return nil, since, false, fmt.Errorf("list directory: %w", err)
	}
	defer rows.Close()

	out := make([]DirectoryAccount, 0, limit)
	for rows.Next() {
		var a DirectoryAccount
		if err := rows.Scan(&a.ID, &a.Username, &a.UsernameNorm, &a.PasswordHash, &a.Nickname,
			&a.Gender, &a.AvatarObject, &a.CoverObject, &a.Status, &a.Role, &a.Kind,
			&a.MustChangePassword, &a.ApprovedAt, &a.ApprovedBy, &a.CreatedAt, &a.UpdatedAt,
			&a.DeletedAt, &a.SearchByUsername, &a.SearchByNickname, &a.SearchByPhone,
			&a.ApplyNote, &a.HomeNode, &a.HomeRealm, &a.FedSeq); err != nil {
			return nil, since, false, fmt.Errorf("scan directory: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, since, false, fmt.Errorf("iterate directory: %w", err)
	}
	cursor := since
	if len(out) > 0 {
		cursor = out[len(out)-1].FedSeq
	}
	return out, cursor, len(out) == limit, nil
}

// ErrRemoteOwnership 表示对端试图改写不属于它的账号。
//
// 这不是「冲突」，是越权：n1 送来一条 id 属于 n0 的记录，说明要么对端有 bug，
// 要么有人在伪造请求。两种情况都必须拒绝并留痕，绝不能「先写进去再说」。
var ErrRemoteOwnership = errors.New("store: 对端试图改写不属于自己的账号")

// ErrDirectoryConflict 表示用户名在本节点已被另一条账号占用（跨节点同名）。
//
// 这是分布式下的真实边界：A、B 两节点在互联之前各自建了 alice，
// 同步时必然有一方落不进去。**不能自动改名、也不能覆盖** —— 无论选哪边，
// 都有一个人的账号历史会消失。只能记录下来让人处理。
var ErrDirectoryConflict = errors.New("store: 用户名与本节点已有账号冲突")

// dropStaleTombstoneSQL 删掉「同一个对端留下的、仍占着这个用户名的墓碑」。
//
// 🔴 为什么必须删：realm 内用户名唯一（`accounts_realm_username_uq`），
// 而用户名唯一索引对墓碑（deleted_at 非空）同样生效。于是这条链路会死锁：
//
//	n0 硬删 alice → n1 的副本被 demote 成墓碑（仍占名）
//	→ 同一个人在 n0 重新注册 alice（新 id）
//	→ n1 插入撞用户名 → 冲突跳过 → 这个人在 n1 上永远登不上，
//	  而 n1 上那条墓碑的密码哈希还是旧的（老口令还能用，安全上更糟）。
//
// 判定条件必须同时满足，少一条都会删错人：
//   - home_node = $1：只动**这个对端**的副本，本地真人在册账号绝不在此列；
//   - deleted_at IS NOT NULL：只删墓碑。在册副本即使同名也不删 —— 那说明
//     对端还没把旧账号下架，此时「谁是真的」需要人判断；
//   - id <> $2：不是即将写入的那一行；
//   - 用户名或归一化名命中：与唯一索引的两个分支一一对应。
//
// 删不掉（被消息 / 好友关系外键挡住）时不强来：退回「记一次冲突」，
// 因为硬删一条仍被引用的账号会连带毁掉本地的历史数据。
const dropStaleTombstoneSQL = `
		DELETE FROM accounts
		 WHERE home_node = $1
		   AND id <> $2
		   AND deleted_at IS NOT NULL
		   AND (username = $3 OR username_norm = $4)`

// dropStaleTombstone 返回 true 表示确实删掉了一条占名的墓碑，值得重试一次写入。
func (s *Store) dropStaleTombstone(ctx context.Context, peerNode int16, a DirectoryAccount) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, dropStaleTombstoneSQL,
		peerNode, a.ID, a.Username, a.UsernameNorm)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// UpsertRemoteAccount 把对端的一条账号写成本地副本。
//
// 三条安全闸门，每一条都对应一个具体的攻击/故障：
//  1. 只接受 home_node == peerNode 的记录 —— 否则 n1 可以覆盖 n0 的账号，
//     把自己的账号改成别人的用户名与密码哈希，等于接管账号。
//  2. ON CONFLICT 时再加同一条件 —— 拦住「已存在的本节点账号被远端号覆盖」。
//  3. 用户名唯一索引冲突转成 ErrDirectoryConflict —— 让调用方跳过并留痕，
//     而不是让整轮同步失败（一条坏数据不该拖垮整个目录）。
func (s *Store) UpsertRemoteAccount(ctx context.Context, peerNode int16, a DirectoryAccount) error {
	// 先判归属再判库：这是**调用方/请求方的错误**，与「本地有没有连库」无关。
	// 顺序反过来的话，无库模式下越权写入会返回 ErrDisabled（一个 500 级的
	// 服务端故障），调用方就不会把它记成安全事件，越权尝试被静默吞掉。
	if a.HomeNode != peerNode {
		return ErrRemoteOwnership
	}
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	err := s.upsertRemoteAccount(ctx, peerNode, a, a.ApprovedBy)

	// 同名墓碑占位：对端已经把旧的那个下架了，只是我们这边的副本还在。
	// 删掉墓碑再写一次，而不是把新账号丢掉（详见 dropStaleTombstoneSQL 的注释）。
	if errors.Is(err, ErrDirectoryConflict) {
		freed, ferr := s.dropStaleTombstone(ctx, peerNode, a)
		switch {
		case ferr != nil:
			// 删不掉（典型是被外键挡住）：保留冲突语义，让调用方记录并跳过。
			return fmt.Errorf("%w（同名墓碑清理失败：%v）", ErrDirectoryConflict, ferr)
		case freed:
			err = s.upsertRemoteAccount(ctx, peerNode, a, a.ApprovedBy)
		}
	}
	if err == nil {
		return nil
	}
	if !isForeignKeyErr(err) {
		return err
	}

	// approved_by 指向的账号还没同步过来（或已被硬删）。审计里保留一个
	// 悬空外键不如让这一行先落进来 —— 审批人信息丢了是可接受的，
	// 账号本身同步不过来是不可接受的（这个人会在对端彻底登不上）。
	if a.ApprovedBy == nil {
		return err
	}
	return s.upsertRemoteAccount(ctx, peerNode, a, nil)
}

// upsertRemoteAccountSQL 是唯一的远端写入语句。
//
// 提成常量是为了让单测能对**语句本身**做断言：这里最关键的那句
// `WHERE accounts.home_node = EXCLUDED.home_node` 少写一次，就等于
// 「谁都能改别人的账号」，而这种漏洞不会让任何测试变红 —— 除非专门盯它。
const upsertRemoteAccountSQL = `
		INSERT INTO accounts (
			id, username, username_norm, password_hash, phone_cipher, phone_hash,
			nickname, gender, avatar_object, cover_object, account_status, role,
			is_admin, must_change_password, approved_at, approved_by,
			created_at, updated_at, deleted_at,
			searchable_by_username, searchable_by_nickname, searchable_by_phone,
			apply_note, account_kind, home_node, home_realm)
		VALUES ($1,$2,$3,$4,NULL,NULL,$5,$6,NULLIF($7,''),NULLIF($8,''),$9,$10,
		        ($10 = 'admin'),$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
		ON CONFLICT (id) DO UPDATE SET
			username = EXCLUDED.username,
			username_norm = EXCLUDED.username_norm,
			password_hash = EXCLUDED.password_hash,
			nickname = EXCLUDED.nickname,
			gender = EXCLUDED.gender,
			avatar_object = EXCLUDED.avatar_object,
			cover_object = EXCLUDED.cover_object,
			account_status = EXCLUDED.account_status,
			role = EXCLUDED.role,
			is_admin = EXCLUDED.is_admin,
			must_change_password = EXCLUDED.must_change_password,
			approved_at = EXCLUDED.approved_at,
			approved_by = EXCLUDED.approved_by,
			updated_at = EXCLUDED.updated_at,
			deleted_at = EXCLUDED.deleted_at,
			searchable_by_username = EXCLUDED.searchable_by_username,
			searchable_by_nickname = EXCLUDED.searchable_by_nickname,
			searchable_by_phone = EXCLUDED.searchable_by_phone,
			apply_note = EXCLUDED.apply_note,
			account_kind = EXCLUDED.account_kind
		-- 🔴 只允许改「同一个归属节点」的行。少了这一句，n1 只要知道 n0 某个
		-- 账号的 id，就能把它的密码哈希换成自己的，直接接管账号。
		WHERE accounts.home_node = EXCLUDED.home_node`

func (s *Store) upsertRemoteAccount(ctx context.Context, peerNode int16, a DirectoryAccount, approvedBy *int64) error {
	_, err := s.pool.Exec(ctx, upsertRemoteAccountSQL,
		a.ID, a.Username, a.UsernameNorm, a.PasswordHash,
		a.Nickname, a.Gender, a.AvatarObject, a.CoverObject,
		a.Status, a.Role, a.MustChangePassword, a.ApprovedAt, approvedBy,
		a.CreatedAt, a.UpdatedAt, a.DeletedAt,
		a.SearchByUsername, a.SearchByNickname, a.SearchByPhone,
		a.ApplyNote, a.Kind, a.HomeNode, a.HomeRealm)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "accounts_realm_username_uq", "accounts_username_norm_uq":
				return ErrDirectoryConflict
			}
		}
		return fmt.Errorf("upsert remote account %d: %w", a.ID, err)
	}
	return nil
}

func isForeignKeyErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// DemoteMissingRemoteAccounts 把对端已经不再拥有的副本标记为已删除。
//
// 为什么是「软删」而不是物理删：这条账号可能还被本地的消息、好友关系、
// 群成员表引用。物理删要么被外键拦住，要么需要级联删掉一大堆别人的数据 ——
// 而这里只是想表达「源节点没这个人了」。软删可逆，出错了能捞回来。
//
// keepIDs 为空表示对端目录是空的：那意味着要么真没人，要么对端数据库被清过。
// 两种情况都该把本地副本下掉 —— 但只下「属于这个对端」的那些。
//
// 🔴 这里曾经写着 `if peerNode <= 0 { return 0, nil }`，理由是「0 不是对端」。
// 那句话是错的：0 是合法节点号，而且通常是网络里第一个节点。后果是「n0 上删掉的人，
// 在别的节点上永远不会被下架」——一个只影响 n0、且只在多节点下才发生的静默失效。
// 现在只拦负数（那确实不是节点号），0 按正常对端处理。
func (s *Store) DemoteMissingRemoteAccounts(ctx context.Context, peerNode int16, keepIDs []int64) (int64, error) {
	// 先判节点号再判库：这是调用方的编程错误，与「有没有连库」无关。
	// 放在后面的话，无库模式下这个错误会被 ErrDisabled 掩盖掉。
	if peerNode < 0 {
		return 0, nil // 负数不是节点号，永远不处理
	}
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE accounts
		   SET account_status = 'disabled',
		       deleted_at = COALESCE(deleted_at, now()),
		       updated_at = now()
		 WHERE home_node = $1
		   AND deleted_at IS NULL
		   AND NOT (id = ANY($2::bigint[]))`, peerNode, keepIDs)
	if err != nil {
		return 0, fmt.Errorf("demote missing remote accounts: %w", err)
	}
	return tag.RowsAffected(), nil
}

// CountRemoteAccounts 统计某对端在本地的副本数（运维看板与验收用）。
func (s *Store) CountRemoteAccounts(ctx context.Context, peerNode int16) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM accounts WHERE home_node = $1`, peerNode).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count remote accounts: %w", err)
	}
	return n, nil
}

// GetAccountByIDOrNil 查不到返回 (Account{}, nil)，用于同步后自检。
func (s *Store) GetAccountByIDOrNil(ctx context.Context, id int64) (Account, error) {
	a, err := s.GetAccountByID(ctx, id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
		return Account{}, nil
	}
	return a, err
}
