package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

// 消息密文封装（§8.3）：
//
//	ciphertext = 0x01|0x02 版本号(1B) ‖ nonce(12B, crypto/rand) ‖ AES-256-GCM(plaintext, aad)
//	encKey     = HKDF-SHA256(master, salt=nil, info="dangerous/message-enc/v1", 32B)
//	context    = "message:<conversation_key>:<message_id>" | "image:<blob_id>"
//
// 与 PhoneCipher 用不同 HKDF info 做命名空间隔离，且强制由 config 保证两把
// master KEK 不相等。每次 Seal 生成全新随机 nonce，绝不复用。落库只存密文；
// 服务端可解密用于敏感词替换 / 补推 / 合规查看（本版本不提供 E2EE 承诺）。
const (
	// MessageKeyVersion1 是初始 KEK 的密文版本号。
	MessageKeyVersion1 byte = 0x01
	// MessageKeyVersion2 是轮换后新 KEK 的密文版本号（旧 KEK 仍为版本 1，可回退解密）。
	MessageKeyVersion2 byte = 0x02

	messageHKDFInfo = "dangerous/message-enc/v1"
	messageKeyLen   = 32
	messageNonceLen = 12
	messageHeader   = 1 + messageNonceLen
)

var (
	// ErrMessageKEKInvalid 表示 hex KEK 非法或长度不是 32 字节。
	ErrMessageKEKInvalid = errors.New("message KEK must be 32-byte hex")
	// ErrMessageCipherShort 表示密文短于版本前缀 + nonce。
	ErrMessageCipherShort = errors.New("message ciphertext too short")
	// ErrMessageKeyVersion 表示密文版本号在当前 keyring 中不存在。
	ErrMessageKeyVersion = errors.New("unknown message key version")
	// ErrMessageAuth 表示 AES-GCM 认证失败（密文或 AAD 被篡改 / 密钥不匹配）。
	ErrMessageAuth = errors.New("message authentication failed")
)

// MessageCipher 提供消息 / 图片密文的加解密，支持新旧双密钥回退。
// 所有方法并发安全（只读 keyring 与 AEAD 实例；AEAD.Seal/Open 本身并发安全）。
type MessageCipher struct {
	keyring       map[byte]cipher.AEAD
	activeVersion byte
}

// NewMessageCipher 从 hex 编码的 32 字节 master KEK 构造密码器。
//   - hexKEK       当前 active KEK，必填；Seal 一律用它加密。
//   - hexOldKEK    轮换期旧 KEK，可为空；非空时 keyring 同时装载 {1: old, 2: new}，
//     新密文写版本 2，历史版本 1 密文仍可用旧 KEK 解开。hexKEK == hexOldKEK 时
//     视为配置错误，直接返回错误（避免轮换名存实亡）。
func NewMessageCipher(hexKEK, hexOldKEK string) (*MessageCipher, error) {
	if hexKEK == "" {
		return nil, fmt.Errorf("%w: active KEK is empty", ErrMessageKEKInvalid)
	}
	activeAEAD, err := messageAEAD(hexKEK)
	if err != nil {
		return nil, fmt.Errorf("active KEK: %w", err)
	}

	mc := &MessageCipher{
		keyring:       make(map[byte]cipher.AEAD, 2),
		activeVersion: MessageKeyVersion1,
	}
	if hexOldKEK == "" {
		mc.keyring[MessageKeyVersion1] = activeAEAD
		return mc, nil
	}
	if hexOldKEK == hexKEK {
		return nil, fmt.Errorf("%w: old KEK equals active KEK", ErrMessageKEKInvalid)
	}
	oldAEAD, err := messageAEAD(hexOldKEK)
	if err != nil {
		return nil, fmt.Errorf("old KEK: %w", err)
	}
	mc.keyring[MessageKeyVersion1] = oldAEAD
	mc.keyring[MessageKeyVersion2] = activeAEAD
	mc.activeVersion = MessageKeyVersion2
	return mc, nil
}

// KeyVersion 返回当前 Seal 写入的版本号，用于落 messages.key_version /
// image_blobs.key_version（SMALLINT）。
func (c *MessageCipher) KeyVersion() int { return int(c.activeVersion) }

