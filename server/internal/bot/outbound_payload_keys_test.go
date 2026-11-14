package bot

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// 这组守卫钉的是「我们真正发给上游的字节」，不是 Go 结构体。
//
// 起因：ChatMessage 缺 json tag，encoding/json 用字段原名发出去
//   {"messages":[{"Role":"user","Content":"ping"}]}
// 而 OpenAI / Anthropic 只认小写 role/content，上游直接 422
//   missing field `role`
// 结果机器人从 v0.19 起一句话都没发出去过，却因为所有单测都走 mock provider
// （在 Go 结构体层面断言，不经过 JSON 往返）而全绿。
//
// 所以这里的判据必须是**序列化之后的字符串**：只有它能看见线上真实报文。

// mustMarshal 把出站结构体序列化成真实报文。
func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	return string(b)
}

// assertMessageKeys 断言报文里的消息字段名是小写 role/content。
func assertMessageKeys(t *testing.T, label, payload string) {
	t.Helper()
	if !strings.Contains(payload, `"role":`) {
		t.Fatalf("🔴 %s 报文里没有小写 \"role\" —— 上游会报 missing field `role` 并 422\n报文：%s", label, payload)
	}
	if !strings.Contains(payload, `"content":`) {
		t.Fatalf("🔴 %s 报文里没有小写 \"content\"\n报文：%s", label, payload)
	}
	// 大写形式是 Go 字段原名，出现在报文里就说明 tag 丢了。
	for _, bad := range []string{`"Role":`, `"Content":`} {
		if strings.Contains(payload, bad) {
			t.Fatalf("🔴 %s 报文出现了 Go 字段原名 %s（json tag 丢失）\n报文：%s", label, bad, payload)
		}
	}
}

// TestOutboundMessagesUseLowercaseKeys 覆盖两条会直接序列化 ChatMessage 的协议。
func TestOutboundMessagesUseLowercaseKeys(t *testing.T) {
	msgs := []ChatMessage{
		{Role: "system", Content: "系统提示"},
		{Role: "user", Content: "ping"},
	}

	openaiPayload := mustMarshal(t, chatRequest{
		Model: "deepseek-flash", Messages: msgs, Stream: true,
	})
	assertMessageKeys(t, "openai_chat", openaiPayload)

	anthropicPayload := mustMarshal(t, anthropicRequest{
		Model: "claude", Messages: msgs, MaxTokens: 16,
	})
	assertMessageKeys(t, "anthropic_messages", anthropicPayload)
}

// TestChatMessageFieldsCarryJSONTags 钉住结构体本身：将来加字段忘 tag 也会被抓。
func TestChatMessageFieldsCarryJSONTags(t *testing.T) {
	typ := reflect.TypeOf(ChatMessage{})
	if typ.NumField() == 0 {
		t.Fatal("自毁断言：ChatMessage 没有字段，守卫已失效")
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Tag.Get("json") == "" {
			t.Fatalf("🔴 ChatMessage.%s 缺 json tag：它会被原样大写发到上游，导致 422", f.Name)
		}
	}
}

// TestOutboundRequestStructsAreFullyTagged 递归检查三族出站请求体。
//
// 为什么递归：ChatMessage 是被**嵌套**在 messages 字段里的，
// 只查顶层字段会漏掉它（这正是当初漏掉的原因）。
func TestOutboundRequestStructsAreFullyTagged(t *testing.T) {
	roots := map[string]reflect.Type{
		"chatRequest":      reflect.TypeOf(chatRequest{}),
		"anthropicRequest": reflect.TypeOf(anthropicRequest{}),
		"geminiRequest":    reflect.TypeOf(geminiRequest{}),
	}
	for name, typ := range roots {
		assertTaggedRecursive(t, typ, name)
	}
}

func assertTaggedRecursive(t *testing.T, typ reflect.Type, path string) {
	t.Helper()
	for typ.Kind() == reflect.Ptr || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		fieldPath := path + "." + f.Name
		if f.Tag.Get("json") == "" {
			t.Fatalf("🔴 出站结构体字段 %s 缺 json tag：会被以 Go 字段原名发到上游", fieldPath)
		}
		assertTaggedRecursive(t, f.Type, fieldPath)
	}
}
