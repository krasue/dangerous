package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 房间域业务错误。
var (
	ErrInvalidRoomName   = errors.New("invalid room name")
	ErrRoomNotFound      = errors.New("room not found")
	ErrNotRoomMember     = errors.New("not room member")
	ErrRoomFull          = errors.New("room full")
	ErrRoomDissolved     = errors.New("room dissolved")
	ErrOwnerMustTransfer = errors.New("owner must transfer")
	ErrInviteExpired     = errors.New("invitation expired")
	ErrForbidden         = errors.New("forbidden")
)

// defaultMaxMembers 是新建群的默认容量（v0.9.0 由 200 提到 2000，对齐微信大群）。
const defaultMaxMembers = 2000

// RoomRow 是 rooms 表一行。
type RoomRow struct {
	ID           int64
	Name         string
	Description  string
	AvatarObject string // 群头像对象键（rooms/<id>/<key>.jpg），空串表示没设
	// Announcement 是群公告（v0.13.0，≤500 字）。与 Description 分工：
	// description 说明「这个群是干什么的」，announcement 说「最近要通知的一件事」。
	Announcement          string
	AnnouncementUpdatedAt *time.Time
	OwnerID               *int64
	Status                string
	MaxMembers            int
	MemberCount           int
	// HomeNode 是这个群的归属节点（v0.28.0）。只有它可以改群资料 / 加人踢人 / 解散；
	// 其余节点持有只读副本（见 store/room_directory.go）。
	HomeNode    int16
	CreatedAt   time.Time
	DissolvedAt *time.Time
}

// RoomMemberRow 是房间成员一行（含公开账号）。
type RoomMemberRow struct {
	Account  PublicAccount
	Role     string
	JoinedAt time.Time
}

// RoomInvitationRow 是房间邀请一行。
type RoomInvitationRow struct {
	ID        int64
	RoomID    int64
	InviterID int64
	InviteeID int64
	Status    string
	CreatedAt time.Time
	ExpiresAt time.Time
	HandledAt *time.Time
	// HomeNode 是这条邀请的归属节点（= 房间的归属节点，v0.30.0）。
	// 镜像节点上读到它就知道「这条得转发给谁执行」。
	HomeNode int16
}

// GetRoomInvitation 按 id 读一条邀请（含归属节点）。
//
// 单独加这个而不是复用 ListRoomInvitations：镜像节点处理接受/拒绝时手里只有
// 邀请 id，而列表接口是按账号查的 —— 为了拿一条记录去拉整个收件箱，
// 既慢又会因为收件箱里恰好没有它（比如已被处理）而误判成「不存在」。
func (s *Store) GetRoomInvitation(ctx context.Context, id int64) (RoomInvitationRow, error) {
	var row RoomInvitationRow
	if s == nil || s.pool == nil {
		return row, ErrDisabled
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, room_id, inviter_id, invitee_id, status, created_at, expires_at, handled_at, home_node
		  FROM room_invitations WHERE id = $1`, id).
		Scan(&row.ID, &row.RoomID, &row.InviterID, &row.InviteeID, &row.Status,
			&row.CreatedAt, &row.ExpiresAt, &row.HandledAt, &row.HomeNode)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("get room invitation %d: %w", id, err)
	}
	return row, nil
}

// CreateRoom 创建持久房间（无 60s 回收），房主自动成为 owner 成员。
//
// 🔴 房间号是**全局 ID**：`(node_id << 43) | local_seq`（v0.28.0 起）。
// v0.28.0 之前 rooms.id 是纯自增 —— n0 的第 5 个群和 n1 的第 5 个群都叫 5，
// 而跨节点复制靠 id 认房间，撞号就是「两个不相干的群被当成同一个」。
// n0 的节点号是 0，`0<<43 | seq == seq`，所以既有房间不用改、行为也不变。
func (s *Store) CreateRoom(ctx context.Context, ownerID int64, name string, maxMembers int, homeNode int16) (RoomRow, error) {
	var r RoomRow
	if s == nil || s.pool == nil {
		return r, ErrRoomNotFound
	}
	if maxMembers <= 0 {
		maxMembers = defaultMaxMembers
	}
	if homeNode < 0 {
		homeNode = 0
	}
	if homeNode > 1023 {
		homeNode = 1023
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return r, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// $1 既是「左移用的节点号」也是 home_node 列的值，$5 传的是同一个数：
	// 少一个参数位就少一处可能写错的地方（曾经把 id 里的节点号和列里的写成两个值）。
	err = tx.QueryRow(ctx, `
		INSERT INTO rooms (id, name, owner_id, status, max_members, home_node)
		VALUES (($1::bigint << 43) | nextval('rooms_id_seq'), $2, $3, 'active', $4, $5)
		RETURNING id, name, description, avatar_object, announcement, announcement_updated_at,
		          owner_id, status, max_members, home_node, created_at, dissolved_at`,
		homeNode, name, ownerID, maxMembers, homeNode,
	).Scan(&r.ID, &r.Name, &r.Description, &r.AvatarObject, &r.Announcement,
		&r.AnnouncementUpdatedAt, &r.OwnerID, &r.Status,
		&r.MaxMembers, &r.HomeNode, &r.CreatedAt, &r.DissolvedAt)
	if err != nil {
		return r, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO room_members (room_id, account_id, role) VALUES ($1,$2,'owner')`,
		r.ID, ownerID); err != nil {
		return r, err
	}
	if err := tx.Commit(ctx); err != nil {
		return r, err
	}
	r.MemberCount = 1
	return r, nil
}

