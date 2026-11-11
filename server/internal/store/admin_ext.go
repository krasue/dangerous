package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// 管理域业务错误。
var (
	ErrSelfOperation   = errors.New("self operation")
	ErrLastAdmin       = errors.New("cannot remove last admin")
	ErrConfirmMismatch = errors.New("confirm username mismatch")
)

// sqlExecer 是 pgx.Tx 与 *pgxpool.Pool 的共同子集，
// 让「事务内写审计」与「事务外单次写审计」复用同一个 helper。
type sqlExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn commandTagCompat, err error)
}

// commandTagCompat 用 pgconn.CommandTag 作为真实类型（别名避免重复导入路径差异）。
type commandTagCompat = pgconn.CommandTag

// insertAuditTx 在业务事务内写 admin_audit（§8.8 #7）。
// targetID=nil 用于词库 / 全局类操作；detail 是结构化 JSON，绝不写消息原文 / 命中词原文。
func insertAuditTx(ctx context.Context, ex sqlExecer, adminID int64, targetID *int64,
	action, note, detail string) error {
	_, err := ex.Exec(ctx, `
		INSERT INTO admin_audit (admin_id, target_id, action, note, detail)
		VALUES ($1,$2,$3,$4,$5)`, adminID, targetID, action, note, detail)
	return err
}

// InsertAudit 是事务外单次写审计的便捷入口（合规查看等只读操作的留痕）。
func (s *Store) InsertAudit(ctx context.Context, adminID int64, targetID *int64,
	action, note, detail string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	return insertAuditTx(ctx, s.pool, adminID, targetID, action, note, detail)
}