// Seal 用 active 密钥加密 plaintext，密文首字节写入版本号并以 aad 作附加认证数据。
// 同一 (plaintext, aad) 两次调用产生不同密文（每次全新 12B 随机 nonce）。
func (c *MessageCipher) Seal(plaintext, aad []byte) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: nil cipher", ErrMessageAuth)
	}
	aead, ok := c.keyring[c.activeVersion]
	if !ok {
		return nil, fmt.Errorf("%w: active version %d", ErrMessageKeyVersion, c.activeVersion)
	}
	nonce := make([]byte, messageNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate message nonce: %w", err)
	}
	out := make([]byte, messageHeader, messageHeader+len(plaintext)+aead.Overhead())
	out[0] = c.activeVersion
	copy(out[1:], nonce)
	return aead.Seal(out, nonce, plaintext, aad), nil
}

// Open 先读密文首字节选密钥（支持 old/new 双密钥回退），再以 aad 认证解密。
// aad 必须与 Seal 时完全一致，否则返回 ErrMessageAuth，杜绝密文跨记录调换。
func (c *MessageCipher) Open(ciphertext, aad []byte) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: nil cipher", ErrMessageAuth)
	}
	if len(ciphertext) < messageHeader {
		return nil, ErrMessageCipherShort
	}
	version := ciphertext[0]
	aead, ok := c.keyring[version]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrMessageKeyVersion, version)
	}
	nonce := ciphertext[1:messageHeader]
	body := ciphertext[messageHeader:]
	plaintext, err := aead.Open(nil, nonce, body, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMessageAuth, err)
	}
	return plaintext, nil
}

