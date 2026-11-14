// PATCH 字段接线的结构级守卫（v0.48.0）。
//
// 背景：`PATCH /admin/bots/{id}` 的一条字段要真正生效，必须同时存在三份东西：
//
//	① httpapi/bot.go 的 updateBotRequest（JSON tag —— 解不出来就永远是 nil）
//	② bot.BotPatch 的 *T 字段（载体）
//	③ store.go UpdateBot 里的 if patch.<Name> != nil 分支（真正拼进 UPDATE）
//
// 这三份是**独立维护**的，加字段时漏掉第三份，症状是：请求 200、字段纹丝不动、
// 零错误、零日志、无任何迹象。前端刚在同一个形状上翻过车（`patchBody` 漏 gender，
// 见 CHANGELOG v0.48.0 §四），后端迟早会。
//
// 本测试只锁 ②→③ 这一环（①靠 JSON tag 与字段同名，人工核对成本低，且
// updateBotRequest 有意不含只用于「显式拒绝」的 username）。
//
// 为什么用反射 + 读源码，而不是跑 SQL：本机没有 PostgreSQL。读源码是和
// TestPersonaStoreSQLShape / TestStoreAllBotWritePathsCallGuard 同一路数 ——
// 这类断言必须能在**没有数据库的机器上跑**，否则它就变成了又一个 SKIP，
// 而 SKIP 不拦任何人。
package bot

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestBotPatchFieldsAreWired 断言 BotPatch 的**每一个**导出字段都在
// store.UpdateBot 里有一条 `patch.<Name> != nil` 分支。
//
// 🔴 字段清单刻意**不手抄**：从反射结果里拿。手抄清单就是产生这个 bug 的同一机制
// —— 明年加字段时，测试文件和代码会被同一个人同时忘掉。
func TestBotPatchFieldsAreWired(t *testing.T) {
	src := mustReadBotStoreSource(t)
	body, ok := funcBody(src, "func (s *Store) UpdateBot(")
	if !ok {
		t.Fatal("store.go 里找不到 UpdateBot（改名请同步本测试）")
	}
	// 先抹掉整行注释再匹配：判据是「源码里有这条分支」，注释里出现同样的字样
	// 不能算数 —— 一个宽松到能被注释满足的判据会在真出问题时给假绿，
	// 那比没有守卫更糟（前端侧同类守卫也是这么翻的车：删掉 gender 分支后，
	// `gender` 在注释里还出现 3 次）。
	//
	// 只抹「整行以 // 开头」的注释，不抹行尾注释：行尾剥离会误伤 SQL 字符串里
	// 的 `//`，那是拿真代码换假精确。
	body = stripLineComments(body)

	typ := reflect.TypeOf(BotPatch{})
	// 空集会让下面的循环空转通过 —— 绊线自己失效比没有绊线更糟。
	if typ.NumField() == 0 {
		t.Fatal("BotPatch 一个字段都没有：要么被误删，要么本测试已经失去意义")
	}

	checked := 0
	missing := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue // 非导出字段本来就不可能由 JSON 解出来
		}
		if f.Type.Kind() != reflect.Ptr {
			// 不是指针 = 没法区分「未提交」与「提交了零值」，PATCH 语义本身就不成立。
			t.Errorf("BotPatch.%s 不是指针类型（%s）：无法区分「本次未提交」与「显式提交零值」",
				f.Name, f.Type)
			continue
		}
		checked++
		if !strings.Contains(body, "patch."+f.Name+" != nil") {
			missing = append(missing, f.Name)
		}
	}
	if checked != typ.NumField() {
		// 有非导出字段时会走到这里，逻辑上不会发生（BotPatch 全导出），
		// 但留着能在「有人加了非导出字段」时立刻暴露。
		t.Errorf("只检查了 %d/%d 个字段，反射结果与预期不符", checked, typ.NumField())
	}
	if len(missing) > 0 {
		t.Fatalf("BotPatch 有 %d 个字段没有接线：%s\n"+
			"后果：PATCH 提交这些字段会返回 200，库里一个字都不改，且零日志。\n"+
			"修法：在 store.go 的 UpdateBot 里补 `if patch.<字段> != nil { addAccount/addProfile(...) }`；\n"+
			"如果某个字段不该由 PATCH 修改，请从 BotPatch 里删掉，而不是留着不接线。",
			len(missing), strings.Join(missing, "、"))
	}
}

// TestValidFallbackModeMatchesDDLCheck 锁住 fallback_mode 的闭集与 DDL 一致。
//
// 常量写在 Go 里，真源在 0018_ai_bot.sql 的 CHECK。两边分叉的症状是
// 「校验放过了、写库 23514、整单回滚、接口 500」—— fake DB 的单测不校验 CHECK，
// 所以只有这条读 DDL 原文的断言能在单机拦住。
func TestValidFallbackModeMatchesDDLCheck(t *testing.T) {
	path := filepath.Join("..", "store", "migrations", "0018_ai_bot.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", path, err)
	}
	src := string(raw)
	const marker = "CHECK (fallback_mode IN ("
	idx := strings.Index(src, marker)
	if idx < 0 {
		t.Fatalf("0018_ai_bot.sql 里找不到 %q：DDL 变了，请同步本测试与 ValidFallbackMode", marker)
	}
	rest := src[idx+len(marker):]
	end := strings.Index(rest, "))")
	if end < 0 {
		t.Fatal("fallback_mode 的 CHECK 未闭合")
	}
	ddlValues := make([]string, 0, 2)
	for _, part := range strings.Split(rest[:end], ",") {
		v := strings.Trim(strings.TrimSpace(part), "'")
		if v != "" {
			ddlValues = append(ddlValues, v)
		}
	}
	if len(ddlValues) == 0 {
		t.Fatal("从 DDL 里没解析出任何 fallback_mode 取值")
	}
	for _, v := range ddlValues {
		if !ValidFallbackMode(v) {
			t.Errorf("DDL 允许 %q，但 ValidFallbackMode 拒绝它 → 该值永远写不进库，或校验放过后 23514", v)
		}
	}
	// 反向：Go 里认为合法的值，DDL 必须也允许（否则校验通过、写库 23514）。
	for _, v := range []string{FallbackModeSilent, FallbackModeMessage} {
		found := false
		for _, d := range ddlValues {
			if d == v {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("ValidFallbackMode 允许 %q，但 DDL CHECK 不允许 → 写库必 23514（事务回滚 + 500）", v)
		}
	}
	if !ValidFallbackMode(DefaultFallbackMode) {
		t.Errorf("DefaultFallbackMode = %q 自身不合法：所有零值兜底都会写出一个非法值",
			DefaultFallbackMode)
	}
}

// stripLineComments 去掉「整行注释」，只为让源码断言不被注释满足。
//
// 刻意**不做**行尾注释剥离：那需要正确识别字符串字面量，而 store.go 里有大量
// 多行 SQL 字符串（含 `--` 注释、URL 片段），写错一次就会把真代码当成注释抹掉，
// 反而让守卫失去意义。整行剥离 + 判据本身够窄（`patch.<Name> != nil`，
// 不是「字段名出现过」）已经足够堵住这个漏洞。
func stripLineComments(src string) string {
	lines := strings.Split(src, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.Join(kept, "\n")
}
