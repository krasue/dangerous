// 房间目录的跨节点复制（v0.28.0 / P4-2 第三段）。
//
// 与 accounts 目录同构：不推只拉、游标增量、摘要对账、删除靠「声明集合里没有」传播。
// 三处必须刻意写成现在这样：
//
//  1. **只有 home_node 是权威。** 非归属节点持有只读副本，供渲染 / 鉴权 / 本地投递；
//     它自己永远不改房间（改了也会被下一次同步盖掉，而用户已经看到「改成功了」）。
//  2. **成员表整份替换，不做增量。** 一个群最多 2000 人，整份几百 KB；
//     换成增量就要记「谁在第几版被踢了」，而这类账一旦错位就是「被踢的人还在收消息」。
//  3. **对账的删除是「软删」**：把副本置为 dissolved，不物理删。
//     房间被源节点硬删之后，本地还挂着它的历史消息；物理删会被 messages.room_id
//     外键拦住，或者级联删掉一大片本不该动的聊天记录。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DirectoryRoomMember 是一条房间成员（线上格式的一半，见 federation.WireRoomMember）。
type DirectoryRoomMember struct {
	AccountID int64      `json:"account_id"`
	Role      string     `json:"role"`
	JoinedAt  time.Time  `json:"joined_at"`
	LeftAt    *time.Time `json:"left_at,omitempty"`
}

