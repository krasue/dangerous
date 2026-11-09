// QA 独立验证用例（严过关 / Edward）· store 层。
// 不依赖 PostgreSQL：通过源码静态分析 + pgx pgtype 离线编码，验证
// UpdateProfile 的 SQL 拼接安全性、列清单与 scanAccount 对齐、以及 *int16(nil) 落 SQL NULL。
package store

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func qaReadAuthGo(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("auth.go")
	if err != nil {
		t.Fatalf("读取 auth.go 失败: %v", err)
	}
	return string(b)
}

// TestQAUpdateProfileSQLIsWhitelisted 静态校验 SET 子句只使用固定白名单列名，
// 用户输入一律走 $N 参数绑定，且列清单不出现 SELECT * 或 JOIN。
func TestQAUpdateProfileSQLIsWhitelisted(t *testing.T) {
	src := qaReadAuthGo(t)

	start := strings.Index(src, "func (s *Store) UpdateProfile(")
	if start < 0 {
		t.Fatal("找不到 UpdateProfile")
	}
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		t.Fatal("UpdateProfile 函数体未闭合")
	}
	body := src[start : start+end]

	if strings.Contains(strings.ToUpper(body), "SELECT *") {
		t.Error("UpdateProfile 里出现 SELECT *")
	}
	if strings.Contains(strings.ToUpper(body), " JOIN ") {
		t.Error("UpdateProfile 不应有 JOIN（避免列名歧义）")
	}
	// SET 片段必须由固定字符串 + strconv.Itoa(len(args)) 组成，不能拼用户输入。
	setLiterals := regexp.MustCompile(`"([a-z_ =]+\$)"`).FindAllStringSubmatch(body, -1)
	allowed := map[string]bool{"nickname = $": true, "gender = $": true}
	for _, m := range setLiterals {
		if !allowed[m[1]] {
			t.Errorf("SET 子句出现非白名单列: %q", m[1])
		}
	}
	if len(setLiterals) != 2 {
		t.Errorf("SET 白名单片段数 = %d，期望 2（nickname / gender）", len(setLiterals))
	}
	for _, need := range []string{
		"strconv.Itoa(len(args))",
		"sets = append(sets, \"updated_at = now()\")",
		"` RETURNING ` + accountColumns",
		"err := s.pool.QueryRow(ctx, query, args...).Scan(scanAccount(&a)...)",
		"if errors.Is(err, pgx.ErrNoRows)",
		"return Account{}, ErrNotFound",
		"if len(sets) == 0 {",
		"return Account{}, ErrNoProfileChange",
	} {
		if !strings.Contains(body, need) {
			t.Errorf("UpdateProfile 缺少片段 %q", need)
		}
	}
	// 参数里不能出现直接拼接的 p.Nickname / p.Gender 到 SQL 字符串。
	if strings.Contains(body, "query := `UPDATE accounts SET ` + strings.Join(sets, \", \") +\n\t\t` WHERE id = $` + strconv.Itoa(len(args)) + ` RETURNING ` + accountColumns") == false {
		t.Error("query 拼接方式与预期不符，请人工复核是否引入用户输入")
	}
}

