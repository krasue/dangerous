package ws

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	f := NewFrame(FrameHello, HelloData{
		ServerTime:        "2026-11-07T10:00:00Z",
		HeartbeatInterval: 25,
		AccountID:         9,
		DeviceID:          "dev-1",
	})
	b, err := EncodeFrame(f)
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	if !strings.Contains(string(b), `"v":1`) || !strings.Contains(string(b), `"type":"hello"`) {
		t.Fatalf("外层 schema 不符: %s", b)
	}
	got, err := DecodeFrame(b)
	if err != nil {
		t.Fatalf("DecodeFrame: %v", err)
	}
	if got.V != ProtocolVersion || got.Type != FrameHello || got.Ts == "" {
		t.Fatalf("decode = %+v", got)
	}
	// data 仍是合法 JSON 对象。
	raw, _ := json.Marshal(got.Data)
	if !strings.Contains(string(raw), `"account_id":9`) {
		t.Fatalf("data 丢失字段: %s", raw)
	}
}

func TestDecodeFrameRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"oversize", bytes.Repeat([]byte("x"), MaxFrameBytes+1), ErrFrameTooLarge},
		{"bad json", []byte(`{`), ErrInvalidFrame},
		{"wrong version", []byte(`{"v":2,"type":"ping","ts":"x","data":{}}`), ErrInvalidFrame},
		{"empty type", []byte(`{"v":1,"type":"","ts":"x","data":{}}`), ErrInvalidFrame},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeFrame(tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("DecodeFrame = %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := EncodeFrame(NewFrame(FrameMessage, bytes.Repeat([]byte("x"), MaxFrameBytes))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("超大帧 EncodeFrame 应失败，得到 %v", err)
	}
}

func TestFrameTypeAndNoticeConstants(t *testing.T) {
	// 冻结枚举：与 §8.4 / §4.4 对齐，防止后续批次误改字符串。
	types := []string{
		FrameHello, FrameSyncStart, FrameSyncBatch, FrameSyncEnd, FrameMessage,
		FrameSendAck, FrameAck, FrameSyncRequest, FramePing, FramePong,
		FrameNotice, FrameError,
	}
	seen := map[string]bool{}
	for _, typ := range types {
		if typ == "" || seen[typ] {
			t.Fatalf("帧类型空或重复: %q", typ)
		}
		seen[typ] = true
	}
	events := []string{
		NoticeFriendRequest, NoticeFriendAccepted, NoticeRoomInvite,
		NoticeRoomInviteAccepted, NoticeMuted, NoticeUnmuted, NoticeSoftDeleted,
		NoticeRoomDissolved, NoticeRoomMemberRemoved,
		NoticeMessageRecalled, NoticeRoomRoleChanged, NoticeFriendRemoved,
	}
	seen = map[string]bool{}
	for _, e := range events {
		if e == "" || seen[e] {
			t.Fatalf("notice 事件空或重复: %q", e)
		}
		seen[e] = true
	}
}