// DirectoryRoomInvite 是一条**待处理**的入群邀请（v0.30.0）。
//
// 为什么邀请要跟着房间一起复制：被邀请人的账号可能住在别的节点上，
// 他在自己那台机器上登录时，必须能看见「有人邀我进群」这件事 ——
// 否则迁移到镜像节点以后，邀请就永远只有跑到归属节点才看得见（等于没有）。
//
// 只复制 status='pending' 的行：已处理（accepted/rejected）的记录是归属节点的历史，
// 镜像上留着它既没有用处，又会让目录页体积随使用年限单调增长。
// 被邀请人换到归属节点登录时，完整历史仍然在那里。
type DirectoryRoomInvite struct {
	ID        int64      `json:"id"`
	InviterID int64      `json:"inviter_id"`
	InviteeID int64      `json:"invitee_id"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	HandledAt *time.Time `json:"handled_at,omitempty"`
}

// DirectoryRoom 是一个房间 + 它的完整成员表。
//
// 成员随房间一起下发，而不是单开一个端点：成员变更一定会顶起房间的 fed_seq
// （触发器 room_members_fed_bump），所以「房间这一页」永远是自洽的一份快照。
// 两个端点会让对端在「房间拉到了、成员还没拉」的瞬间看到半个群。
type DirectoryRoom struct {
	ID                    int64                 `json:"id"`
	Name                  string                `json:"name"`
	Description           string                `json:"description"`
	AvatarObject          string                `json:"avatar_object,omitempty"`
	Announcement          string                `json:"announcement,omitempty"`
	AnnouncementUpdatedAt *time.Time            `json:"announcement_updated_at,omitempty"`
	OwnerID               *int64                `json:"owner_id,omitempty"`
	Status                string                `json:"status"`
	MaxMembers            int                   `json:"max_members"`
	HomeNode              int16                 `json:"home_node"`
	FedSeq                int64                 `json:"fed_seq"`
	CreatedAt             time.Time             `json:"created_at"`
	DissolvedAt           *time.Time            `json:"dissolved_at,omitempty"`
	Members               []DirectoryRoomMember `json:"members"`
	Invitations           []DirectoryRoomInvite `json:"invitations"`
}

// RoomDirectoryDigest 返回本节点房间目录的指纹（"行数:最大序号"），并附带最大序号。
//
// 与 DirectoryDigest 用同一个字符串格式，原因也一样：它会被写进
// federation_peers.room_digest 存盘、跨版本跨机器比较，改格式等于
// 让所有老节点的已存指纹永远对不上（表现为每轮都全量重拉，没人看得出原因）。
//
// 只统计 home_node = 自己：别的节点复制过来的副本不算「我的目录」，
// 否则 A 的变更会经 B 反弹回 A。
//
// 返回 maxSeq 是为了让声明端点能**钳住对端的游标**：对端游标比我们的
// 最大值还大（它比我们新，或我们回滚过库）时，`fed_seq > since` 永远返回空，
// 我们自己后续新建的群全部落在它游标之后 —— 而那些群在对端永远不存在。
func (s *Store) RoomDirectoryDigest(ctx context.Context, nodeID int16) (string, int64, error) {
	if s == nil || s.pool == nil {
		return "", 0, ErrDisabled
	}
	var n, maxSeq int64
	err := s.pool.QueryRow(ctx,
		`SELECT count(*), COALESCE(max(fed_seq), 0) FROM rooms WHERE home_node = $1`,
		nodeID).Scan(&n, &maxSeq)
	if err != nil {
		return "", 0, fmt.Errorf("room directory digest: %w", err)
	}
	return formatDirectoryDigest(n, maxSeq), maxSeq, nil
}

// ListDirectoryRooms 增量列出本节点自己的房间（fed_seq 升序），每页带上成员表。
func (s *Store) ListDirectoryRooms(ctx context.Context, nodeID int16, since int64, limit int) ([]DirectoryRoom, int64, bool, error) {
	if s == nil || s.pool == nil {
		return nil, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 500 {
		// 一页 500 个群 + 每个群最多 2000 个成员 = 最坏 100 万行，太大了。
		// 这里把上限压到 100：群成员是「每人一行」而账号是「每人一行但更少字段」，
		// 同样的一页体积差一个数量级。
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, description, COALESCE(avatar_object, ''), announcement,
		       announcement_updated_at, owner_id, status, max_members,
		       home_node, fed_seq, created_at, dissolved_at
		  FROM rooms
		 WHERE home_node = $1 AND fed_seq > $2
		 ORDER BY fed_seq
		 LIMIT $3`, nodeID, since, limit)
	if err != nil {
		return nil, since, false, fmt.Errorf("list rooms: %w", err)
	}
	out := make([]DirectoryRoom, 0, limit)
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var r DirectoryRoom
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.AvatarObject, &r.Announcement,
			&r.AnnouncementUpdatedAt, &r.OwnerID, &r.Status, &r.MaxMembers,
			&r.HomeNode, &r.FedSeq, &r.CreatedAt, &r.DissolvedAt); err != nil {
			rows.Close()
			return nil, since, false, fmt.Errorf("scan room: %w", err)
		}
		r.Members = []DirectoryRoomMember{}
		r.Invitations = []DirectoryRoomInvite{}
		out = append(out, r)
		ids = append(ids, r.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, since, false, fmt.Errorf("iterate rooms: %w", err)
	}

	cursor := since
	if len(out) == 0 {
		return out, cursor, false, nil
	}
	cursor = out[len(out)-1].FedSeq

	// 成员一次取完（room_id = ANY），避免 N+1 次查询。
	// 已退群的行也要带上：对端靠 left_at 判断「这个人不在了」，
	// 不下发就等于让对端永远以为他还在群里。
	mrows, err := s.pool.Query(ctx, `
		SELECT room_id, account_id, role, joined_at, left_at
		  FROM room_members
		 WHERE room_id = ANY($1::bigint[])
		 ORDER BY room_id, account_id`, ids)
	if err != nil {
		return nil, since, false, fmt.Errorf("list room members: %w", err)
	}
	defer mrows.Close()
	byRoom := make(map[int64][]DirectoryRoomMember, len(ids))
	for mrows.Next() {
		var roomID int64
		var m DirectoryRoomMember
		if err := mrows.Scan(&roomID, &m.AccountID, &m.Role, &m.JoinedAt, &m.LeftAt); err != nil {
			return nil, since, false, fmt.Errorf("scan room member: %w", err)
		}
		byRoom[roomID] = append(byRoom[roomID], m)
	}
	if err := mrows.Err(); err != nil {
		return nil, since, false, fmt.Errorf("iterate room members: %w", err)
	}
	for i := range out {
		if ms, ok := byRoom[out[i].ID]; ok {
			out[i].Members = ms
		}
	}

	// 待处理邀请同样一次取完。只取 pending：
	// 镜像节点需要的是「还能点的那几条」，历史留在归属节点。
	// 过期但还没被扫成 expired 的也一起发 —— 让被邀请人自己看到「已过期」，
	// 而不是在镜像上凭空消失（后者会被当成「邀请被人偷偷撤了」）。
	irows, err := s.pool.Query(ctx, `
		SELECT room_id, id, inviter_id, invitee_id, created_at, expires_at, handled_at
		  FROM room_invitations
		 WHERE room_id = ANY($1::bigint[]) AND status = 'pending'
		 ORDER BY room_id, created_at DESC`, ids)
	if err != nil {
		return nil, since, false, fmt.Errorf("list room invitations: %w", err)
	}
	defer irows.Close()
	invByRoom := make(map[int64][]DirectoryRoomInvite, len(ids))
	for irows.Next() {
		var roomID int64
		var inv DirectoryRoomInvite
		if err := irows.Scan(&roomID, &inv.ID, &inv.InviterID, &inv.InviteeID,
			&inv.CreatedAt, &inv.ExpiresAt, &inv.HandledAt); err != nil {
			return nil, since, false, fmt.Errorf("scan room invitation: %w", err)
		}
		invByRoom[roomID] = append(invByRoom[roomID], inv)
	}
	if err := irows.Err(); err != nil {
		return nil, since, false, fmt.Errorf("iterate room invitations: %w", err)
	}
	for i := range out {
		if invs, ok := invByRoom[out[i].ID]; ok {
			out[i].Invitations = invs
		}
	}
	return out, cursor, len(out) == limit, nil
}

