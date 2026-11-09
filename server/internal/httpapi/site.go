// 站点备案信息：ICP 备案 + 公安联网备案（v0.21.0）。
//
// 为什么读取接口**不鉴权**：备案号按规定要展示在面向公众的页面上，而这个
// 产品最外层那一页就是登录页 —— 登录页在未登录状态下就要拿到它，所以
// GET /api/v1/site/filing 是匿名可读的。它只返回「本来就要公开」的两串
// 备案号，没有任何内部信息，被扫到也无所谓。
//
// 为什么写入要限死格式：这两串东西会被渲染给**未登录访客**看，
// 是全站唯一一处「管理员输入的字符串直接上屏、且不受登录保护」的地方。
// React 会转义，XSS 打不进来，但仍要拒掉控制字符与尖括号 —— 让这类输入
// 一进不来，比指望渲染层每处都写对更可靠。
package httpapi

import (
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/store"
)

const (
	// icpQueryURL 是工信部 ICP 备案查询入口（公开页，无需带参）。
	icpQueryURL = "https://beian.miit.gov.cn/"
	// policeQueryURL 是公安部「全国互联网安全管理服务平台」的查询页。
	// 带 code 参数可直接定位到该备案号；没有 code 时退回平台首页。
	policeQueryURL = "https://beian.mps.gov.cn/#/query/webSearch?code="
	policeHomeURL  = "https://beian.mps.gov.cn/"

	// filingMaxRunes 单串上限。真实备案号远短于此（含中文省份简称约 20 字），
	// 留余量是为了容忍管理员顺手写「沪ICP备…号（原 …号）」这类补充说明。
	filingMaxRunes = 64
)

// policeCodeRe 抓公安备案号里的纯数字部分（通常 14–15 位）。
// 用 {10,18} 而不是精确长度：各地编号位数并不统一，宁可抓宽一点，
// 抓错了顶多是查询链接查不到，抓不到则是整条链接失效。
var policeCodeRe = regexp.MustCompile(`\d{10,18}`)

// siteFilingView 是对外的展示视图。
//
// 直接把链接也算好返回：备案号的格式知识（哪个平台、哪个参数名）
// 只应该存在于服务端一处，前端不该再抄一遍。
func siteFilingView(f store.SiteFiling) map[string]any {
	out := map[string]any{
		"icp_text":    f.ICPText,
		"icp_url":     "",
		"police_text": f.PoliceText,
		"police_url":  "",
	}
	if f.ICPText != "" {
		out["icp_url"] = icpQueryURL
	}
	if f.PoliceText != "" {
		if f.PoliceCode != "" {
			out["police_url"] = policeQueryURL + f.PoliceCode
		} else {
			out["police_url"] = policeHomeURL
		}
	}
	return out
}

// handleGetSiteFiling 匿名读取备案信息（登录页 / 注册页用）。
func (app *App) handleGetSiteFiling(w http.ResponseWriter, r *http.Request) {
	if app.Store == nil {
		// 无 DB 模式：当作未配置，前端不渲染备案行。
		writeJSON(w, http.StatusOK, siteFilingView(store.SiteFiling{}))
		return
	}
	f, err := app.Store.GetSiteFiling(r.Context())
	if err != nil {
		// 读失败也不该让登录页打不开：降级成「未配置」。备案行缺失是合规问题，
		// 但登录页 500 是可用性问题，后者更紧急。
		writeJSON(w, http.StatusOK, siteFilingView(store.SiteFiling{}))
		return
	}
	writeJSON(w, http.StatusOK, siteFilingView(f))
}

// handleAdminUpdateSiteFiling 管理员覆盖写入备案信息。
func (app *App) handleAdminUpdateSiteFiling(w http.ResponseWriter, r *http.Request, admin store.Account) {
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "服务端未配置数据库")
		return
	}
	var req struct {
		ICPText    string `json:"icp_text"`
		PoliceText string `json:"police_text"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	icp, code, msg := normalizeFilingText(req.ICPText, true)
	if code != "" {
		writeError(w, http.StatusBadRequest, code, msg)
		return
	}
	police, code2, msg2 := normalizeFilingText(req.PoliceText, false)
	if code2 != "" {
		writeError(w, http.StatusBadRequest, code2, msg2)
		return
	}
	policeCode := ""
	if police != "" {
		policeCode = policeCodeRe.FindString(police)
	}
	f, err := app.Store.UpdateSiteFiling(r.Context(), icp, police, policeCode, admin.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 备案号本来就是公开信息，写进审计不构成泄漏；相反，谁在什么时候把
	// 备案号改成了什么，是这类合规配置最该留的痕。
	app.audit(r, admin.ID, nil, "site_filing_update", "更新站点备案信息", map[string]any{
		"icp_text": f.ICPText, "police_text": f.PoliceText,
	})
	writeJSON(w, http.StatusOK, siteFilingView(f))
}

// normalizeFilingText 归一化并校验一串备案号，返回 (归一化结果, 错误码, 错误文案)。
// 错误码为空表示通过；icp=true 时按 ICP 规则校验，否则按公安备案规则。
func normalizeFilingText(raw string, icp bool) (string, string, string) {
	// 折叠所有空白（含全角空格与换行）：备案号里不该出现换行，
	// 而复制粘贴极易带进来，直接拒掉会让管理员反复试错。
	var b strings.Builder
	lastSpace := false
	for _, r := range raw {
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			lastSpace = true
			continue
		}
		lastSpace = false
		b.WriteRune(r)
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return "", "", "" // 留空 = 清除该行备案，合法
	}
	if utf8.RuneCountInString(s) > filingMaxRunes {
		return "", "invalid_filing", "备案号太长了，请只填备案号本身（不超过 64 个字）"
	}
	// 这两个字符出现在备案号里必是误填或注入尝试，一律拒绝。
	if strings.ContainsAny(s, "<>") {
		return "", "invalid_filing", "备案号里不能包含尖括号，请只填备案号本身"
	}
	// 控制字符（含 Tab / 各种不可见分隔符）一并拒掉。
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", "invalid_filing", "备案号里不能包含控制字符"
		}
	}
	if icp {
		if !strings.Contains(strings.ToUpper(s), "ICP") {
			return "", "invalid_filing", "ICP 备案号里应包含「ICP」，例如：沪ICP备12345678号-1"
		}
		return s, "", ""
	}
	if !strings.Contains(s, "公网安备") {
		return "", "invalid_filing", "公安备案号里应包含「公网安备」，例如：沪公网安备 31011502001234号"
	}
	return s, "", ""
}
