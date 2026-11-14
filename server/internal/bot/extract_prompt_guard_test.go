package bot

// 抽取链路的「不许写提示词」守卫（结构版）。
//
// 背景：v0.50.3 我在代码里内置了平台规则与后缀提示词，用户原话是「你把程序里面凡是
// 硬编码的机器人相关的提示词全部删除」。从那时起立了一条规矩：
// **提示词归运营方（数据库里那份密文），程序里一个字都不许写。**
//
// 已有的 TestExtractSourcesContainNoPromptText 是关键词粗筛，它挡不住「换个说法」。
// 例如「从下面这段聊天里挑出值得长期记住的事情」不含它列表里的任何一个词，
// 但它就是一句提示词。关键词列表永远追不上自然语言的变体，所以这里换一个判据：
//
//   **凡是含中文的字符串字面量，只能出现在「日志」或「错误消息」的实参里。**
//
// 判据成立的理由：代码里的中文只有两种合法用途 —— 给人看的日志、给调用方看的错误。
// 除此之外出现中文（尤其是拼进 messages / system 的文本），就只能是内容，
// 而内容属于运营方。这条判据不需要预知措辞，所以换说法也躲不过。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// 允许承载中文的调用：日志与错误构造。
// 只认「函数名」一层，不看接收者类型 —— 这里的目标是拦住内容文本，
// 不是做调用图分析。
var extractChineseAllowedCalls = map[string]bool{
	"Warn": true, "Info": true, "Error": true, "Debug": true,
	"WarnContext": true, "InfoContext": true, "ErrorContext": true, "DebugContext": true,
	"Printf": true, "Println": true, "Sprintf": true, "Errorf": true, "Fatalf": true,
	"writeError": true, "New": true, // errors.New
}

func TestExtractChineseStringLiteralsOnlyInLogsAndErrors(t *testing.T) {
	files := []string{
		"extract_run.go",
		"extract/parse.go",
		"extract/types.go",
		"extract/store.go",
	}
	for _, name := range files {
		fset := token.NewFileSet()
		// 不带注释：注释里说什么都行（这些注释就在讲「不许写提示词」）。
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("解析 %s 失败：%v", name, err)
		}
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				return false
			}
			stack = append(stack, n)
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || !containsHan(lit.Value) {
				return true
			}
			if !literalSitsInAllowedCall(stack) {
				pos := fset.Position(lit.Pos())
				t.Errorf(`%s:%d 出现「含中文的字符串字面量」但不在日志/错误调用里：%s
  → 代码里的中文只允许出现在日志与错误消息中。抽取提示词归运营方（库里那份密文），
    程序里写进去一句，就等于把产品话术钉死在代码里，运营方改不动、也看不见。`,
					name, pos.Line, truncateLiteral(lit.Value))
			}
			return true
		})
	}
}

// literalSitsInAllowedCall 从当前节点往上找最近的调用表达式，
// 判断它的函数名是否在允许表里。
func literalSitsInAllowedCall(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		call, ok := stack[i].(*ast.CallExpr)
		if !ok {
			continue
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			return extractChineseAllowedCalls[fn.Sel.Name]
		case *ast.Ident:
			return extractChineseAllowedCalls[fn.Name]
		default:
			return false
		}
	}
	return false
}

// containsHan 判断字面量里是否含汉字（CJK 统一表意文字基本区）。
func containsHan(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func truncateLiteral(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// 自检：守卫本身得能抓住东西，否则「全绿」只是因为它什么都没查。
func TestExtractPromptGuardActuallyCatches(t *testing.T) {
	if !containsHan(`"从这段对话里挑出值得记住的事"`) {
		t.Fatal("containsHan 漏判：含中文的字面量必须被识别")
	}
	if containsHan(`"role"`) {
		t.Fatal("containsHan 误判：纯 ASCII 不该被识别")
	}
	// 允许表必须真的覆盖到日志与错误这两类，否则守卫会把正常代码判红。
	for _, name := range []string{"Warn", "Errorf", "writeError", "New"} {
		if !extractChineseAllowedCalls[name] {
			t.Fatalf("允许表缺了 %s —— 守卫会误伤正常的日志/错误代码", name)
		}
	}
	// 反向：一个普通的字符串拼接不该被当成允许的调用。
	if extractChineseAllowedCalls["concat"] {
		t.Fatal("允许表不该包含 concat")
	}
	if !strings.Contains("三", "三") {
		t.Fatal("sanity")
	}
}
