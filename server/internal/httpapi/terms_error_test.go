// 词条错误映射回归用例（v0.8.5）。
// 旧实现把所有 ErrInvalidTerm 统一写成「词条不合法」，管理员无从知道错在哪个字段；
// 现在必须把 store 层的字段级中文原因原样透出。
package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
)

func decodeErr(t *testing.T, body []byte) (code, msg string) {
	t.Helper()
	var v struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("响应不是预期 JSON: %v (%s)", err, body)
	}
	return v.Error.Code, v.Error.Message
}

func TestWriteTermErrorExposesFieldReason(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTermError(rec, &store.TermFieldError{Field: "scope", Msg: "「替换」只作用于消息内容，请把作用范围改成 message 或 both"})
	code, msg := decodeErr(t, rec.Body.Bytes())
	if rec.Code != 400 || code != "invalid_term" {
		t.Fatalf("状态/错误码不对: %d %s", rec.Code, code)
	}
	if !strings.Contains(msg, "作用范围") {
		t.Fatalf("错误文案应指出具体字段原因，实际: %q", msg)
	}
}

func TestWriteTermErrorFallsBackForBareInvalidTerm(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTermError(rec, store.ErrInvalidTerm)
	_, msg := decodeErr(t, rec.Body.Bytes())
	if msg == "" || strings.Contains(msg, "invalid term") {
		t.Fatalf("兜底文案应是中文，实际: %q", msg)
	}
}

// errors.Is 仍要认得 ErrInvalidTerm，否则 handler 的 switch 会掉到 not_found 分支。
func TestTermFieldErrorUnwrapsToInvalidTerm(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTermError(rec, &store.TermFieldError{Field: "term", Msg: "词条不能为空"})
	if rec.Code != 400 {
		t.Fatalf("字段错误应映射到 400，实际 %d", rec.Code)
	}
}

func TestWriteTermErrorConflict(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTermError(rec, store.ErrTermConflict)
	code, _ := decodeErr(t, rec.Body.Bytes())
	if rec.Code != 409 || code != "term_conflict" {
		t.Fatalf("重复词条应返回 409 term_conflict，实际 %d %s", rec.Code, code)
	}
}