// ResetPasswordByAdmin 管理员重置密码（v0.13.0）。
//
// 这是本产品「忘记密码」的唯一通道 —— 没有短信、没有邮件，走人工。
// 三件事必须在同一事务里：
//  1. 写新的 password_hash 并置 must_change_password = TRUE：临时口令只是让用户
//     暂时进得来，登录后会被强制改密（复用 SeedAdmin 的首登改密链路）；
//  2. 删掉该账号所有 sessions：重置通常意味着账号可能失控，旧 token 必须立刻失效；
//  3. 写 admin_audit 留痕（谁在什么时候重置了谁）。
//
// 不重置已软删（deleted_at 非空）的账号：那种账号应先在后台「恢复」再重置，
// 否则等于绕过封禁给一个被封账号开了后门。
func (s *Store) ResetPasswordByAdmin(ctx context.Context, adminID, targetID int64, passwordHash string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE accounts
		   SET password_hash = $2, must_change_password = TRUE, updated_at = now()
		 WHERE id = $1 AND deleted_at IS NULL`, targetID, passwordHash)
	if err != nil {
		return fmt.Errorf("reset password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE account_id = $1`, targetID); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	if err := insertAuditTx(ctx, tx, adminID, &targetID, "reset_password",
		"重置登录密码：旧会话已全部失效，用户持临时口令登录后必须改密", ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AdminUserRow 是管理用户列表的一行（含软删标记与禁言态）。
type AdminUserRow struct {
	Account
	DeletedAt *time.Time
	Muted     bool
	MuteUntil *time.Time
}

// AdminUserFilter 是用户列表筛选条件。
type AdminUserFilter struct {
	Q       string
	Status  string
	Role    string
	Muted   *bool
	Deleted *bool
	Page    int
	Limit   int
}

// ListAdminUsers 分页列出用户（approver 只读复用此查询；不含 phone 字段）。
func (s *Store) ListAdminUsers(ctx context.Context, f AdminUserFilter) ([]AdminUserRow, int, error) {
	out := make([]AdminUserRow, 0)
	if s == nil || s.pool == nil {
		return out, 0, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	page := f.Page
	if page < 1 {
		page = 1
	}
	// B-2：用户管理只列真人。机器人在自己的机器人页管理，混进用户列表会让
	// 「禁用 / 改密 / 禁言 / 删除」这些按账号操作的动作落到机器人身上（0018 之后
	// accounts 里混着 account_kind='bot' 的行）。这一条是 count(*) 与明细分页
	// **共用**的 clause 的公共前缀，两边口径因此天然一致，不会出现 total 与列表
	// 对不上的情况。注意：在用的机器人也被排除，这是用户选定的口径。
	where := []string{"a.account_kind = 'human'"}
	args := make([]any, 0, 8)
	if f.Q != "" {
		args = append(args, "%"+escapeLike(f.Q)+"%")
		where = append(where, "(username ILIKE $"+itoa(len(args))+" OR nickname ILIKE $"+itoa(len(args))+")")
	}
	if f.Status != "" {
		args = append(args, f.Status)
		where = append(where, "a.account_status = $"+itoa(len(args)))
	}
	if f.Role != "" {
		args = append(args, f.Role)
		where = append(where, "a.role = $"+itoa(len(args)))
	}
	if f.Deleted != nil {
		if *f.Deleted {
			where = append(where, "a.deleted_at IS NOT NULL")
		} else {
			where = append(where, "a.deleted_at IS NULL")
		}
	}
	if f.Muted != nil {
		if *f.Muted {
			where = append(where, `EXISTS (SELECT 1 FROM mutes mu
				WHERE mu.account_id = a.id AND (mu.mute_until IS NULL OR mu.mute_until > now()))`)
		} else {
			where = append(where, `NOT EXISTS (SELECT 1 FROM mutes mu
				WHERE mu.account_id = a.id AND (mu.mute_until IS NULL OR mu.mute_until > now()))`)
		}
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM accounts a WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, (page-1)*limit)
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.username, a.nickname, a.gender, a.avatar_object,
		       a.account_status, a.role, a.must_change_password, a.created_at,
		       a.deleted_at,
		       EXISTS (SELECT 1 FROM mutes mu WHERE mu.account_id = a.id
		                AND (mu.mute_until IS NULL OR mu.mute_until > now())) AS muted,
		       (SELECT max(mu.mute_until) FROM mutes mu WHERE mu.account_id = a.id
		          AND (mu.mute_until IS NULL OR mu.mute_until > now())
		          AND mu.scope = 'global') AS mute_until
		  FROM accounts a WHERE `+clause+`
		 ORDER BY a.created_at DESC, a.id DESC
		 LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin users: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r AdminUserRow
		if err := rows.Scan(&r.ID, &r.Username, &r.Nickname, &r.Gender, &r.AvatarObject,
			&r.Status, &r.Role, &r.MustChangePassword, &r.CreatedAt,
			&r.DeletedAt, &r.Muted, &r.MuteUntil); err != nil {
			return nil, 0, fmt.Errorf("scan admin user: %w", err)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// IsLastAdmin 判断目标账号是否是最后一个 active 且未软删的 admin。
func (s *Store) IsLastAdmin(ctx context.Context, targetID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, nil
	}
	var isAdmin bool
	var count int
	if err := s.pool.QueryRow(ctx,
		`SELECT role = 'admin' FROM accounts WHERE id = $1`, targetID).Scan(&isAdmin); err != nil {
		return false, err
	}
	if !isAdmin {
		return false, nil
	}
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM accounts
		 WHERE role='admin' AND account_status='active' AND deleted_at IS NULL`).Scan(&count)
	return count <= 1, err
}

// SoftDelete 软删：置 deleted_at、吊销全部会话、写审计（同一事务）。
// 保留好友关系 / 房间成员 / 历史消息 / 头像图片；会话吊销、Hub 断连由 handler 负责。
func (s *Store) SoftDelete(ctx context.Context, targetID, operatorID int64, reason string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE accounts SET deleted_at = now(), updated_at = now()
		 WHERE id = $1 AND deleted_at IS NULL`, targetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE account_id = $1`, targetID); err != nil {
		return err
	}
	if err := insertAuditTx(ctx, tx, operatorID, &targetID, "soft_delete", reason,
		fmt.Sprintf(`{"target_id":%d,"reason_len":%d}`, targetID, len([]rune(reason)))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Restore 恢复软删账号（不重建会话，需重新登录）。
func (s *Store) Restore(ctx context.Context, targetID, operatorID int64, reason string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE accounts SET deleted_at = NULL, updated_at = now()
		 WHERE id = $1 AND deleted_at IS NOT NULL`, targetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := insertAuditTx(ctx, tx, operatorID, &targetID, "restore", reason,
		fmt.Sprintf(`{"target_id":%d}`, targetID)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// HardDeleteResult 携带需要物理清理的对象路径（提交后由 Cleaner 消费 file_delete_queue）。
type HardDeleteResult struct {
	ObjectPaths []string
}

// HardDelete 彻底清除，严格按 §5.6 六步单事务：
//
//	① 收集头像 / 图片 storage_path 写 file_delete_queue（提交后再删文件）
//	② DELETE FROM admin_audit WHERE admin_id=$t OR target_id=$t  ← 先解 NO ACTION FK
//	③ UPDATE rooms SET dissolved, owner_id=NULL WHERE owner_id=$t
//	④ DELETE FROM messages WHERE conversation_type='direct' AND (sender_id=$t OR peer_id=$t)
//	   （R-02：房间消息保留，sender_id 由 FK ON DELETE SET NULL 置空显示「已注销用户」）
//	⑤ DELETE FROM accounts WHERE id=$t（CASCADE 其余表）
//	⑥ INSERT admin_audit(admin_id=$op, target_id=$op, action='hard_delete')
//	   （不引用被删账号，故不被级联删除，AC-31）
//
// 任何一步失败整体回滚，绝不留下半成品或 FK 残留（AC-30）。
func (s *Store) HardDelete(ctx context.Context, targetID, operatorID int64,
	confirmUsername, reason string) (HardDeleteResult, error) {
	var result HardDeleteResult
	if s == nil || s.pool == nil {
		return result, ErrNotFound
	}
	target, err := s.GetAccountByID(ctx, targetID)
	if err != nil {
		return result, ErrNotFound
	}
	if target.Username != confirmUsername {
		return result, ErrConfirmMismatch
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// ① 收集对象路径并写删除重试队列（失败可重试，不留孤儿密文）。
	// 头像对象键是单段键，磁盘路径按 DDL 约定 avatars/<account_id>/<object_key>.jpg 派生；
	// 朋友圈封面同款规则，但在 covers/ 下（见 httpapi 的 coverObjectPath）。
	//
	// 🔴 v0.38.5 补的是封面这一段：改动前只 UNION 了 image_blobs 与 avatars，
	// 于是硬删一个账号之后，ta 的封面文件永远留在磁盘上 —— 而且**没有任何线索**：
	// accounts 行没了、file_delete_queue 里也没有它，只有 df 上多出来的几 MB。
	// 判据用 accounts.cover_object（单段对象键），空值/未设置时不生成路径。
	pathRows, err := tx.Query(ctx, `
		SELECT storage_path FROM image_blobs WHERE owner_id = $1
		UNION ALL
		SELECT 'avatars/' || account_id::text || '/' || object_key || '.jpg'
		  FROM avatars WHERE account_id = $1
		UNION ALL
		SELECT 'covers/' || id::text || '/' || cover_object || '.jpg'
		  FROM accounts
		 WHERE id = $1 AND cover_object IS NOT NULL AND cover_object <> ''`, targetID)
	if err != nil {
		return result, err
	}
	paths := make([]string, 0)
	for pathRows.Next() {
		var p string
		if err := pathRows.Scan(&p); err != nil {
			pathRows.Close()
			return result, err
		}
		paths = append(paths, p)
	}
	if err := pathRows.Err(); err != nil {
		pathRows.Close()
		return result, err
	}
	pathRows.Close()
	for _, p := range paths {
		if _, err := tx.Exec(ctx, `
			INSERT INTO file_delete_queue (path, attempts, last_error)
			VALUES ($1, 0, '')
			ON CONFLICT (path) DO NOTHING`, p); err != nil {
			return result, err
		}
	}

	// ② 先删审计行，解除 admin_audit 的 NO ACTION FK（Q4/D4）。
	if _, err := tx.Exec(ctx, `
		DELETE FROM admin_audit WHERE admin_id = $1 OR target_id = $1`, targetID); err != nil {
		return result, err
	}
	// ③ 房主房间软解散（历史加密消息保留供核查）。
	if _, err := tx.Exec(ctx, `
		UPDATE rooms SET status='dissolved', dissolved_at=now(), owner_id=NULL
		 WHERE owner_id = $1`, targetID); err != nil {
		return result, err
	}
	// ④ 硬删该账号全部私聊消息（双方）；房间消息保留（sender_id 置 NULL）。
	if _, err := tx.Exec(ctx, `
		DELETE FROM messages
		 WHERE conversation_type='direct' AND (sender_id = $1 OR peer_id = $1)`, targetID); err != nil {
		return result, err
	}
	// ⑤ 删账号（CASCADE 其余关系表）。
	tag, err := tx.Exec(ctx, `DELETE FROM accounts WHERE id = $1`, targetID)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() == 0 {
		return result, ErrNotFound
	}
	// ⑥ 审计行 admin_id = target_id = 操作管理员，不引用被删账号。
	if err := insertAuditTx(ctx, tx, operatorID, &operatorID, "hard_delete", reason,
		fmt.Sprintf(`{"deleted_account_id":%d,"username_len":%d}`,
			targetID, len([]rune(target.Username)))); err != nil {
		return result, err
	}
	if err := tx.Commit(ctx); err != nil {
		return HardDeleteResult{}, err
	}
	result.ObjectPaths = paths
	return result, nil
}

// AuditRow 是操作日志一行。
type AuditRow struct {
	ID        int64
	AdminID   int64
	TargetID  *int64
	Action    string
	Note      string
	Detail    string
	CreatedAt time.Time
}

// AuditFilter 是操作日志筛选条件。
type AuditFilter struct {
	Action string
	Actor  int64
	Page   int
	Limit  int
}

// ListAudit 分页列出操作日志（detail 只读展示，绝不含原文）。
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]AuditRow, int, error) {
	out := make([]AuditRow, 0)
	if s == nil || s.pool == nil {
		return out, 0, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	page := f.Page
	if page < 1 {
		page = 1
	}
	where := []string{"TRUE"}
	args := make([]any, 0, 5)
	if f.Action != "" {
		args = append(args, f.Action)
		where = append(where, "action = $"+itoa(len(args)))
	}
	if f.Actor > 0 {
		args = append(args, f.Actor)
		where = append(where, "admin_id = $"+itoa(len(args)))
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM admin_audit WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, (page-1)*limit)
	rows, err := s.pool.Query(ctx, `
		SELECT id, admin_id, target_id, action, note, detail, created_at
		  FROM admin_audit WHERE `+clause+`
		 ORDER BY created_at DESC, id DESC
		 LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a AuditRow
		if err := rows.Scan(&a.ID, &a.AdminID, &a.TargetID, &a.Action,
			&a.Note, &a.Detail, &a.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// RoomDissolveAudit 供房间解散 / 转让 / 移除成员写审计（可选 target_id）。
func (s *Store) RoomDissolveAudit(ctx context.Context, operatorID, roomID int64, action string) error {
	return s.InsertAudit(ctx, operatorID, nil, action, "",
		fmt.Sprintf(`{"room_id":%d}`, roomID))
}