// GetRoom 按 ID 查房间（含已解散，供成员校验）。
func (s *Store) GetRoom(ctx context.Context, roomID int64) (RoomRow, error) {
	var r RoomRow
	if s == nil || s.pool == nil {
		return r, ErrRoomNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT r.id, r.name, r.description, r.avatar_object, r.announcement,
		       r.announcement_updated_at, r.owner_id, r.status, r.max_members,
		       (SELECT count(*) FROM room_members rm WHERE rm.room_id = r.id AND rm.left_at IS NULL),
		       r.home_node, r.created_at, r.dissolved_at
		  FROM rooms r WHERE r.id = $1`, roomID,
	).Scan(&r.ID, &r.Name, &r.Description, &r.AvatarObject, &r.Announcement,
		&r.AnnouncementUpdatedAt, &r.OwnerID, &r.Status, &r.MaxMembers,
		&r.MemberCount, &r.HomeNode, &r.CreatedAt, &r.DissolvedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrRoomNotFound
	}
	return r, err
}

// ListRooms 列出账号加入的未解散房间。
func (s *Store) ListRooms(ctx context.Context, accountID int64) ([]RoomRow, error) {
	out := make([]RoomRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.name, r.description, r.avatar_object, r.announcement,
		       r.announcement_updated_at, r.owner_id, r.status, r.max_members,
		       (SELECT count(*) FROM room_members rm WHERE rm.room_id = r.id AND rm.left_at IS NULL),
		       r.home_node, r.created_at, r.dissolved_at
		  FROM rooms r
		  JOIN room_members me ON me.room_id = r.id AND me.account_id = $1 AND me.left_at IS NULL
		 WHERE r.status = 'active'
		 ORDER BY r.created_at DESC LIMIT 100`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r RoomRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.AvatarObject, &r.Announcement,
			&r.AnnouncementUpdatedAt, &r.OwnerID, &r.Status,
			&r.MaxMembers, &r.MemberCount, &r.HomeNode, &r.CreatedAt, &r.DissolvedAt); err != nil {
			return nil, fmt.Errorf("scan room: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// IsRoomMember 判断账号是否房间活跃成员（left_at IS NULL）。
func (s *Store) IsRoomMember(ctx context.Context, roomID, accountID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM room_members
		 WHERE room_id = $1 AND account_id = $2 AND left_at IS NULL)`,
		roomID, accountID).Scan(&ok)
	return ok, err
}

// RoomMemberRole 返回成员角色；非成员返回空串。
func (s *Store) RoomMemberRole(ctx context.Context, roomID, accountID int64) (string, error) {
	if s == nil || s.pool == nil {
		return "", nil
	}
	var role string
	err := s.pool.QueryRow(ctx, `
		SELECT role FROM room_members
		 WHERE room_id = $1 AND account_id = $2 AND left_at IS NULL`,
		roomID, accountID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// ListRoomMembers 列出房间活跃成员（JOIN 过滤软删账号，关系保留）。
func (s *Store) ListRoomMembers(ctx context.Context, roomID int64) ([]RoomMemberRow, error) {
	out := make([]RoomMemberRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+publicAccountColumnsAliased("a")+`, rm.role, rm.joined_at
		  FROM room_members rm
		  JOIN accounts a ON a.id = rm.account_id
		 WHERE rm.room_id = $1 AND rm.left_at IS NULL
		   AND a.account_status = 'active' AND a.deleted_at IS NULL
		 ORDER BY rm.joined_at ASC`, roomID)
	if err != nil {
		return nil, fmt.Errorf("list room members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m RoomMemberRow
		if err := rows.Scan(appendScan(scanPublicAccount(&m.Account), &m.Role, &m.JoinedAt)...); err != nil {
			return nil, fmt.Errorf("scan room member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListRoomMemberIDs 返回房间活跃成员 ID（消息送达行用）。
func (s *Store) ListRoomMemberIDs(ctx context.Context, roomID int64) ([]int64, error) {
	out := make([]int64, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rm.account_id FROM room_members rm
		  JOIN accounts a ON a.id = rm.account_id
		 WHERE rm.room_id = $1 AND rm.left_at IS NULL
		   AND a.account_status = 'active' AND a.deleted_at IS NULL`, roomID)
	if err != nil {
		return nil, fmt.Errorf("list room member ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CreateRoomInvitations 批量邀请自己的好友；返回成功创建的邀请 ID 与跳过的目标 ID。
// 非好友 / 软删 / 已是成员 / 已有 pending / 满员一律跳过，不泄露原因。
func (s *Store) CreateRoomInvitations(ctx context.Context, roomID, inviterID int64, inviteeIDs []int64) ([]int64, []int64, error) {
	created := make([]int64, 0)
	skipped := make([]int64, 0)
	if s == nil || s.pool == nil || len(inviteeIDs) == 0 {
		return created, skipped, nil
	}
	room, err := s.GetRoom(ctx, roomID)
	if err != nil {
		return created, skipped, err
	}
	if room.Status != "active" {
		return created, skipped, ErrRoomDissolved
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return created, skipped, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, inviteeID := range inviteeIDs {
		if inviteeID == inviterID {
			skipped = append(skipped, inviteeID)
			continue
		}
		friend, err := s.AreFriends(ctx, inviterID, inviteeID)
		if err != nil {
			return created, skipped, err
		}
		if _, err := s.GetActiveAccountByID(ctx, inviteeID); err != nil || !friend {
			// 非好友 / 软删 / 待审批 / 禁用一律跳过，不泄露原因（防枚举）。
			skipped = append(skipped, inviteeID)
			continue
		}
		var id int64
		// v0.30.0：home_node 取**房间的**归属，不是「我住在哪」。
		// 镜像节点转发过来的邀请，创建者在镜像上，但这条邀请仍然归归属节点管 ——
		// 接受的落点（room_members）只在那里权威。
		err = tx.QueryRow(ctx, `
			INSERT INTO room_invitations (room_id, inviter_id, invitee_id, status, home_node)
			VALUES ($1,$2,$3,'pending',$4)
			ON CONFLICT (room_id, invitee_id) WHERE status = 'pending' DO NOTHING
			RETURNING id`, roomID, inviterID, inviteeID, room.HomeNode).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			skipped = append(skipped, inviteeID)
			continue
		}
		if err != nil {
			return created, skipped, err
		}
		created = append(created, id)
	}
	if err := tx.Commit(ctx); err != nil {
		return created, skipped, err
	}
	return created, skipped, nil
}

// ListRoomInvitations 列出收到 / 发出的邀请（过滤软删账号）。
func (s *Store) ListRoomInvitations(ctx context.Context, accountID int64, box string) ([]RoomInvitationRow, error) {
	out := make([]RoomInvitationRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	column := "invitee_id"
	if box == "outbox" {
		column = "inviter_id"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ri.id, ri.room_id, ri.inviter_id, ri.invitee_id, ri.status,
		       ri.created_at, ri.expires_at, ri.handled_at
		  FROM room_invitations ri
		  JOIN accounts a ON a.id = ri.inviter_id AND a.deleted_at IS NULL
		  JOIN accounts b ON b.id = ri.invitee_id AND b.deleted_at IS NULL
		 WHERE ri.`+column+` = $1
		 ORDER BY ri.created_at DESC LIMIT 200`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list room invitations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it RoomInvitationRow
		if err := rows.Scan(&it.ID, &it.RoomID, &it.InviterID, &it.InviteeID,
			&it.Status, &it.CreatedAt, &it.ExpiresAt, &it.HandledAt); err != nil {
			return nil, fmt.Errorf("scan room invitation: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AcceptRoomInvitation 同意邀请：校验 7 天过期 / 满员，加入成员（joined_at=now 为补推下界）。
func (s *Store) AcceptRoomInvitation(ctx context.Context, invitationID, accountID int64) (time.Time, error) {
	if s == nil || s.pool == nil {
		return time.Time{}, ErrInviteExpired
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var roomID int64
	var status string
	var expiresAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT room_id, status, expires_at FROM room_invitations
		 WHERE id = $1 AND invitee_id = $2 FOR UPDATE`, invitationID, accountID,
	).Scan(&roomID, &status, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrAlreadyHandled
	}
	if err != nil {
		return time.Time{}, err
	}
	if status != "pending" {
		return time.Time{}, ErrAlreadyHandled
	}
	if !expiresAt.After(time.Now()) {
		_, _ = tx.Exec(ctx, `UPDATE room_invitations SET status='expired' WHERE id=$1`, invitationID)
		_ = tx.Commit(ctx)
		return time.Time{}, ErrInviteExpired
	}
	room, err := s.GetRoom(ctx, roomID)
	if err != nil || room.Status != "active" {
		return time.Time{}, ErrRoomDissolved
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM room_members WHERE room_id=$1 AND left_at IS NULL`, roomID).Scan(&count); err != nil {
		return time.Time{}, err
	}
	if count >= room.MaxMembers {
		return time.Time{}, ErrRoomFull
	}
	var joinedAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO room_members (room_id, account_id, role, joined_at)
		VALUES ($1,$2,'member',now())
		ON CONFLICT (room_id, account_id) DO UPDATE
		   SET left_at = NULL, joined_at = now(), role = 'member'
		RETURNING joined_at`, roomID, accountID).Scan(&joinedAt)
	if err != nil {
		return time.Time{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE room_invitations SET status='accepted', handled_at=now() WHERE id=$1`, invitationID); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, err
	}
	return joinedAt, nil
}

// DeleteReplicatedInvitation 删掉一条**复制来的**待处理邀请（v0.30.0）。
//
// 用在「镜像节点上刚接受/拒绝了、归属节点已经执行完」那一刻：本地这份快照
// 此刻已经过时，留着它用户会看到邀请还在列表里、还能再点一次（点第二次会拿到
// already_handled，但那是把一次成功的操作做成了一条报错）。
//
// `home_node <> self` 是硬条件：这个函数只能删副本，绝不允许被拿来删掉本节点
// 自己的邀请 —— 那等于绕过了 accept/reject 的状态机。
func (s *Store) DeleteReplicatedInvitation(ctx context.Context, id int64, self int16) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM room_invitations
		 WHERE id = $1 AND status = 'pending' AND home_node <> $2`, id, self)
	if err != nil {
		return 0, fmt.Errorf("delete replicated invitation %d: %w", id, err)
	}
	return tag.RowsAffected(), nil
}

// RejectRoomInvitation 拒绝邀请。
func (s *Store) RejectRoomInvitation(ctx context.Context, invitationID, accountID int64) error {
	if s == nil || s.pool == nil {
		return ErrAlreadyHandled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE room_invitations SET status='rejected', handled_at=now()
		 WHERE id=$1 AND invitee_id=$2 AND status='pending'`, invitationID, accountID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyHandled
	}
	return nil
}

// LeaveRoom 退出房间；房主必须先转让，否则 ErrOwnerMustTransfer。
func (s *Store) LeaveRoom(ctx context.Context, roomID, accountID int64) error {
	if s == nil || s.pool == nil {
		return ErrNotRoomMember
	}
	room, err := s.GetRoom(ctx, roomID)
	if err != nil {
		return err
	}
	if room.OwnerID != nil && *room.OwnerID == accountID {
		return ErrOwnerMustTransfer
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE room_members SET left_at=now()
		 WHERE room_id=$1 AND account_id=$2 AND left_at IS NULL`, roomID, accountID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotRoomMember
	}
	return nil
}

// RemoveRoomMember 移除成员（房主 / 房管 / 站点管理员）。
//
// v0.9.0 权限收口：目标角色为 admin 时，仅房主或站点管理员可移除（房管不得互踢）。
// 判定写在 SQL 的 WHERE 里，避免「接口层判过、存储层又放行」的双层不一致；
// 房主自身（role='owner'）任何情况下都不可被移除，需先转让。
func (s *Store) RemoveRoomMember(ctx context.Context, roomID, actorID, targetID int64, siteAdmin bool) error {
	if s == nil || s.pool == nil {
		return ErrNotRoomMember
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE room_members t SET left_at=now()
		 WHERE t.room_id=$1 AND t.account_id=$2 AND t.left_at IS NULL
		   AND t.role <> 'owner'
		   AND (t.role <> 'admin' OR $4 OR EXISTS (
		         SELECT 1 FROM rooms r WHERE r.id=$1 AND r.owner_id=$3))`,
		roomID, targetID, actorID, siteAdmin)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotRoomMember
	}
	return nil
}

// TransferRoom 转让房主（P1，单事务改 rooms.owner_id 与两名成员角色）。
func (s *Store) TransferRoom(ctx context.Context, roomID, ownerID, targetID int64) error {
	if s == nil || s.pool == nil {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var current *int64
	if err := tx.QueryRow(ctx, `SELECT owner_id FROM rooms WHERE id=$1 FOR UPDATE`, roomID).Scan(&current); err != nil {
		return err
	}
	if current == nil || *current != ownerID {
		return ErrForbidden
	}
	var member bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM room_members
		 WHERE room_id=$1 AND account_id=$2 AND left_at IS NULL)`, roomID, targetID).Scan(&member); err != nil {
		return err
	}
	if !member {
		return ErrNotRoomMember
	}
	if _, err := tx.Exec(ctx, `UPDATE rooms SET owner_id=$1 WHERE id=$2`, targetID, roomID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE room_members SET role='member' WHERE room_id=$1 AND account_id=$2`, roomID, ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE room_members SET role='owner' WHERE room_id=$1 AND account_id=$2`, roomID, targetID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DissolveRoom 软解散：status='dissolved'，历史加密消息保留供管理核查。
// 仅用于站点管理员通道；房主通道走 DissolveRoomAsOwner（带 owner 校验）。
func (s *Store) DissolveRoom(ctx context.Context, roomID int64) error {
	if s == nil || s.pool == nil {
		return ErrRoomNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms SET status='dissolved', dissolved_at=now()
		 WHERE id=$1 AND status='active'`, roomID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRoomNotFound
	}
	return nil
}

// DissolveRoomAsOwner 只允许房主解散（v0.9.0 权限收口）。
//
// 历史问题：handleDissolveRoom 走 roomOperatorAllowed，而该判定放行 role='admin'，
// DissolveRoom 本身零校验 ⇒ 房管可解散整个房间且不可逆。收敛方式是把 owner 条件
// 放进 UPDATE 的 WHERE，房主以外一律 0 行 → ErrForbidden。
func (s *Store) DissolveRoomAsOwner(ctx context.Context, roomID, ownerID int64) error {
	if s == nil || s.pool == nil {
		return ErrRoomNotFound
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rooms WHERE id=$1)`, roomID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrRoomNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms SET status='dissolved', dissolved_at=now()
		 WHERE id=$1 AND owner_id=$2 AND status='active'`, roomID, ownerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// 房间存在但不是房主 / 已解散 → 一律按无权限处理，不泄露房间状态。
		return ErrForbidden
	}
	return nil
}

// RenameRoom 改群名（房主 / 站点管理员）。房间名长度与敏感词在 handler 层校验，
// 这里只兜一层非空 + 长度约束，避免绕过 handler 写入脏数据。
func (s *Store) RenameRoom(ctx context.Context, roomID int64, name string) error {
	if s == nil || s.pool == nil {
		return ErrRoomNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms SET name=$2
		 WHERE id=$1 AND status='active' AND char_length($2) BETWEEN 1 AND 32`, roomID, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRoomNotFound
	}
	return nil
}

// RoomProfilePatch 是群资料增量修改：nil 表示「这一项不改」。
// 用指针而不是空串判断，是为了让「把群说明清空」和「根本不传群说明」区分开。
type RoomProfilePatch struct {
	Name         *string
	Description  *string
	Announcement *string
}

// UpdateRoomProfile 修改群名 / 群说明 / 群公告（鉴权在接口层：群主、群管理员或站点管理员）。
// 只更新 patch 里显式给出的字段，未给出的原样保留。
func (s *Store) UpdateRoomProfile(ctx context.Context, roomID int64, p RoomProfilePatch) (RoomRow, error) {
	var r RoomRow
	if s == nil || s.pool == nil {
		return r, ErrRoomNotFound
	}
	if p.Name == nil && p.Description == nil && p.Announcement == nil {
		return s.GetRoom(ctx, roomID)
	}
	// COALESCE + 参数绑定：不改的字段传 NULL，SQL 里回落原值（不做字符串拼 SQL）。
	// announcement_updated_at 只在真的改了公告时才刷新 —— 单独改群名不该让
	// 公告看起来「刚刚更新过」。
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms SET
			name        = COALESCE($2, name),
			description = COALESCE($3, description),
			announcement = COALESCE($4, announcement),
			announcement_updated_at = CASE WHEN $4::text IS NULL THEN announcement_updated_at ELSE now() END
		 WHERE id=$1 AND status='active'`, roomID, p.Name, p.Description, p.Announcement)
	if err != nil {
		return r, err
	}
	if tag.RowsAffected() == 0 {
		return r, ErrRoomNotFound
	}
	return s.GetRoom(ctx, roomID)
}

// SetRoomMemberRole 设置 / 取消群管理员（v0.13.0）。
//
// 这是 room_members.role='admin' 的第一个赋值路径 —— 在此之前该枚举值只存在于
// CHECK 约束和界面胶囊里，实际永远没人能拥有它（v0.12.x 的遗留半成品）。
//
// 只接受 admin / member：owner 的变更必须走 TransferRoom（要同时改 rooms.owner_id），
// 否则会出现「rooms.owner_id 说 A 是群主，room_members 说 B 是群主」的不一致。
// 鉴权（仅群主 / 站点管理员）在 handler 层。
func (s *Store) SetRoomMemberRole(ctx context.Context, roomID, accountID int64, role string) error {
	if s == nil || s.pool == nil {
		return ErrRoomNotFound
	}
	if role != "admin" && role != "member" {
		return ErrForbidden
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE room_members SET role = $3
		 WHERE room_id = $1 AND account_id = $2 AND left_at IS NULL AND role <> 'owner'`,
		roomID, accountID, role)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// 不是成员、已退群，或目标是群主（改群主要走转让）。
		return ErrNotRoomMember
	}
	return nil
}

// SetRoomAvatarObject 记录群头像对象键（传空串表示清除）。
// 对象本身由接口层写入对象存储，这里只管 rooms.avatar_object 这一列。
func (s *Store) SetRoomAvatarObject(ctx context.Context, roomID int64, objectKey string) error {
	if s == nil || s.pool == nil {
		return ErrRoomNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms SET avatar_object=$2 WHERE id=$1 AND status='active'`, roomID, objectKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRoomNotFound
	}
	return nil
}
