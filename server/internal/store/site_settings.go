package store

import (
	"context"
	"fmt"
	"time"
)

// SiteFiling 是站点备案信息（v0.21.0，迁移 0020）。
//
// 这三个字段都**面向公众**：登录页要在未登录状态下把它们显示出来。
// 因此这张表里绝不能再放任何内部标识、联系方式或统计值。
type SiteFiling struct {
	// ICPText 形如「沪ICP备12345678号-1」；空串表示未配置。
	ICPText string
	// PoliceText 形如「沪公网安备 31011502001234号」；空串表示未配置。
	PoliceText string
	// PoliceCode 是从 PoliceText 里抽出的纯数字备案号，拼公安查询链接用。
	PoliceCode string
	UpdatedAt  time.Time
}

// GetSiteFiling 读取单行站点备案配置。
//
// 无 DB 运行模式（nil Store）返回零值 + nil：调用方据此当作「未配置」，
// 前端就不渲染备案行，与「管理员还没填」表现一致。
func (s *Store) GetSiteFiling(ctx context.Context) (SiteFiling, error) {
	var f SiteFiling
	if s == nil || s.pool == nil {
		return f, nil
	}
	err := s.pool.QueryRow(ctx, `
		SELECT icp_text, police_text, police_code, updated_at
		  FROM site_settings WHERE id = 1`).
		Scan(&f.ICPText, &f.PoliceText, &f.PoliceCode, &f.UpdatedAt)
	if err != nil {
		// 表不存在（迁移未跑）/ 行缺失 都按「未配置」处理，不让登录页 500。
		return SiteFiling{}, nil
	}
	return f, nil
}

// UpdateSiteFiling 覆盖写入备案配置，返回落库后的结果。
//
// 用 upsert 而不是纯 UPDATE：万一 seed 行被误删，这里能自愈，
// 不让「后台点保存报错、前端还是空」这种死结出现。
func (s *Store) UpdateSiteFiling(ctx context.Context, icpText, policeText, policeCode string, adminID int64) (SiteFiling, error) {
	var f SiteFiling
	if s == nil || s.pool == nil {
		return f, fmt.Errorf("database not configured")
	}
	var by *int64
	if adminID > 0 {
		by = &adminID
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO site_settings (id, icp_text, police_text, police_code, updated_by, updated_at)
		VALUES (1, $1, $2, $3, $4, now())
		ON CONFLICT (id) DO UPDATE
		   SET icp_text    = EXCLUDED.icp_text,
		       police_text = EXCLUDED.police_text,
		       police_code = EXCLUDED.police_code,
		       updated_by  = EXCLUDED.updated_by,
		       updated_at  = now()
		RETURNING icp_text, police_text, police_code, updated_at`,
		icpText, policeText, policeCode, by).
		Scan(&f.ICPText, &f.PoliceText, &f.PoliceCode, &f.UpdatedAt)
	if err != nil {
		return SiteFiling{}, fmt.Errorf("update site filing: %w", err)
	}
	return f, nil
}
