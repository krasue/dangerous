package httpapi

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// browserCompatBanned 是被禁用的新 API 清单：键是**必须带左括号**的字面量。
//
// 为什么带左括号：只匹配真实调用，别把「兼容性铁律」注释里列出的 API 名当成
// 使用（v0.11.1 aspect-ratio 注释误报是同一类坑）。
//
// 放在包级是因为现在有两个测试共用它：`.ts/.tsx` 源码一套、`index.html`
// 内联脚本一套。判据只能有一份 —— 两份清单会漂，而漂的方向永远是「内联那份
// 更松」，因为没人记得去同步它。
var browserCompatBanned = map[string]string{
	"crypto.randomUUID(":   "crypto.randomUUID 在 iOS<15.4 / Chromium<92 / 微信 X5 不存在，改走 src/uuid.ts 的 newId()",
	".at(-1)":              "Array.prototype.at 需 iOS 15.4 / Chrome 92，改用 [arr.length-1]",
	"structuredClone(":     "structuredClone 需 Safari 15.4 / Chrome 98，自己写深拷贝",
	"Object.hasOwn(":       "Object.hasOwn 需 Safari 15.4 / Chrome 93",
	".replaceAll(":         "String.replaceAll 需 Safari 13.1，用 split/join 或正则",
	"AbortSignal.timeout(": "AbortSignal.timeout 需 Safari 16 / Chrome 103",
}

// compatLayerFile 是兼容层自身，它必须直接调用新 API 才能提供降级。
const compatLayerFile = "uuid.ts"

// compatLayerExempt 是 compatLayerFile 唯一有理由直接触碰的 needle。
//
// 🔴 只放行这一个，而不是整文件跳过。uuid.ts 恰恰是最可能接触老内核 API 的那个
// 文件（它是最后一道兜底），整文件豁免等于对它不设防 —— 将来有人「顺手」在里面
// 写一个 .replaceAll( 或 structuredClone(，门禁一声不响地放过去，而这段代码正是
// 在最老的机器上跑的。收窄之后它和别的文件一样要过其余 5 个检查（扫原文，
// 与 .ts 那套口径一致），只是多了 randomUUID 这一项合法出口。
const compatLayerExempt = "crypto.randomUUID("

