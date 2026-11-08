package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 注册改造的静态契约（v0.9.3）。
//
// 背景：手机号原本是「必填 + 唯一」，重复提交时后端把冲突糊成
// 「注册失败，请检查提交的信息」，用户既不知道为什么失败，也不知道该怎么办。
// 现在改为：手机号选填、允许重复；新增「注册申请留言」，审批时让管理员知道
// 申请人是谁。这几条都写死在源码与迁移里，用本测试钉住，避免被后续改动悄悄推翻。
func TestSignupAllowsOptionalDuplicatePhoneAndNote(t *testing.T) {
	migration, err := os.ReadFile(filepath.Join(
		"..", "store", "migrations", "0009_signup_note.sql"))
	if err != nil {
		t.Fatalf("读取迁移 0009 失败：%v", err)
	}
	m := string(migration)
	for _, want := range []string{
		"ALTER COLUMN phone_cipher DROP NOT NULL",     // 手机号可选
		"ADD COLUMN IF NOT EXISTS apply_note",         // 申请留言列
		"DROP INDEX IF EXISTS accounts_phone_hash_uq", // 手机号不再唯一
		"accounts_phone_hash_idx",                     // 但搜索仍走索引
		"accounts_apply_note_len",                     // 留言长度上限
	} {
		if !strings.Contains(m, want) {
			t.Errorf("迁移 0009 缺少 %q，手机号选填/可重复或留言长度约束会失守", want)
		}
	}

	auth, err := os.ReadFile(filepath.Join("auth.go"))
	if err != nil {
		t.Fatalf("读取 auth.go 失败：%v", err)
	}
	a := string(auth)
	if !strings.Contains(a, `req.Phone != "" && !validPhone(req.Phone)`) {
		t.Error("手机号校验必须在「非空」时才执行，否则不填手机号会被判非法")
	}
	if !strings.Contains(a, "invalid_apply_note") {
		t.Error("缺少申请留言超长校验")
	}
	if !strings.Contains(a, "ApplyNote:    req.ApplyNote") {
		t.Error("注册时没有把申请留言落库")
	}
	if strings.Contains(a, "注册失败，请检查提交的信息") {
		t.Error("不应再出现无法自救的模糊文案「注册失败，请检查提交的信息」")
	}

	admin, err := os.ReadFile(filepath.Join("admin.go"))
	if err != nil {
		t.Fatalf("读取 admin.go 失败：%v", err)
	}
	ad := string(admin)
	if !strings.Contains(ad, `json:"apply_note"`) {
		t.Error("待审批列表没有返回申请留言，管理员无法判断申请人身份")
	}
	if !strings.Contains(ad, "len(p.PhoneCipher) > 0") {
		t.Error("未填手机号时不能走解密分支，否则会显示「(解密失败)」")
	}
}

// 前端侧契约：注册页要能让用户选填手机号、必填留言；审批页要展示留言。
func TestSignupUIExposesNoteAndOptionalPhone(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web", "src")
	reg, err := os.ReadFile(filepath.Join(root, "pages", "Register.tsx"))
	if err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}
	r := string(reg)
	for _, want := range []string{
		`placeholder="告诉管理员你是谁"`,
		"微信手机号（选填）",
		"apply_note: applyNote.trim()",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("注册页缺少 %q", want)
		}
	}
	// 手机号输入框不能再带 required，否则浏览器仍会强制填写。
	if idx := strings.Index(r, "微信手机号（选填）"); idx >= 0 {
		end := idx + 400
		if end > len(r) {
			end = len(r)
		}
		if strings.Contains(r[idx:end], "required") {
			t.Error("手机号输入框仍带 required，浏览器会强制填写，与「选填」矛盾")
		}
	} else {
		t.Error("找不到手机号字段，注册页结构可能已被改动")
	}

	adminPage, err := os.ReadFile(filepath.Join(root, "pages", "me", "AdminToolsPage.tsx"))
	if err != nil {
		t.Fatalf("读取审批页失败：%v", err)
	}
	// v0.12.0 把待审批项拆成了 ApplyCard 子组件，字段名从 it.apply_note 变成 item.apply_note，
	// 所以这里只认「卡片里出现了 apply_note」这件事，不绑定变量名。
	if !strings.Contains(string(adminPage), "apply_note") {
		t.Error("审批卡片没有展示申请留言")
	}

	types, err := os.ReadFile(filepath.Join(root, "types.ts"))
	if err != nil {
		t.Fatalf("读取 types.ts 失败：%v", err)
	}
	if !strings.Contains(string(types), "apply_note: string;") {
		t.Error("PendingItem 缺少 apply_note 字段声明")
	}
}