// ErrRoomOwnership 表示对端送来一个不属于它的房间。
var ErrRoomOwnership = errors.New("store: 对端试图改写不属于自己的房间")

// upsertRemoteRoomSQL 只允许改「同一个归属节点」的行。
//
// 少了 `WHERE rooms.home_node = EXCLUDED.home_node`，n1 只要知道 n0 某个群的 id，
// 就能把群名改成任意内容、把 owner 换成自己人（而群主权限是踢人/解散的根）。
//
// 🔴 avatar_object / description / announcement 是 `NOT NULL DEFAULT ”`
// （0007 / 0015 建的），**不能**写 NULLIF(”)：空串是它们的合法值，
// 转成 NULL 会直接撞 23502，而故障表现是「群一个都同步不过来」，
// 日志里只有一句 null value in column。2026-11-10 真跑双节点时栽在这里。
const upsertRemoteRoomSQL = `
		INSERT INTO rooms (id, name, description, avatar_object, announcement,
		                   announcement_updated_at, owner_id, status, max_members,
		                   home_node, fed_seq, created_at, dissolved_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (id) DO UPDATE SET
			name = EXCLUDED.name,
			description = EXCLUDED.description,
			avatar_object = EXCLUDED.avatar_object,
			announcement = EXCLUDED.announcement,
			announcement_updated_at = EXCLUDED.announcement_updated_at,
			owner_id = EXCLUDED.owner_id,
			status = EXCLUDED.status,
			max_members = EXCLUDED.max_members,
			fed_seq = EXCLUDED.fed_seq,
			dissolved_at = EXCLUDED.dissolved_at
		WHERE rooms.home_node = EXCLUDED.home_node`

// replaceRoomMembersSQL 删掉「这一版成员表里没有」的行。
//
// 只作用于这个房间；房间本身的归属已经在上面校验过，能走到这里的必然是副本。
const replaceRoomMembersSQL = `
		DELETE FROM room_members rm
		 WHERE rm.room_id = $1
		   AND NOT EXISTS (
		       SELECT 1 FROM unnest($2::bigint[]) AS k(account_id)
		        WHERE k.account_id = rm.account_id)`

