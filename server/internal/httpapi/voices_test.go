package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
)

// ── 容器嗅探 ─────────────────────────────────────────────────
//
// 这组用例守的是「能收就一定能播」：收下一个浏览器播不了的容器，
// 用户看到的就是一条永远转圈的语音。而 iOS 与 Android 录出来的容器不同
// （mp4 / webm），所以嗅探不能只认一种。

func webmBytes() []byte {
	return append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 60)...)
}

func mp4Bytes(handlers ...string) []byte {
	// 一个足够真实的骨架：[size:4]['ftyp'][brand][...]，随后按需插入 hdlr box。
	buf := []byte{
		0, 0, 0, 24, 'f', 't', 'y', 'p',
		'm', 'p', '4', '2', 0, 0, 0, 0,
		'm', 'p', '4', '2', 'i', 's', 'o', 'm',
	}
	for _, h := range handlers {
		// hdlr 载荷：version/flags(4) + pre_defined(4) + handler_type(4)。
		// sniffVoiceMime 读的是 "hdlr" 之后第 12..16 字节。
		buf = append(buf, 0, 0, 0, 32, 'h', 'd', 'l', 'r')
		buf = append(buf, 0, 0, 0, 0) // version/flags
		buf = append(buf, 0, 0, 0, 0) // pre_defined
		buf = append(buf, []byte(h)...)
	}
	return buf
}

func TestSniffVoiceMime(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"webm 魔数", webmBytes(), mimeVoiceWebM},
		{"mp4 纯音频（soun）", mp4Bytes("soun"), mimeVoiceMP4},
		{"mp4 无 hdlr（存疑放行）", mp4Bytes(), mimeVoiceMP4},
		// 🔴 关键的一条：视频 mp4 与音频 mp4 共用 ftyp，只能靠 hdlr 区分。
		// 不拦的话 /voices 会变成一个任人上传视频的接口。
		{"mp4 只有视频（vide）", mp4Bytes("vide"), ""},
		{"mp4 视听都有（存疑放行）", mp4Bytes("vide", "soun"), mimeVoiceMP4},
		{"JPEG", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0, 0, 0, 0, 0, 0, 0}, ""},
		{"空字节", nil, ""},
		{"太短", []byte{0x1A, 0x45}, ""},
	}
	for _, c := range cases {
		if got := sniffVoiceMime(c.data); got != c.want {
			t.Fatalf("%s：sniffVoiceMime = %q，期望 %q", c.name, got, c.want)
		}
	}
}

// ── 兜底正文 ─────────────────────────────────────────────────

func TestVoiceFallbackText(t *testing.T) {
	cases := []struct {
		ms   int
		want string
	}{
		{1, "[语音] 1″"},   // 极短：向下取整会变成 0″，用户会以为没录上
		{400, "[语音] 1″"}, // 四舍五入到秒
		{600, "[语音] 1″"},
		{1499, "[语音] 1″"},
		{1500, "[语音] 2″"},
		{12000, "[语音] 12″"},
		{60000, "[语音] 60″"},
		{999999, "[语音] 60″"}, // 超界也钳到 60：这个函数不能成为注入荒谬数字的入口
	}
	for _, c := range cases {
		if got := voiceFallbackText(c.ms); got != c.want {
			t.Fatalf("voiceFallbackText(%d) = %q，期望 %q", c.ms, got, c.want)
		}
	}
}

// ── POST /messages 的 voice 分支 ──────────────────────────────

func newVoiceTestCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(strings.Repeat("e7", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败: %v", err)
	}
	return c
}

// TestHandleSendMessageVoiceValidation 守的是「脏请求不许落到库里」。
//
// 全部用例都在碰 Store 之前返回（Store=nil 也不 panic 就是证据），
// 因为这里的每一条都对应一个真实的客户端 bug：带正文、缺 blob、
// 时长算错单位（秒当毫秒传 → 12000 变成 12）。
func TestHandleSendMessageVoiceValidation(t *testing.T) {
	app := &App{MsgCipher: newVoiceTestCipher(t)}

	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			"语音带正文",
			map[string]any{"kind": "voice", "text": "我是文字", "blob_id": "blob_x", "duration_ms": 3000},
			"语音消息不能带正文",
		},
		{
			"语音缺 blob",
			map[string]any{"kind": "voice", "duration_ms": 3000},
			"语音消息缺少 blob_id",
		},
		{
			"语音时长为 0",
			map[string]any{"kind": "voice", "blob_id": "blob_x", "duration_ms": 0},
			"语音时长超出范围（1–60000 毫秒）",
		},
		{
			"语音时长超 60 秒",
			map[string]any{"kind": "voice", "blob_id": "blob_x", "duration_ms": 60001},
			"语音时长超出范围（1–60000 毫秒）",
		},
		{
			"文字带时长",
			map[string]any{"kind": "text", "text": "hi", "duration_ms": 3000},
			"文字消息不能带 duration_ms",
		},
		{
			"图片带时长",
			map[string]any{"kind": "image", "blob_id": "blob_x", "duration_ms": 3000},
			"图片消息不能带 duration_ms",
		},
		{
			"未知 kind",
			map[string]any{"kind": "video_note", "blob_id": "blob_x"},
			"消息类型不合法",
		},
	}

	for _, c := range cases {
		body := map[string]any{
			"client_msg_id":     "cmid-1",
			"conversation_type": "direct",
			"peer_id":           22,
		}
		for k, v := range c.body {
			body[k] = v
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("%s：序列化请求体失败: %v", c.name, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		app.handleSendMessage(rec, req, store.Account{ID: 11, Username: "alice"})

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s：status = %d，期望 400（body=%s）", c.name, rec.Code, rec.Body.String())
		}
		var resp struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s：解析响应失败: %v（body=%s）", c.name, err, rec.Body.String())
		}
		if resp.Error.Message != c.want {
			t.Fatalf("%s：提示 = %q，期望 %q", c.name, resp.Error.Message, c.want)
		}
		if resp.Error.Code != "invalid_message" {
			t.Fatalf("%s：错误码 = %q，期望 invalid_message", c.name, resp.Error.Code)
		}
	}
}

// TestVoiceMessageViewOmitsDurationForNonVoice 是「旧前端零影响」的断言：
// duration_ms 必须 omitempty，非语音消息下发的 JSON 与 v0.38 逐字节一致。
func TestVoiceMessageViewOmitsDurationForNonVoice(t *testing.T) {
	cipher := newVoiceTestCipher(t)
	app := &App{MsgCipher: cipher}

	row := sealedRow(t, cipher, "msg_t1", "d:1:2", "text", "hi")
	views, err := app.buildMessageViews(t.Context(), []store.MessageRow{row})
	if err != nil {
		t.Fatalf("构造视图失败: %v", err)
	}
	if len(views) != 1 {
		t.Fatalf("视图数量 = %d", len(views))
	}
	if views[0].DurationMS != nil {
		t.Fatalf("文字消息不应带 duration_ms：%v", *views[0].DurationMS)
	}
	raw, err := json.Marshal(views[0])
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	if strings.Contains(string(raw), "duration_ms") {
		t.Fatalf("duration_ms 未 omitempty：%s", raw)
	}
}
