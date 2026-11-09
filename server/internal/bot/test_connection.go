package bot

import (
	"context"
	"strings"
	"time"
)

// TestResult 是「测试连接」的脱敏结果（§6.5 / §7）。
// 绝不回显 Key / 完整响应体 / URL 中的密钥查询串；message 是固定中文文案。
type TestResult struct {
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status"`
	ElapsedMS  int    `json:"elapsed_ms"`
	ModelEcho  string `json:"model_echo"`
	ErrorClass string `json:"error_class"`
	Message    string `json:"message"`
}

// TestConnection 用固定探针文本走同一 Provider.Complete + Sanitizer：
//   - 忽略请求体中任何用户文本，绝不发送真实聊天内容（ProbeText = "ping"）；
//   - 不落库、不写审计正文、不回显 Key / 完整响应体；
//   - 失败只回脱敏分类 + 固定中文文案（§4.5）。
func (s *Service) TestConnection(ctx context.Context, botID int64, slotNum int) TestResult {
	started := time.Now()
	result := TestResult{ErrorClass: string(ErrUnknown)}
	if s == nil || s.store == nil || s.cipher == nil {
		result.Message = "机器人服务未启用"
		return result
	}
	slot, err := s.store.GetSlot(ctx, botID, slotNum)
	if err != nil || !slot.Enabled || slot.BaseURL == "" || slot.Model == "" {
		result.Message = "槽位未配置或已停用"
		return result
	}
	if err := s.store.DecryptSlot(&slot); err != nil {
		// 凭据解密失败属配置错误；只回分类，绝不把密文 / 错误详情回显。
		result.Message = ErrorMessage(ErrUnknown)
		return result
	}
	provider, err := NewProvider(slot.Protocol)
	if err != nil {
		result.Message = ErrorMessage(ErrUnknown)
		return result
	}

	profile, profErr := s.store.GetBot(ctx, botID)
	botTimeout := DefaultTimeoutMS
	if profErr == nil && profile.Profile.TimeoutMS > 0 {
		botTimeout = profile.Profile.TimeoutMS
	}
	timeout := clampTimeout(slot.TimeoutMS, botTimeout, s.cfg.BotHTTPTimeoutCeilingMS)
	// 🔴 用独立 context.Background() 而非传入的 r.Context()：
	// main.go 的 http.Server.WriteTimeout = 15s，而 AI 调用可达 30s+，
	// 若沿用请求 ctx，探针会被 REST 写超时提前掐断（N1 同一类坑）。
	callCtx, cancel := context.WithTimeout(context.Background(), timeout+2*time.Second)
	defer cancel()

	result.ModelEcho = slot.Model
	call := CallParams{
		Model:        slot.Model,
		Messages:     []ChatMessage{{Role: "user", Content: ProbeText}},
		Temperature:  floatIfPresent(slot.TemperaturePresent, slot.Temperature),
		MaxTokens:    slot.MaxTokens,
		SystemPrompt: slot.SystemPrompt,
		Stream:       false, // 探针走非流式，减少超时与解析面
		Timeout:      timeout,
		BaseURL:      slot.BaseURL,
		Headers:      slot.Headers,
		APIKey:       slot.APIKey,
		Probe:        true,
	}
	san := NewSanitizer(s.cfg.BotMaxAnswerRunes)
	emit := func(c Chunk) error {
		if c.Usage != nil {
			san.AddUsage(c.Usage)
		}
		return san.Feed(c.Content)
	}
	callErr := provider.Complete(callCtx, call, emit)
	result.ElapsedMS = int(time.Since(started).Milliseconds())
	if callErr != nil {
		klass := classOf(callErr)
		result.ErrorClass = string(klass)
		result.Message = ErrorMessage(klass)
		if ce, ok := callErr.(*CallError); ok && ce.HTTPStatus > 0 {
			result.HTTPStatus = ce.HTTPStatus
		}
		return result
	}
	answer, finishErr := san.Finish()
	if finishErr != nil {
		result.Message = "上游响应格式异常"
		return result
	}
	result.OK = true
	result.HTTPStatus = 200
	result.ErrorClass = ""
	result.Message = "连接成功"
	_ = strings.TrimSpace(answer) // 探针答案不落库、不回显；只验证净化链路可用
	return result
}