// upsertRoomMemberSQL 的 WHERE EXISTS 是外键兜底：成员账号还没同步到本节点时
// 直接跳过这一行，而不是让整批 23503 失败。
//
// 跳过不等于永远缺：账号目录同一个对端、同一轮里先拉完（syncPeer 里的顺序），
// 所以真正的成因只有「这个账号属于第三个节点、且那个节点还没同步过来」。
const upsertRoomMemberSQL = `
		INSERT INTO room_members (room_id, account_id, role, joined_at, left_at)
		SELECT $1, $2, $3, $4, $5
		 WHERE EXISTS (SELECT 1 FROM accounts WHERE id = $2)
		ON CONFLICT (room_id, account_id) DO UPDATE
		   SET role = EXCLUDED.role,
		       joined_at = EXCLUDED.joined_at,
		       left_at = EXCLUDED.left_at`

// replaceRoomInvitesSQL 删掉「这一版邀请集里没有」的 pending 邀请。
//
// 与成员表的区别：这里只动 pending 行。镜像节点上可能还留着本地处理过的
// accepted/rejected 记录（用户在接受后、下一轮同步前看到的那个状态），
// 那几条不该被对端的快照抹掉。
const replaceRoomInvitesSQL = `
		DELETE FROM room_invitations ri
		 WHERE ri.room_id = $1
		   AND ri.status = 'pending'
		   AND NOT EXISTS (
		       SELECT 1 FROM unnest($2::bigint[]) AS k(invite_id)
		        WHERE k.invite_id = ri.id)`

// upsertRoomInviteSQL 写一条复制来的邀请。
//
// 三处兜底，每一处都对应一种真实会发生的状态：
//   1. `WHERE EXISTS (accounts ...)`：邀请人或被邀请人的账号还没同步到本节点时
//      跳过这一行，而不是让整批撞 23503 —— 与成员表同款。
//   2. `WHERE EXISTS (rooms ... AND home_node = $7)`：只允许给「确实是这个对端的房间」
//      写邀请。少了它，知道房间号就能往别人家的群塞邀请。
//   3. `ON CONFLICT ... WHERE room_invitations.status = 'pending'`：
//      本地已经处理过（accepted/rejected）的那条，不能被一份**过期快照**
//      复活成待处理 —— 否则用户点过的邀请会自己回来，还能再点一次。
const upsertRoomInviteSQL = `
		INSERT INTO room_invitations (id, room_id, inviter_id, invitee_id, status, created_at, expires_at, home_node)
		SELECT $1, $2, $3, $4, 'pending', $5, $6, $7
		 WHERE EXISTS (SELECT 1 FROM accounts WHERE id = $3)
		   AND EXISTS (SELECT 1 FROM accounts WHERE id = $4)
		   AND EXISTS (SELECT 1 FROM rooms WHERE id = $2 AND home_node = $7)
		ON CONFLICT (id) DO UPDATE
		   SET inviter_id = EXCLUDED.inviter_id,
		       expires_at = EXCLUDED.expires_at,
		       home_node  = EXCLUDED.home_node
		 WHERE room_invitations.status = 'pending'`

// replicaGUC 是「本次事务正在写入联邦副本」的标记，只作用于当前事务。//
// 它存在的唯一理由是省掉一类无意义的写放大：room_members 的 AFTER 触发器
// 每次变更都会 UPDATE 一次父房间的 fed_seq，而复制一个 2000 人的群会写 2000 行成员
// —— 2000 次对同一行的 UPDATE 纯属自伤，且副本的 fed_seq 永远不会被读取。
//
// 用 SET LOCAL 而不是关触发器（session_replication_role 需要超级用户），
// 也不需要知道本节点号：只看「这次写入是不是复制来的」。
const replicaGUC = "dangerous.fed_replica"