// 手机浏览器兼容性的静态契约（v0.9.4）。
//
// 真实故障：用户在某手机浏览器上「按发送没反应、发图片也没反应」，控制台报
// `crypto.randomUUID is not a function`。randomUUID 只在安全上下文 + 新内核里
// 存在（Safari/iOS 需 15.4+，Chromium 需 92+），微信 X5 与旧安卓 WebView 长期
// 落后于此。发送文本与图片都要先生成 client_msg_id，所以一处缺失就打挂整个发送。
//
// 这类问题在本机 Chrome 上永远复现不出来，只能把「不许直接用新 API」钉进测试。
func TestBrowserCompatNoUnpolyfilledAPIs(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}

	// 只允许在 uuid.ts 内部触碰 randomUUID，且必须包在 typeof 判断里。
	banned := browserCompatBanned
	// 豁免是「按 needle 名字」放的：万一今后有人改写了清单里那个键，
	// 豁免会静默失效（uuid.ts 的合法调用反而被拦）。这里把耦合钉住。
	if _, ok := banned[compatLayerExempt]; !ok {
		t.Fatalf("compatLayerExempt=%q 不在 browserCompatBanned 里；"+
			"豁免项与禁用清单已经对不上了", compatLayerExempt)
	}

	err := filepath.WalkDir(filepath.Join(root, "src"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !(strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".tsx")) {
			return nil
		}
		// 兼容层自身必须调用 randomUUID，但**只放行这一项**：其余 5 个 needle
		// 照样扫它的原文（见 compatLayerExempt 的注释）。
		isCompatLayer := filepath.Base(path) == compatLayerFile
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		text := string(data)
		for needle, why := range banned {
			if isCompatLayer && needle == compatLayerExempt {
				continue
			}
			if strings.Contains(text, needle) {
				t.Errorf("%s 使用了 %q：%s", path, needle, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历前端源码失败：%v", err)
	}

	// 兼容层必须保留三级降级，否则某个旧内核会再次拿不到 ID。
	uuidSrc, err := os.ReadFile(filepath.Join(root, "src", "uuid.ts"))
	if err != nil {
		t.Fatalf("读取 uuid.ts 失败：%v", err)
	}
	u := string(uuidSrc)
	for _, want := range []string{
		`typeof crypto.randomUUID === 'function'`, // 一级：原生
		"crypto.getRandomValues",                  // 二级：手搓 v4
		"Date.now().toString(16)",                 // 三级：时间戳兜底
	} {
		if !strings.Contains(u, want) {
			t.Errorf("uuid.ts 缺少降级步骤 %q，旧内核会拿不到 client_msg_id", want)
		}
	}

	// 上面那三条只是**子串存在性**：字符串在文件里就算过。这挡不住真正的故障
	// 形态 —— 把 randomUUID 的调用挪到 typeof 守卫**之外**、守卫那行原样留着，
	// 三条断言全绿，而 iOS 15.4 以下一点「发送」就是
	// `crypto.randomUUID is not a function`，整个发送链路挂掉。
	// 所以豁免还要加两条结构与数量约束（K9-5）。
	//
	// 🔴 扫的是**去掉注释后**的代码，不是原文。uuid.ts 第 4 行的文档注释里就写着
	// `crypto.randomUUID()`（讲清楚为什么不能直接用），如果按原文数，
	// 次数会是 2、首次出现位置还在守卫之前 —— 门禁会在**完全正确的代码**上变红。
	// 这正是「加门禁」最容易踩的坑：判据写成了「文本里有这个词」，而意图是
	// 「代码里有一次这样的调用，且在守卫之后」。
	uCode := stripJSComments(u)
	const guard = `typeof crypto.randomUUID === 'function'`
	const call = "crypto.randomUUID("
	guardAt := strings.Index(uCode, guard)
	callAt := strings.Index(uCode, call)

	// ① 次数：只能有一处调用。多一处就意味着有人绕过守卫加了第二个调用点。
	if n := strings.Count(uCode, call); n != 1 {
		t.Errorf("uuid.ts 里 crypto.randomUUID 的调用点有 %d 处（应为 1）；"+
			"多出来的那处很可能没包在 typeof 守卫里，旧内核上会直接抛错", n)
	}
	// ② 位置：调用必须在守卫**之后**。
	switch {
	case guardAt < 0:
		t.Errorf("uuid.ts 找不到 typeof 守卫 %q；没有特性检测就不能直接碰 randomUUID", guard)
	case callAt < 0:
		t.Errorf("uuid.ts 找不到 crypto.randomUUID 的调用（降级链第 2/3 级还在吗？）")
	case callAt < guardAt:
		t.Errorf("uuid.ts 的 crypto.randomUUID 调用（字节偏移 %d）出现在 typeof 守卫"+
			"（偏移 %d）之前；守卫形同虚设，iOS 15.4 / Chromium 92 以下会 "+
			"`crypto.randomUUID is not a function`，发送按钮整体失效", callAt, guardAt)
	}

	// ③ 归属：调用必须在守卫**那个代码块**里面。
	//
	// ② 只比字节偏移，挡不住最容易被写出来的那种变体：守卫原样留着、把调用挪到
	// if 块**后面**——此时 callAt > guardAt，② 通过，但调用照样在守卫外。
	// 纯文本判据里，只有真的找到守卫的 {} 边界才能判断「在不在里面」。
	if callAt >= 0 && guardAt >= 0 && callAt > guardAt {
		open, close, ok := braceBlockAfter(uCode, guardAt+len(guard))
		if !ok {
			t.Errorf("uuid.ts 的 typeof 守卫后面找不到配平的 { }（偏移 %d 起）；"+
				"判据无法确认调用在守卫内，请人工复核 newId() 的形态", guardAt)
		} else if callAt < open || callAt > close {
			t.Errorf("uuid.ts 的 crypto.randomUUID 调用不在 typeof 守卫的代码块内"+
				"（守卫块 %d..%d，调用在 %d）；守卫字符串还在，但它已经管不住这次调用了 —— "+
				"iOS 15.4 / Chromium 92 以下直接抛 SecurityError / TypeError，发送整体失效",
				open, close, callAt)
		}
	}

	// 构建目标必须够低：默认 'modules'（≈ES2020）的语法在老 X5 内核上是硬错误。
	viteSrc, err := os.ReadFile(filepath.Join(root, "vite.config.ts"))
	if err != nil {
		t.Fatalf("读取 vite.config.ts 失败：%v", err)
	}
	if !strings.Contains(string(viteSrc), "target: 'es2017'") {
		t.Error("vite build target 应为 es2017（或更低），否则老内核会语法报错白屏")
	}
}

// 遮罩层要保留 top/right/bottom/left 回退：inset 简写需 iOS 14.5 / Chrome 87。
func TestCSSInsetHasFallback(t *testing.T) {
	cssPath := filepath.Join("..", "..", "..", "web", "src", "styles.css")
	data, err := os.ReadFile(cssPath)
	if err != nil {
		t.Skipf("样式文件不在预期位置：%v", err)
	}
	css := string(data)
	count := strings.Count(css, "inset: 0;")
	if count == 0 {
		return
	}
	if got := strings.Count(css, "top: 0; right: 0; bottom: 0; left: 0; inset: 0;"); got != count {
		t.Errorf("有 %d 处 inset: 0，但只有 %d 处带四边回退；旧 Safari 上遮罩会失效", count, got)
	}
}

// ────────────────────── index.html 内联脚本 ──────────────────────
//
// 为什么内联脚本要单独一把门禁（v0.44.0）：上面的测试用 WalkDir 只走
// `web/src`、且只认 `.ts` / `.tsx`，`web/index.html` 里的内联 classic script
// 完全在覆盖范围之外。而那段代码恰恰是**唯一**在 bundle 加载不出来时还要能
// 执行的代码 —— 静态资源全 502、blue-green 切了一半、用户在地铁里掉了半截
// 连接，都是它出场的时候。最不该失守的地方，之前一条断言都没有。
//
// 两道判据（与 `.ts` 那套共用一个 browserCompatBanned，不另立清单）：
//  1. 禁用 API：同 6 个 token，一字不改。
//  2. ES6 语法：这里比第 1 条更严，原因不同 ——
//     **非 module 脚本里出现一个 ES6 语法是解析期硬错误，整段 script 一行都不
//     执行，不是优雅降级。** 缺一个 API 还能像 uuid.ts 那样三级兜底；多一个
//     箭头函数就是白屏，而且白屏发生在「已经在自救」的时刻，用户没有任何退路。
//
// 🔴 刻意不做的事：不禁用 `XMLHttpRequest`。内联脚本用 XHR 而非 fetch 是
// 刻意的 —— 微信 X5 里 fetch 的 polyfill 行为不一致，XHR 在 iOS 11 上就在。
// 顺手把它加进禁用名单会把唯一正确的写法禁掉。
func TestBrowserCompatInlineScript(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web")
	htmlPath := filepath.Join(root, "index.html")
	data, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Skipf("index.html 不在预期位置：%v", err)
	}
	html := string(data)
	blocks := extractInlineScripts(html)

	// 防空转：提取器一旦失效（文件改名、正则写坏、标签写法变了），下面两个
	// 循环会一条都不报，测试反而变绿 —— 比没有门禁更坏，因为它让人以为有。
	totalBytes := 0
	for _, b := range blocks {
		totalBytes += len(b.body)
	}
	if totalBytes < 4096 {
		t.Fatalf("只从 index.html 提取到 %d 个内联 <script> 块 / %d 字节，"+
			"提取器可能已经失效；本门禁必须覆盖救援脚本（约 17KB）", len(blocks), totalBytes)
	}
	// 救援脚本是这段门禁存在的理由，它消失了就得有人显式改这里，不能悄悄绿。
	foundRescue := false
	for _, b := range blocks {
		if strings.Contains(b.body, "@dangerous:rescue:begin") {
			foundRescue = true
		}
	}
	if !foundRescue {
		t.Fatalf("index.html 的内联脚本里找不到 @dangerous:rescue:begin 标记；" +
			"救援脚本被移走或标记被改，请同步更新本测试的覆盖范围")
	}

	for _, b := range blocks {
		// ① 禁用 API：扫**原文**，与 `.ts` 那套判据完全一致（含注释）。
		//    这里不剥注释是刻意的：两套代码两套口径，作者得记两条规则，
		//    迟早会有一条记错。宁可让注释也别写禁用字面量（v0.43.0
		//    version.ts 就是这么红的，改法是一个括号）。
		for needle, why := range browserCompatBanned {
			if i := strings.Index(b.body, needle); i >= 0 {
				t.Errorf("%s:%d 内联脚本使用了 %q：%s",
					htmlPath, b.lineAt(i), needle, why)
			}
		}

		// ② ES6 语法：扫**去掉注释后**的代码。
		//    与 ① 口径不同是有理由的：这一组 token 里有 const / let / class /
		//    Promise / async / ... 这种在日常中文注释里会正常出现的英文词
		//    （「不要用 const」「先 await 一下」「多个节点 ... 逐个探」），
		//    不剥注释的话第一句人话就会把全队的构建搞红，而修法只能是
		//    「别用这个词」—— 那不是门禁，那是文字狱。
		code := stripJSComments(b.body)
		for _, ban := range inlineES6Bans {
			if m := ban.re.FindStringIndex(code); m != nil {
				t.Errorf("%s:%d 内联脚本出现 ES6 语法（%s）：%q\n"+
					"    非 module 脚本里 ES6 语法是硬错误，整段脚本不执行 —— 不是降级，是白屏。",
					htmlPath, b.lineAt(m[0]), ban.name, snippet(code, m[0], 48))
			}
		}
		// ③ 默认参数：function f(a = 1) 也是 ES6，但这需要看参数列表而不是找关键词，
		//    单独一条，免得写成 `=` 把每个赋值都当成默认参数（那样毫无意义）。
		for _, m := range funcParamsRe.FindAllStringSubmatchIndex(code, -1) {
			params := code[m[2]:m[3]]
			if dm := defaultParamRe.FindStringIndex(params); dm != nil {
				t.Errorf("%s:%d 内联脚本出现默认参数（%s）：%q\n"+
					"    默认参数需 iOS 10 / Chrome 49，且语法错误同样会让整段脚本不执行。",
					htmlPath, b.lineAt(m[0]), strings.TrimSpace(params[dm[0]:dm[1]]),
					snippet(code, m[0], 48))
			}
		}
	}
}

// inlineScript 是 index.html 里的一个内联 <script> 块。
type inlineScript struct {
	// line 是块内容第一个字节所在的行号（1 起）。报错时能直接指到 index.html
	// 的行，不用再数 —— 这段代码的读者将来是「看到红了要改一个字符」的人。
	line int
	body string
}

// lineAt 把块内字节偏移换算成文件行号。
func (s inlineScript) lineAt(offset int) int {
	if offset < 0 || offset > len(s.body) {
		return s.line
	}
	return s.line + strings.Count(s.body[:offset], "\n")
}

var scriptBlockRe = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)

