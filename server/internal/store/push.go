package store

import (
	"context"
	"fmt"
)

// PushSubscription 是一条 Web Push 订阅（v0.14.0，迁移 0017）。
//
// Endpoint / P256DH / Auth 三者都由浏览器在 subscribe() 时给出：
//   - Endpoint 是推送服务的一次性投递地址（含厂商签发的路径凭据，
//     所以它本身就是一条 secret，绝不写进日志或审计）；
//   - P256DH 是设备侧的 ECDH 公钥（65 字节未压缩点，base64url）；
//   - Auth 是 16 字节认证密钥（base64url）。
//
// 后两者用来把消息体加密成「只有这台设备能解」的 aes128gcm 记录。
type PushSubscription struct {
	ID        int64
	AccountID int64
	Endpoint  string
	P256DH    string
	Auth      string
	DeviceKey string
}

// PushSubInput 是订阅上报的入参（已由 handler 校验长度与非空）。
type PushSubInput struct {
	Endpoint  string
	P256DH    string
	Auth      string
	DeviceKey string
	UserAgent string
}

// UpsertPushSubscription 登记 / 刷新一条订阅。
//
// ON CONFLICT 里连 account_id 一起覆盖：endpoint 属于「这个浏览器」而不是
// 「这个账号」，同一个人换账号登录时必须把订阅交给新账号，否则前一个账号
// 会继续收到后一个账号的通知 —— 这是最容易被忽略的隐私泄漏。
// 同时把 fail_count 归零：能重新上报说明这条订阅又活着了。
func (s *Store) UpsertPushSubscription(ctx context.Context, accountID int64, in PushSubInput) error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("database not configured")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO push_subscriptions (account_id, endpoint, p256dh, auth, device_key, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (endpoint) DO UPDATE
		   SET account_id = EXCLUDED.account_id,
		       p256dh     = EXCLUDED.p256dh,
		       auth       = EXCLUDED.auth,
		       device_key = EXCLUDED.device_key,
		       user_agent = EXCLUDED.user_agent,
		       fail_count = 0,
		       updated_at = now()`,
		accountID, in.Endpoint, in.P256DH, in.Auth, in.DeviceKey, in.UserAgent)
	if err != nil {
		return fmt.Errorf("upsert push subscription: %w", err)
	}
	return nil
}

// DeletePushSubscription 摘掉「我自己」的某条订阅。
//
// 带 account_id 条件：endpoint 是不可猜的，但没必要给越权删除留口子。
func (s *Store) DeletePushSubscription(ctx context.Context, accountID int64, endpoint string) error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("database not configured")
	}
	_, err := s.pool.Exec(ctx,
		`DELETE FROM push_subscriptions WHERE account_id = $1 AND endpoint = $2`,
		accountID, endpoint)
	if err != nil {
		return fmt.Errorf("delete push subscription: %w", err)
	}
	return nil
}

// ListPushSubscriptionsByAccounts 取一批账号的全部订阅。
//
// 房间消息要发给 N 个人，逐账号查会变成 N 次往返；这里用 = ANY($1) 一次拿完。
func (s *Store) ListPushSubscriptionsByAccounts(ctx context.Context, accountIDs []int64) ([]PushSubscription, error) {
	if s == nil || s.pool == nil || len(accountIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, endpoint, p256dh, auth, device_key
		  FROM push_subscriptions
		 WHERE account_id = ANY($1)
		 ORDER BY id`, accountIDs)
	if err != nil {
		return nil, fmt.Errorf("list push subscriptions: %w", err)
	}
	defer rows.Close()
	out := make([]PushSubscription, 0, len(accountIDs))
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.ID, &p.AccountID, &p.Endpoint, &p.P256DH, &p.Auth, &p.DeviceKey); err != nil {
			return nil, fmt.Errorf("scan push subscription: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPushSubscriptionPage 按 id 升序取一页**全体**订阅（v0.44.0 发版播报用）。
//
// 为什么是「按 id 游标分页」而不是一次 SELECT 全表：
//   - 订阅可能有几千条，一次全拿进内存没有必要，而且之后每一批都要重新遍历；
//   - 用 OFFSET 分页会在「边发边删」（410 会删行）时跳过记录 —— 游标是
//     `id > afterID`，删掉的都是已经落在游标之前的行，不会让后面的行往前挪。
//
// afterID 传 0 表示从头开始。返回空切片表示取完了。
func (s *Store) ListPushSubscriptionPage(ctx context.Context, afterID int64, limit int) ([]PushSubscription, error) {
	if s == nil || s.pool == nil {
		return nil, fmt.Errorf("database not configured")
	}
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, endpoint, p256dh, auth, device_key
		  FROM push_subscriptions
		 WHERE id > $1
		 ORDER BY id
		 LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list push subscription page: %w", err)
	}
	defer rows.Close()
	out := make([]PushSubscription, 0, limit)
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.ID, &p.AccountID, &p.Endpoint, &p.P256DH, &p.Auth, &p.DeviceKey); err != nil {
			return nil, fmt.Errorf("scan push subscription: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CountPushSubscriptions 返回该账号的订阅数（设置页显示「本机已开启」用）。
func (s *Store) CountPushSubscriptions(ctx context.Context, accountID int64) (int, error) {
	if s == nil || s.pool == nil {
		return 0, fmt.Errorf("database not configured")
	}
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM push_subscriptions WHERE account_id = $1`, accountID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count push subscriptions: %w", err)
	}
	return n, nil
}

// TouchPushSubscription 记录一次投递结果。
//
// 失败不清零、成功清零：只有 404/410 才是「订阅已失效」，其余错误
// （超时、推送服务 5xx）重试几次可能就好了，不该一失败就删订阅。
func (s *Store) TouchPushSubscription(ctx context.Context, id int64, ok bool) error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("database not configured")
	}
	var err error
	if ok {
		_, err = s.pool.Exec(ctx, `
			UPDATE push_subscriptions SET last_ok_at = now(), fail_count = 0 WHERE id = $1`, id)
	} else {
		_, err = s.pool.Exec(ctx, `
			UPDATE push_subscriptions SET fail_count = fail_count + 1 WHERE id = $1`, id)
	}
	if err != nil {
		return fmt.Errorf("touch push subscription: %w", err)
	}
	return nil
}

// DeletePushSubscriptionsByID 服务端侧清理（推送服务回 404/410）。
func (s *Store) DeletePushSubscriptionsByID(ctx context.Context, id int64) error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("database not configured")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM push_subscriptions WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete push subscription by id: %w", err)
	}
	return nil
}

// MutedAccountIDs 返回这批账号里把该会话设成免打扰的那些。
//
// 免打扰必须同时压掉推送：用户开免打扰的语义就是「别弹我」，
// 只压角标不压通知等于没做。
func (s *Store) MutedAccountIDs(ctx context.Context, conversationKey string, accountIDs []int64) (map[int64]bool, error) {
	out := make(map[int64]bool)
	if s == nil || s.pool == nil || conversationKey == "" || len(accountIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT account_id FROM conversation_prefs
		 WHERE conversation_key = $1 AND muted AND account_id = ANY($2)`,
		conversationKey, accountIDs)
	if err != nil {
		return nil, fmt.Errorf("list muted accounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan muted account: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
