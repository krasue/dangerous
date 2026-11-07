// 已读上报与邀请搜索的接口契约（v0.9.1）。
//
// 两个新接口都有一类共同风险：修的是「用户看到的现象」，很容易只改前端就以为完事。
// 这里同时钉住后端路由、鉴权闸门，以及前端确实调用了它们（源码级契约）。
package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
)

func TestConversationReadRouteRegistered(t *testing.T) {
	src := qaReadRepoFile(t, "server/internal/httpapi/app.go")
	for _, want := range []string{
		`POST /api/v1/conversations/read`,
		`POST /api/v1/rooms/{id}/invite-search`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("app.go 缺少路由 %q", want)
		}
	}
}

// 空会话键必须 400：不校验就等于允许往 read 表塞垃圾行。
func TestMarkConversationReadRejectsEmptyKey(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest("POST", "/api/v1/conversations/read", strings.NewReader(`{"conversation_key":"  "}`))
	rec := httptest.NewRecorder()
	app.handleMarkConversationRead(rec, req, store.Account{ID: 1})
	if rec.Code != 400 {
		t.Fatalf("空 key 应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	code, _ := decodeErr(t, rec.Body.Bytes())
	if code != "invalid_conversation" {
		t.Fatalf("错误码应为 invalid_conversation，实际 %q", code)
	}
}

// 别人的会话不能清角标：Store 为空时能力判定为否，必须落到 403 而不是静默成功。
func TestMarkConversationReadRejectsForeignKey(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest("POST", "/api/v1/conversations/read", strings.NewReader(`{"conversation_key":"d:8:9"}`))
	rec := httptest.NewRecorder()
	app.handleMarkConversationRead(rec, req, store.Account{ID: 1})
	if rec.Code != 403 {
		t.Fatalf("非本人会话应 403，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInviteSearchRejectsBadRoomID(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest("POST", "/api/v1/rooms/0/invite-search", strings.NewReader(`{"q":"ali"}`))
	req.SetPathValue("id", "0")
	rec := httptest.NewRecorder()
	app.handleRoomInviteSearch(rec, req, store.Account{ID: 1})
	if rec.Code != 404 {
		t.Fatalf("非法 room id 应 404，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// 前端契约：进会话必须真的去落服务端读标记。
// 旧实现只有 setState 清零，所以一刷新角标就回来——这正是用户报的问题。
func TestRealtimePostsReadMarker(t *testing.T) {
	src := qaReadRepoFile(t, "web/src/realtime.tsx")
	if !strings.Contains(src, "/conversations/read") {
		t.Fatal("realtime.tsx 没有调用 /conversations/read，未读只会在内存里清零")
	}
	if !strings.Contains(src, `method: 'POST'`) {
		t.Fatal("已读上报必须是 POST")
	}
	// 单会话并发上报要合并，否则一屏消息会打十几次接口。
	if !strings.Contains(src, "readInFlightRef") {
		t.Fatal("缺少同一会话已读上报的合并逻辑")
	}
}

// 邀请对话框必须是「输入即搜」，不能回退到回车才搜。
func TestInviteDialogSearchesAsYouType(t *testing.T) {
	src := qaReadRepoFile(t, "web/src/pages/sub/RoomDetailPage.tsx")
	if !strings.Contains(src, "/invite-search") {
		t.Fatal("邀请对话框没有走 /invite-search（三通道匹配 + 好友优先）")
	}
	if strings.Contains(src, "onSubmit={doInviteSearch}") {
		t.Fatal("邀请搜索仍是回车才触发，用户要打全字才能搜到人")
	}
	if !strings.Contains(src, "already_member") {
		t.Fatal("候选人没有区分“已在群聊”，会让人重复邀请")
	}
}

// 好友资料页要有「邀请加入聊天群」并能选群。
func TestFriendProfileCanInviteToRoom(t *testing.T) {
	src := qaReadRepoFile(t, "web/src/pages/sub/UserProfilePage.tsx")
	for _, want := range []string{"邀请加入聊天群", "/invitations", "invitee_ids"} {
		if !strings.Contains(src, want) {
			t.Fatalf("UserProfilePage.tsx 缺少 %q", want)
		}
	}
}