// scriptSrcAttrRe 用来识别外链脚本：带 src 的块不扫（那是打包产物，由
// vite 的 build.target 负责，这里扫会把编译后的代码当成手写源码看）。
var scriptSrcAttrRe = regexp.MustCompile(`(?i)\bsrc\s*=`)

// extractInlineScripts 取出 html 里所有内联 <script> 块，跳过带 src 的外链脚本。
func extractInlineScripts(html string) []inlineScript {
	var out []inlineScript
	for _, m := range scriptBlockRe.FindAllStringSubmatchIndex(html, -1) {
		attrs := html[m[2]:m[3]]
		if scriptSrcAttrRe.MatchString(attrs) {
			continue
		}
		body := html[m[4]:m[5]]
		out = append(out, inlineScript{
			line: strings.Count(html[:m[4]], "\n") + 1,
			body: body,
		})
	}
	return out
}

// inlineES6Ban 是一条「内联脚本里不许出现」的语法。正则作用在**去掉注释后**
// 的代码上，见 TestBrowserCompatInlineScript ②。
type inlineES6Ban struct {
	name string
	re   *regexp.Regexp
}

// inlineES6Bans 与 QA 手工扫描（docs/QA-nodes-v1.0.md §2.5 ③）的 10 类逐条对应。
//
// 每条都写成「关键词 + 必要的后续字符」，不用裸关键词：
//   - `...` 必须后接标识符或 ( [ 才是展开运算符，否则是注释里的省略号；
//   - `Promise` 必须后接 . 或 ( 才是 API 引用，否则是散文里的英文词；
//   - `for (` 后面到第一个 ; 或 ) 之间出现 of 才是 for...of，ES5 的
//     for (var i = 0; i < n; i++) 里有 ; 所以不会被误判。
//
// 宁可放过一个变体，也不要误报：误报会训练大家「加个 nolint 跳过」，
// 而门禁一旦可以随手跳过就等同于不存在。
var inlineES6Bans = []inlineES6Ban{
	{"箭头函数 =>", regexp.MustCompile(`=>`)},
	{"模板字符串（反引号）", regexp.MustCompile("`")},
	{"块级声明 const", regexp.MustCompile(`\bconst\s`)},
	{"块级声明 let", regexp.MustCompile(`\blet\s`)},
	{"class 声明", regexp.MustCompile(`\bclass\s`)},
	{"展开运算符 ...", regexp.MustCompile(`\.\.\.[A-Za-z_$(\[]`)},
	{"for...of", regexp.MustCompile(`\bfor\s*\([^;)]*\bof\b`)},
	{"async", regexp.MustCompile(`\basync\s`)},
	{"await", regexp.MustCompile(`\bawait\s`)},
	{"Promise", regexp.MustCompile(`\bPromise[.(]`)},
}