// messageAEAD 把 hex master KEK 解码后经 HKDF 派生 32B 子密钥并构造 AES-256-GCM。
func messageAEAD(hexKEK string) (cipher.AEAD, error) {
	master, err := hex.DecodeString(hexKEK)
	if err != nil {
		return nil, fmt.Errorf("%w: not hex", ErrMessageKEKInvalid)
	}
	if len(master) != messageKeyLen {
		return nil, fmt.Errorf("%w: got %d bytes", ErrMessageKEKInvalid, len(master))
	}
	key := deriveKey(master, []byte(messageHKDFInfo), messageKeyLen)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new AES cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

// MessageAAD 生成消息密文的上下文绑定串：message:<conversation_key>:<message_id>。
// AAD 不加密、不落库，仅参与 GCM 认证，防止同一密文被搬到别的会话/消息。
func MessageAAD(conversationKey, messageID string) []byte {
	return []byte("message:" + conversationKey + ":" + messageID)
}

// ImageAAD 生成图片 blob 密文的上下文绑定串：image:<blob_id>。
func ImageAAD(blobID string) []byte {
	return []byte("image:" + blobID)
}

// MomentAAD 生成朋友圈正文密文的上下文绑定串：moment:<moment_id>。
// 与消息同一套 MessageCipher / KEK，只是 AAD 命名空间不同 —— 密文无法在
// 「聊天消息」与「朋友圈正文」之间互相搬运。
func MomentAAD(momentID string) []byte {
	return []byte("moment:" + momentID)
}

// MomentCommentAAD 生成朋友圈评论密文的上下文绑定串：comment:<comment_id>。
// 绑到评论自己的 ID 而非 moment_id：同一动态下的两条评论也不能互换密文。
func MomentCommentAAD(commentID string) []byte {
	return []byte("comment:" + commentID)
}

// ArticleAAD 生成公众号文章某个字段密文的上下文绑定串：article:<article_id>:<field>
// （v0.33.0 / P5-3）。
//
// 🔴 必须带 field：标题、摘要、正文是三个独立密文，若只绑 article_id，
// 三者之间可以互换（把正文塞进标题列、或把摘要当正文喂给渲染器都验得过）。
// 这类"搬运"不会破坏保密性，但会让服务端读到错位的内容并原样发给用户 ——
// 那是最难查的一类故障：数据在、能解开、就是不对。
func ArticleAAD(articleID, field string) []byte {
	return []byte("article:" + articleID + ":" + field)
}

// ArticleCommentAAD 生成公众号评论密文的上下文绑定串：artcomment:<comment_id>（v0.38.0）。
//
// 🔴 命名空间**不能**复用 MomentCommentAAD 的 `comment:`。两者都是评论，
// 但归属两个不同的功能域：共用命名空间意味着一条朋友圈评论的密文可以
// 被塞进 article_comments 并被正常解开 —— AAD 的全部价值就是让这种搬运
// 在解密时失败，而不是靠上层代码记得去比前缀。
func ArticleCommentAAD(commentID string) []byte {
	return []byte("artcomment:" + commentID)
}

// BotCredentialAAD 生成机器人凭据密文的上下文绑定串：
// botcred:<bot_id>:<slot>:<field>（v0.19.0 / D9）。
//
// 与 MessageAAD / MomentAAD 用同一套 MessageCipher 与 KEK，只是 AAD 命名空间不同：
// 机器人 API Key / 自定义请求头的密文无法搬到消息、朋友圈，也无法跨机器人 / 跨槽位 /
// 跨字段互换（GCM 认证会失败）。field 取 "api_key" / "headers"。
func BotCredentialAAD(botID int64, slot int, field string) []byte {
	return []byte(fmt.Sprintf("botcred:%d:%d:%s", botID, slot, field))
}

// PersonaAAD 生成角色卡某个字段密文的上下文绑定串：
// persona:<bot_id>:<persona_id>:<field>（v0.47.0 / P1，设计 §4）。
// field 取 "body"（整份 md 原文）/ "parsed"（解析后分区 JSON）/ "front"（front-matter 规范化 JSON）。
//
// 🔴 命名空间为什么必须与 BotCredentialAAD 分开：
//
//	`botcred:` 保护的是一条 API Key 与自定义请求头 —— 那是**出站调用要用的凭据**；
//	`persona:` 保护的是一份人设正文 —— 那是**入站要拼进 prompt 的内容**。
//	两者共用一套 MessageCipher 与 KEK，若命名空间相同，一条 bot 凭据的密文就可以
//	被搬进 bot_personas.body_cipher，并在解密时**正常通过 GCM 认证**：
//	结果是「角色卡正文里出现了一段 API Key」或反过来「出站请求带着人设正文去鉴权」。
//	这类搬运不破坏保密性（都还是密文），却让错误的内容流到了最不该去的两个地方 ——
//	一个进 prompt（可被模型复述出来），一个进 Authorization 头（直接泄漏给上游厂商）。
//
//	同理，persona_id 也必须在 AAD 里：同一 bot 的多张卡（含历史版本）之间
//	不能互换密文，否则「切回上一版人设」这件事会变成「读到另一张卡的正文」。
func PersonaAAD(botID, personaID int64, field string) []byte {
	return []byte(fmt.Sprintf("persona:%d:%d:%s", botID, personaID, field))
}

// LearnAAD 生成学习条目某个字段密文的上下文绑定串：
// learn:<bot_id>:<item_id>:<field>（v0.51.0，迁移 0041）。
// field 取 "body"（正文）/ "title"（标题；无标题时该列整列为 NULL，不产生密文）。
//
// 🔴 命名空间为什么必须与 persona: / botcred: / message: 分开：
//
//	学习条目的正文是**会被拼进 prompt 的一段内容**，与角色卡正文同类，
//	但它跟角色卡的生命周期、权限、检索路径完全不同。共用命名空间意味着
//	一张角色卡的 body_cipher 可以被搬进 bot_learning_items.body_cipher
//	并在解密时**正常通过 GCM 认证** —— 结果是「人设里的一段话变成了某个人的
//	记忆」，而两者在管理端看起来都只是「一条内容」，谁也不会去比对来源。
//
//	item_id 必须在 AAD 里：条目被归档后重新喂同样一条会拿到新 id，
//	旧行的密文不该能解到新行上（否则「删了又加」之后读到的是上一版的字节）。
//
//	title / body 分两个 field：两列互换会「形状对、内容错」——
//	不破坏保密性，却让标题栏显示正文、prompt 里出现标题，最难查。
func LearnAAD(botID, itemID int64, field string) []byte {
	return []byte(fmt.Sprintf("learn:%d:%d:%s", botID, itemID, field))
}

// ExtractAAD 生成抽取管线提示词密文的上下文绑定串：
// extract:<bot_id>:<field>（v0.52.0，迁移 0042）。
// field 目前只有 "prompt"（运营方写的抽取提示词）。
//
// 🔴 命名空间为什么必须与 persona: / botcred: / learn: 分开：
//
//	抽取提示词是**运营方的产品内容**（决定「什么算值得记住的事」），
//	与角色卡正文同类但用途不同。共用命名空间意味着一条 bot 凭据的密文或
//	一张角色卡的正文可以被搬进 prompt_cipher 并在解密时**正常通过 GCM 认证**，
//	然后它会作为 system 发给上游厂商 —— 而管理端看到的只是「已配置提示词」。
//
//	这里没有 field 之外的 id（不像 learn: 带 item_id）：一个机器人只有一份
//	提示词，bot_id + field 已经唯一确定「哪一份」。
func ExtractAAD(botID int64, field string) []byte {
	return []byte(fmt.Sprintf("extract:%d:%s", botID, field))
}