// UpsertRemoteRoom 把对端的一个房间写成本地只读副本（含整份成员表）。
//
// 返回本次实际写入的成员行数与被跳过的成员数（账号还没同步过来）。
func (s *Store) UpsertRemoteRoom(ctx context.Context, peerNode int16, r DirectoryRoom) (int, int, error) {
	if r.HomeNode != peerNode {
		// 先判归属再判库：这是请求方的错误，与「本地有没有连库」无关。
		// 反过来的话，无库模式下越权写入会返回 ErrDisabled（服务端故障），
		// 调用方就不会把它记成安全事件。
		return 0, 0, ErrRoomOwnership
	}
	if s == nil || s.pool == nil {
		return 0, 0, ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 必须在写 room_members 之前设：触发器在语句执行时就读它。
	// 事务结束自动失效，不会污染连接池里的下一次使用。
	if _, err := tx.Exec(ctx, "SET LOCAL "+replicaGUC+" = 'on'"); err != nil {
		return 0, 0, fmt.Errorf("mark replica write: %w", err)
	}

	if _, err := tx.Exec(ctx, upsertRemoteRoomSQL,
		r.ID, r.Name, r.Description, r.AvatarObject, r.Announcement,
		r.AnnouncementUpdatedAt, r.OwnerID, r.Status, r.MaxMembers,
		r.HomeNode, r.FedSeq, r.CreatedAt, r.DissolvedAt); err != nil {
		return 0, 0, fmt.Errorf("upsert remote room %d: %w", r.ID, err)
	}
	// 房间行没写进去（归属不匹配 → ON CONFLICT 的 WHERE 挡掉），成员表也不该动。
	// 判据：这个 id 在本地仍然不是该对端的房间。
	var owner int16
	if err := tx.QueryRow(ctx, `SELECT home_node FROM rooms WHERE id = $1`, r.ID).Scan(&owner); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("read room owner: %w", err)
	}
	if owner != peerNode {
		return 0, 0, nil
	}

	// 🔴 Members 为 nil（对端没告诉我们成员表）时**一个字都不要动**。
	// 空切片才是「这个群确实一个人都没有」，两者在 Go 里是不同的值，
	// 但混为一谈的后果极重：一个字段缺失的旧版对端同步一轮，
	// 所有群的成员表被整份删掉 —— 群里的人全部失去收发权限，
	// 而日志里一行都没有（DELETE 成功、upsert 循环 0 次，看起来一切正常）。
	if r.Members == nil {
		// 成员表没给 —— 但邀请表可能是给了的（两者在协议上是独立字段）。
		// 所以这里不能直接 commit 走人，仍要过一遍邀请。
		if err := applyRoomInvites(ctx, tx, r); err != nil {
			return 0, 0, err
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, 0, fmt.Errorf("commit remote room %d: %w", r.ID, err)
		}
		return 0, 0, nil
	}

	ids := make([]int64, 0, len(r.Members))
	for _, m := range r.Members {
		ids = append(ids, m.AccountID)
	}
	if _, err := tx.Exec(ctx, replaceRoomMembersSQL, r.ID, ids); err != nil {
		return 0, 0, fmt.Errorf("replace room members %d: %w", r.ID, err)
	}
	applied, skipped := 0, 0
	for _, m := range r.Members {
		tag, err := tx.Exec(ctx, upsertRoomMemberSQL,
			r.ID, m.AccountID, m.Role, m.JoinedAt, m.LeftAt)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert room member %d/%d: %w", r.ID, m.AccountID, err)
		}
		if tag.RowsAffected() == 0 {
			skipped++
			continue
		}
		applied++
	}
	if err := applyRoomInvites(ctx, tx, r); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit remote room %d: %w", r.ID, err)
	}
	return applied, skipped, nil
}