var funcParamsRe = regexp.MustCompile(`\bfunction\s*[A-Za-z_$0-9]*\s*\(([^)]*)\)`)
var defaultParamRe = regexp.MustCompile(`[A-Za-z_$][0-9A-Za-z_$]*\s*=`)

// stripJSComments 把 // 行注释与 /* */ 块注释的字符换成空格（换行保留），
// 字符串字面量（'...' 与 "..."）里的内容原样不动。
//
// 换成空格而不是删掉，是为了让偏移量与原文一一对应 —— 报错行号才对得上
// index.html。反引号不做特殊处理：它本身就是一条要检出的违禁语法。
func stripJSComments(js string) string {
	out := []byte(js)
	n := len(out)
	var quote byte
	for i := 0; i < n; {
		c := out[i]
		if quote != 0 {
			if c == '\\' {
				i += 2
				continue
			}
			if c == quote {
				quote = 0
			}
			i++
			continue
		}
		switch {
		case c == '\'' || c == '"':
			quote = c
			i++
		case c == '/' && i+1 < n && out[i+1] == '/':
			for i < n && out[i] != '\n' {
				out[i] = ' '
				i++
			}
		case c == '/' && i+1 < n && out[i+1] == '*':
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < n {
				if out[i] == '*' && i+1 < n && out[i+1] == '/' {
					out[i], out[i+1] = ' ', ' '
					i += 2
					break
				}
				if out[i] != '\n' {
					out[i] = ' '
				}
				i++
			}
		default:
			i++
		}
	}
	return string(out)
}

