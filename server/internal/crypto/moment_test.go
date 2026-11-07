package crypto

import (
	"strings"
	"testing"
)

// 朋友圈正文 / 评论的 AAD 必须与聊天消息互不通用（v0.10.0）。
//
// 复用同一把 MessageCipher 的好处是密钥管理只有一套；风险是密文可能被搬到
// 别的记录上。AAD 绑定是唯一的防线，所以前缀必须不同、且要能把范围收窄到
// 「这条动态 / 这条评论」。
func TestMomentAADNamespaces(t *testing.T) {
	momentAAD := string(MomentAAD("mom_abc"))
	if momentAAD != "moment:mom_abc" {
		t.Fatalf("MomentAAD 期望 moment:mom_abc，实际 %q", momentAAD)
	}
	commentAAD := string(MomentCommentAAD("cmt_def"))
	if commentAAD != "comment:cmt_def" {
		t.Fatalf("MomentCommentAAD 期望 comment:cmt_def，实际 %q", commentAAD)
	}
	// 与消息 / 图片的命名空间不能撞。
	for _, other := range []string{
		string(MessageAAD("d:1:2", "msg_x")),
		string(ImageAAD("blob_x")),
	} {
		if strings.HasPrefix(momentAAD, other) || strings.HasPrefix(commentAAD, other) {
			t.Errorf("朋友圈 AAD %q / %q 与既有命名空间 %q 冲突", momentAAD, commentAAD, other)
		}
	}

	// 同一 moment_id 下两条评论的 AAD 必须不同，否则评论之间可以互换密文。
	if string(MomentCommentAAD("cmt_1")) == string(MomentCommentAAD("cmt_2")) {
		t.Error("两条不同评论的 AAD 相同，评论密文可以互相调换")
	}

	// 真正封一次再解一次，确认绑定生效。
	mc, err := NewMessageCipher(strings.Repeat("ab", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败：%v", err)
	}
	sealed, err := mc.Seal([]byte("今天很好"), MomentAAD("mom_abc"))
	if err != nil {
		t.Fatalf("加密失败：%v", err)
	}
	if _, err := mc.Open(sealed, MomentAAD("mom_other")); err == nil {
		t.Error("换了 moment_id 仍能解密，AAD 绑定形同虚设")
	}
	plain, err := mc.Open(sealed, MomentAAD("mom_abc"))
	if err != nil || string(plain) != "今天很好" {
		t.Fatalf("正常解密失败：%v / %q", err, plain)
	}
}

// 朋友圈 ID 必须带独立前缀、互不重复，且不能是可被枚举的自增数字。
func TestMomentIDsAreRandomAndPrefixed(t *testing.T) {
	seen := make(map[string]struct{}, 200)
	for i := 0; i < 200; i++ {
		id, err := NewMomentID()
		if err != nil {
			t.Fatalf("生成 moment_id 失败：%v", err)
		}
		if !strings.HasPrefix(id, "mom_") || len(id) < 20 {
			t.Fatalf("moment_id 形状不对：%q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("moment_id 重复：%q", id)
		}
		seen[id] = struct{}{}
	}
	for i := 0; i < 50; i++ {
		id, err := NewCommentID()
		if err != nil {
			t.Fatalf("生成 comment_id 失败：%v", err)
		}
		if !strings.HasPrefix(id, "cmt_") {
			t.Fatalf("comment_id 形状不对：%q", id)
		}
	}
}