// applyRoomInvites 把对端这一个房间的 pending 邀请集写到本地（同事务）。
//
// 🔴 `r.Invitations == nil`（对端是本版之前的版本，压根没这个字段）时**一个字都不动**：
// 一个字段缺失的旧版对端同步一轮，所有群的待处理邀请就会在镜像上集体消失 ——
// 用户看到的现象是「刚才还提示我进群，现在邀请没了」，而服务端没有任何报错。
// 空切片才表示「这个群确实没有待处理邀请」，那时才允许清空。
func applyRoomInvites(ctx context.Context, tx pgx.Tx, r DirectoryRoom) error {
	if r.Invitations == nil {
		return nil
	}
	ids := make([]int64, 0, len(r.Invitations))
	for _, inv := range r.Invitations {
		ids = append(ids, inv.ID)
	}
	if _, err := tx.Exec(ctx, replaceRoomInvitesSQL, r.ID, ids); err != nil {
		return fmt.Errorf("replace room invites %d: %w", r.ID, err)
	}
	for _, inv := range r.Invitations {
		// 逐个写而不是批量：被邀请人的账号可能还没同步过来（外键兜底会跳过这一行），
		// 批量插入时一行失败会让整批回滚，而跳过一行只影响一个人、下一轮就补上。
		if _, err := tx.Exec(ctx, upsertRoomInviteSQL,
			inv.ID, r.ID, inv.InviterID, inv.InviteeID,
			inv.CreatedAt, inv.ExpiresAt, r.HomeNode); err != nil {
			return fmt.Errorf("upsert room invite %d: %w", inv.ID, err)
		}
	}
	return nil
}

// DemoteMissingRemoteRooms 把对端这一轮没有声明的副本置为已解散。
//
// keepIDs 必须是**翻完所有页**累积的完整集合（与账号对账同款约束）。
// 用半份集合调它 = 把一堆正常的群标注成「已解散」，群里的人下一次发消息就收到
// 「聊天群已解散」，而日志里只有一行「对端已无这些房间」。
//
// 为什么是软删：本地还挂着这些群的历史消息，物理删要么被外键拦住，
// 要么要级联删掉一大片别人的聊天记录。软删可逆，出错了能捞回来。
func (s *Store) DemoteMissingRemoteRooms(ctx context.Context, peerNode int16, keepIDs []int64) (int64, error) {
	if peerNode < 0 {
		return 0, nil // 负数不是节点号（0 是合法的，见 P1 那四个 bug）
	}
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rooms
		   SET status = 'dissolved',
		       dissolved_at = COALESCE(dissolved_at, now())
		 WHERE home_node = $1
		   AND status = 'active'
		   AND NOT (id = ANY($2::bigint[]))`, peerNode, keepIDs)
	if err != nil {
		return 0, fmt.Errorf("demote missing remote rooms: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PeerRoomState 是房间目录的同步进度（与账号目录的 PeerSyncState 分开取）。
type PeerRoomState struct {
	Cursor int64
	Digest string
}

// GetPeerRoomState 读房间目录的进度。没有记录返回零值（首次同步的正常状态）。
func (s *Store) GetPeerRoomState(ctx context.Context, nodeID int16) (PeerRoomState, error) {
	var st PeerRoomState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT room_cursor, room_digest FROM federation_peers WHERE node_id = $1`,
		nodeID).Scan(&st.Cursor, &st.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerRoomState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("get peer room state %d: %w", nodeID, err)
	}
	return st, nil
}

// SavePeerRoomProgress 推进房间目录游标。
//
// 单独一条语句、单独两列：房间同步失败不该把账号目录的游标一起冻住
// （那会让「登录不了」变成一个由群同步引起的故障）。
func (s *Store) SavePeerRoomProgress(ctx context.Context, nodeID int16, cursor int64, digest string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, room_cursor, room_digest)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id) DO UPDATE
		   SET room_cursor = EXCLUDED.room_cursor,
		       room_digest = EXCLUDED.room_digest,
		       updated_at = now()`, nodeID, cursor, digest)
	if err != nil {
		return fmt.Errorf("save peer room progress %d: %w", nodeID, err)
	}
	return nil
}