// TestQAAccountColumnsMatchScanAccount 验证列清单、别名清单与 scanAccount 三者严格等长同序，
// 防止将来加列时漏改导致 RETURNING 与 Scan 错位。
func TestQAAccountColumnsMatchScanAccount(t *testing.T) {
	cols := strings.Fields(accountColumns)
	// 去掉字段名后附带的逗号
	for i := range cols {
		cols[i] = strings.TrimSuffix(cols[i], ",")
	}
	var a Account
	dst := scanAccount(&a)
	if len(cols) != len(dst) {
		t.Fatalf("列数 = %d，scanAccount 目标数 = %d，不对齐", len(cols), len(dst))
	}
	// v0.8.0 / 0004 A 段新增 4 列（deleted_at + 三个 searchable_*），
	// v0.9.3 / 0009 新增 1 列 apply_note，v0.19.0 / 0018 新增 1 列 account_kind：
	// 17 → 21 → 22 → 23（D9 / D1）。
	if len(cols) != 23 {
		t.Fatalf("列数 = %d，期望 23（17 + 0004 的 4 列 + 0009 的 apply_note + 0018 的 account_kind）", len(cols))
	}
	must := []string{"id", "username", "nickname", "gender", "avatar_object",
		"account_status", "role", "approved_at", "last_seen_at", "updated_at",
		"deleted_at", "searchable_by_username", "searchable_by_nickname", "searchable_by_phone",
		"apply_note", "account_kind"}
	for _, c := range must {
		found := false
		for _, x := range cols {
			if x == c {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("accountColumns 缺少列 %q", c)
		}
	}
	if strings.Contains(strings.ToUpper(accountColumns), "*") {
		t.Error("accountColumns 含 *（禁止 SELECT *）")
	}
	// 别名清单每列都带前缀且与原始列同序
	aliased := strings.Split(accountColumnsAliased("a"), ", ")
	if len(aliased) != len(cols) {
		t.Fatalf("别名列数 = %d，期望 %d", len(aliased), len(cols))
	}
	for i, x := range aliased {
		if !strings.HasPrefix(x, "a.") || strings.TrimPrefix(x, "a.") != cols[i] {
			t.Errorf("第 %d 列别名异常: %q vs %q", i, x, cols[i])
		}
	}
}

// TestQATypedNilGenderEncodesAsSQLNull 离线证明 *int16(nil) 经 pgx 编码后是 SQL NULL，
// 非 nil 则编码为实际数值。这正是 UpdateProfile 里 "gender = $N" 清空性别的依据。
func TestQATypedNilGenderEncodesAsSQLNull(t *testing.T) {
	m := pgtype.NewMap()

	var nilGender *int16
	buf, err := m.Encode(pgtype.Int2OID, pgtype.TextFormatCode, nilGender, nil)
	if err != nil {
		t.Fatalf("编码 nil *int16 失败: %v", err)
	}
	if buf != nil {
		t.Fatalf("nil *int16 应编码为 SQL NULL（nil buf），实际 = %q", buf)
	}

	one := int16(1)
	buf, err = m.Encode(pgtype.Int2OID, pgtype.TextFormatCode, &one, nil)
	if err != nil || string(buf) != "1" {
		t.Fatalf("*int16(1) 编码 = %q, err = %v", buf, err)
	}
	buf, err = m.Encode(pgtype.Int2OID, pgtype.TextFormatCode, nil, nil)
	if err != nil || buf != nil {
		t.Fatalf("untyped nil 应编码为 SQL NULL，实际 = %q, err = %v", buf, err)
	}
}

// TestQAUpdateProfileParamsZeroValue 验证 Set 标志与值解耦：清空场景必须能被表达。
func TestQAUpdateProfileParamsZeroValue(t *testing.T) {
	// 注意：UpdateProfileParams 零值的 Gender 本身就是 nil（QA 首轮误把 wantGenderNil
	// 默认为 false，导致空参数/清空昵称两例误报，属测试断言错误，已自行修正）。
	cases := []struct {
		name          string
		p             UpdateProfileParams
		wantNickSet   bool
		wantGenderSet bool
		wantGenderNil bool
		wantNicknameV string
	}{
		{name: "空", p: UpdateProfileParams{}, wantGenderNil: true},
		{name: "清空昵称", p: UpdateProfileParams{NicknameSet: true, Nickname: ""}, wantNickSet: true, wantGenderNil: true},
		{name: "清空性别", p: UpdateProfileParams{GenderSet: true, Gender: nil}, wantGenderSet: true, wantGenderNil: true},
		{name: "同时设置", p: UpdateProfileParams{NicknameSet: true, Nickname: "小明", GenderSet: true, Gender: func() *int16 { v := int16(2); return &v }()}, wantNickSet: true, wantNicknameV: "小明", wantGenderSet: true, wantGenderNil: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.p.NicknameSet != tc.wantNickSet || tc.p.GenderSet != tc.wantGenderSet {
				t.Fatalf("Set 标志不符: %+v", tc.p)
			}
			if (tc.p.Gender == nil) != tc.wantGenderNil {
				t.Fatalf("Gender nil 不符: %+v", tc.p)
			}
			if tc.p.Nickname != tc.wantNicknameV {
				t.Fatalf("Nickname = %q，期望 %q", tc.p.Nickname, tc.wantNicknameV)
			}
		})
	}
}

// TestQAErrNoProfileChangeIsDistinct 确认新增哨兵错误与既有错误不混淆。
func TestQAErrNoProfileChangeIsDistinct(t *testing.T) {
	if ErrNoProfileChange == ErrNotFound || ErrNoProfileChange == ErrUsernameTaken || ErrNoProfileChange == ErrPhoneTaken {
		t.Fatal("ErrNoProfileChange 与其他错误值相同（errors.New 不可能，但防重构退化为别名）")
	}
	if ErrNoProfileChange.Error() == "" {
		t.Fatal("ErrNoProfileChange 缺少文案")
	}
}