// snippet 取命中位置前后的一小段代码放进报错里，省得人再去翻文件。
func snippet(code string, offset, width int) string {
	start := offset - width/4
	if start < 0 {
		start = 0
	}
	end := offset + width
	if end > len(code) {
		end = len(code)
	}
	s := code[start:end]
	// 压成一行：报错里出现多行会把 go test 的输出结构打乱。
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return strings.TrimSpace(s)
}

// stringEnd 返回从 i 开始的字符串字面量结束后的下一个位置；i 不是引号时返回 i+1。
//
// 认 ' " ` 三种。uuid.ts 目前没有模板串，但将来加了也不会被当成代码扫 ——
// 引号里的 { } ( ) 都不算结构，这是找配平边界的前提。
func stringEnd(code string, i int) int {
	q := code[i]
	if q != '\'' && q != '"' && q != '`' {
		return i + 1
	}
	for j := i + 1; j < len(code); j++ {
		if code[j] == '\\' {
			j++
			continue
		}
		if code[j] == q {
			return j + 1
		}
	}
	return len(code)
}

// braceBlockAfter 找 from 之后第一个 { 及其配对的 }，返回两者下标。
//
// 用「第一个 { 就是块开头」而不是先配平括号：这里的 from 总是
// `typeof crypto.randomUUID === 'function'` 之后，剩下的只有 `) {`，
// 条件表达式里不会出现花括号。少一层括号状态机就少一处能写错的地方。
func braceBlockAfter(code string, from int) (open, close int, ok bool) {
	open = -1
	for i := from; i < len(code); {
		c := code[i]
		if c == '\'' || c == '"' || c == '`' {
			i = stringEnd(code, i)
			continue
		}
		if c == '{' {
			open = i
			break
		}
		i++
	}
	if open < 0 {
		return 0, 0, false
	}
	depth := 0
	for i := open; i < len(code); {
		c := code[i]
		if c == '\'' || c == '"' || c == '`' {
			i = stringEnd(code, i)
			continue
		}
		switch c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return open, i, true
			}
		}
		i++
	}
	return open, len(code), false
}
