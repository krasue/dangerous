// 聊天窗口（v0.9.0 重做气泡区）。
//
// 本轮修的三处「装好了没通电」：
//   1. 群聊不渲染发送者 —— 5 人以上房间分不清谁在说话（只用了 m.sender 判左右）；
//   2. 历史只能看最近 50 条 —— 后端 before 游标 + has_more 一直可用，页面从不调用；
//   3. 时间无处可看 —— 气泡不渲染任何时间字段，找一句话要凭记忆。
//
// 分页的实现要点是「滚动锚点」：向前插入历史时必须把 scrollTop 补偿相同的增量，
// 否则内容一插入视图就跳回顶部，用户永远追不上自己刚才看的那条。
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, KeyboardEvent as ReactKeyboardEvent, ReactNode } from 'react';
import { api } from '../../api';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { BOT_PRIVACY_NOTICE } from './admin/botApi';
import { Avatar } from '../../components/Avatar';
import { ImageMessage } from '../../components/ImageMessage';
import { ActionSheet } from '../../components/ActionSheet';
import { useLongPress } from '../../components/useLongPress';
import { CHAT_IMAGE_OPTIONS, compressImage, uploadImage } from '../../upload';
import { copyText } from '../../clipboard';
import { newId } from '../../uuid';
// v0.39.0 语音消息：录制条 / 播放气泡 / 能力判定 / 上行，全部来自 src/av
// （那一层是 `npm run test:av` 覆盖的纯逻辑，本页只负责把它们接起来）。
import { VoiceRecorderBar } from '../../av/VoiceRecorderBar';
import { VoiceMessage, formatVoiceDuration } from '../../av/VoiceMessage';
import { uploadVoice } from '../../av/recorder';
import type { VoiceClip, VoiceRecordError } from '../../av/recorder';
import { voicePlayer } from '../../av/player';
import { useAvCapability } from '../../av/useAvCapability';
// v0.41.0 微信式输入栏：按住说话 + 「+」面板。
// 通话状态与动作仍走 `useCall()`（CallProvider 已挂在 MainLayout 里）。
import { HoldToTalk } from '../../av/HoldToTalk';
import { PlusPanel } from '../../av/PlusPanel';
import { useCall } from '../../av/CallProvider';
import type { MediaType } from '../../av/callMachine';
import type {
  MentionView,
  MessageView,
  QuotedMessageView,
  RoomMemberBrief,
} from '../../types';
import type { OpenChatParams } from '../../realtime';

/** 相邻两条消息间隔超过该值时插入时间分隔（与微信的会话节奏一致）。 */
const TIME_GAP_MS = 5 * 60 * 1000;
/** 距底部小于该像素即视为「贴底」，新消息才自动滚到底。 */
const STICK_THRESHOLD_PX = 80;
/** 草稿按会话键存 localStorage：切换会话再回来，打了一半的字还在。 */
const DRAFT_PREFIX = 'dangerous.draft.';

/**
 * 正在发送的照片。压缩完成后立刻用本地 objectURL 显示，不等服务器回包：
 * 手机照片压缩 + 公网上行要几秒，中间空着会让人以为没发出去。
 */
interface PendingPhoto {
  url: string;
  /** 0–1 的上行进度。 */
  progress: number;
  blob: Blob;
  failed: boolean;
}

/**
 * 正在发送（或发送失败）的语音。
 *
 * 和 `PendingPhoto` 同一个理由：上行要几秒，中间必须有个东西在屏幕上，
 * 否则用户会以为「按了松手什么都没发生」，然后录第二遍。
 */
interface PendingVoice {
  clip: VoiceClip;
  /** 录制侧测得的时长；服务端 `duration_ms` 与气泡上的 `N″` 都用它。 */
  durationMs: number;
  /** 0–1 的上行进度。 */
  progress: number;
  failed: boolean;
}

/**
 * 录制被取消的来源。
 *
 * `gesture` / `background` / `error` 三种与 `VoiceRecorderBar` 的 `onCancelled`
 * 逐字一致（那个组件只会发这三种）；`short` 是 v0.41.0「按住说话」独有的：
 * 手指只点了一下（<1s），录制侧直接丢弃，不产生上传。
 * 参数类型是**更宽**的联合，所以同一个处理函数仍然能喂给 `VoiceRecorderBar`
 * （形参逆变：收得更宽的函数可以顶替收得更窄的）。
 */
type VoiceCancelReason = 'gesture' | 'background' | 'error' | 'short';

/**
 * 录音失败码 → 用户读的一句话。
 *
 * 与 `AvCapability.text`（`pipeline.ts:CODE_TEXT`）刻意分开写：那一份讲的是
 * 「这台设备**能不能**录音」（渲染入口时就要知道），这一份讲的是「**这一次**
 * 录失败了」（拿到 `VoiceRecorderError.code` 之后才知道）。两者的触发时机不同，
 * 合成一份必然出现「因为一次 device_busy，入口从此变成禁用」。
 * 文案本身与 CODE_TEXT 对齐，避免同一个原因两套说法。
 */
const VOICE_ERROR_TEXT: Record<VoiceRecordError, string> = {
  codec_unsupported: '当前浏览器不支持可用的录音格式，只能发文字',
  perm_denied_mic: '麦克风权限被拒绝，请在浏览器设置里允许后重试',
  no_mic_device: '没有检测到可用的麦克风',
  device_busy: '麦克风正被其它应用占用，稍后重试',
  unknown: '录音失败，请重试',
};

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

function dividerText(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const sameDay = d.toDateString() === now.toDateString();
  if (sameDay) return hm;
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  if (d.toDateString() === yesterday.toDateString()) return `昨天 ${hm}`;
  if (d.getFullYear() === now.getFullYear()) return `${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
  return `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
}

function shouldShowDivider(prev: MessageView | undefined, cur: MessageView): boolean {
  if (!prev) return true;
  const a = new Date(prev.created_at).getTime();
  const b = new Date(cur.created_at).getTime();
  if (Number.isNaN(a) || Number.isNaN(b)) return false;
  if (new Date(prev.created_at).toDateString() !== new Date(cur.created_at).toDateString()) return true;
  return b - a > TIME_GAP_MS;
}

/**
 * @ 提及的「边界」断言：用户名的下一个字符必须是空白 / 终止符，或是文本结尾。
 * 与服务端 `internal/mention` 的终止符集保持一致（少了这条断言，@abc 会把 @abcd
 * 的前三个字符高亮成蓝色，看起来像两个人）。
 *
 * JS 的 \s 已包含 U+3000，但这里仍显式列出，避免以后有人把 \s 换成更窄的字符类。
 */
const MENTION_BOUNDARY = `[\\s\\u3000,，、。!！?？;；:：()（）\\[\\]{}「」《》…~～·"']`;

/** 转义正则元字符：username 允许 `.` `-` `_`，不转义会把 `.` 当成通配符。 */
function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/**
 * 用「本消息确实 @ 到的用户名」构造高亮正则。
 *
 * 两个关键点：
 *  1. 长用户名优先（按长度倒序拼 alternation）—— @abcd 与 @abc 同时存在时先试长的；
 *  2. 每个候选都跟一条边界断言 —— 保证 @abcd 里的 @abc **不会**被部分命中。
 *     哪怕短名先匹配成功，断言也会因为后面跟着 `d` 而失败，正则自动回溯到长的那个。
 */
function buildMentionRegExp(mentions: MentionView[]): RegExp | null {
  const names: string[] = [];
  for (const m of mentions) {
    const u = (m.username || '').trim();
    if (u && names.indexOf(u) < 0) names.push(u);
  }
  if (names.length === 0) return null;
  names.sort((a, b) => b.length - a.length);
  const alts = names.map(escapeRegExp).join('|');
  return new RegExp('@(?:' + alts + ')(?=' + MENTION_BOUNDARY + '|$)', 'g');
}

/**
 * 把正文按 @ 提及切分成「文本 + <mark>」片段。
 *
 * 刻意不用 dangerouslySetInnerHTML（外部文本进 DOM 的唯一合法方式是 React 文本节点），
 * 也不用 String.replaceAll（浏览器兼容铁律），而是手写 exec 扫描。
 * mentions 为空时原样返回纯文本 —— 绝大多数消息走这条零开销快路径。
 */
function renderMessageText(text: string, mentions?: MentionView[]): ReactNode {
  const list = mentions ?? [];
  if (!text || list.length === 0) return text;
  const re = buildMentionRegExp(list);
  if (!re) return text;

  const out: ReactNode[] = [];
  let last = 0;
  let hit = re.exec(text);
  let guard = 0;
  while (hit !== null && guard < 300) {
    guard++;
    const start = hit.index;
    if (start > last) out.push(text.slice(last, start));
    out.push(
      <mark className="mention" key={`mention-${start}`}>
        {hit[0]}
      </mark>,
    );
    last = start + hit[0].length;
    if (hit[0].length === 0) re.lastIndex++; // 防御：空匹配会死循环
    hit = re.exec(text);
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

/**
 * 按「字符」截断（Array.from 按 Unicode 码点切）。
 * 不用 String.slice：它按 UTF-16 单元切，会把 emoji 的代理对切成两半。
 */
function truncateRunes(s: string, limit: number): string {
  const chars = Array.from(s);
  if (chars.length <= limit) return s;
  return chars.slice(0, limit).join('') + '…';
}

/** 引用块（气泡内）：显示被引用消息的发送者 + 摘要。点它不做任何事，也不挂长按。 */
function QuotePreview({ quoted }: { quoted: QuotedMessageView }) {
  const name = quoted.sender ? quoted.sender.nickname || quoted.sender.username : '未知';
  const body = quoted.recalled
    ? '原消息已撤回'
    : quoted.kind === 'image'
      ? '[图片]'
      : quoted.kind === 'voice'
        ? '[语音]'
        : quoted.text;
  return (
    <div className={`msg-quote${quoted.recalled ? ' msg-quote--recalled' : ''}`}>
      <span className="msg-quote-name">{name}</span>
      <span className="msg-quote-text">{body}</span>
    </div>
  );
}

/** 撤回窗口，与服务端 store.RecallMessage 里的 2 分钟保持一致。 */
const RECALL_WINDOW_MS = 2 * 60 * 1000;

/**
 * 常用表情。刻意只用 Unicode 字符，不用图片表情包：
 *  · 走现有的 text 密文通道，不需要新 kind、不需要迁移；
 *  · 跟着系统字体走，老设备上不会因为缺图片空出一块；
 *  · 对方即使没有对应字形，也能看到系统给的兜底方块，而不是永远加载中的图。
 */
const EMOJIS = [
  '😀', '😁', '😂', '🤣', '😊', '😍', '😘', '😜',
  '🤔', '🤨', '😐', '😶', '🙄', '😏', '😒', '😔',
  '😞', '😣', '😖', '😫', '😤', '😡', '🤯', '😳',
  '🥺', '😭', '😢', '😥', '😓', '🤗', '🤝', '👍',
  '👎', '👌', '✌️', '🙏', '💪', '👏', '🎉', '🎊',
  '🔥', '💯', '⭐️', '✨', '❤️', '💔', '🌹', '🌞',
  '🌙', '☕️', '🍺', '🍚', '🍜', '🍉', '🍎', '🎂',
  '🎁', '🚀', '⚽️', '🏀', '✅', '❌', '👀', '💤',
];
const EMOJI_RECENT_KEY = 'dangerous.emoji.recent';
const EMOJI_RECENT_MAX = 16;

function loadRecentEmoji(): string[] {
  try {
    const raw = localStorage.getItem(EMOJI_RECENT_KEY);
    if (!raw) return [];
    const arr = JSON.parse(raw) as unknown;
    if (!Array.isArray(arr)) return [];
    return arr.filter((x): x is string => typeof x === 'string').slice(0, EMOJI_RECENT_MAX);
  } catch {
    return [];
  }
}

/**
 * 复制文本。抽到 src/clipboard.ts 是因为管理后台的一次性口令也要复制 ——
 * 两处都要处理「老内核没有 navigator.clipboard」这个坑，不该各写一遍。
 */

interface MessageItemProps {
  m: MessageView;
  mine: boolean;
  isRoom: boolean;
  senderName: string;
  myAvatar: string | null;
  myName: string;
  onOpenImage: () => void;
  onRecall: () => void;
  onDelete: () => void;
  /** v0.20.0：把这条消息设为「正在引用的目标」。 */
  onQuote: () => void;
  onToast: (msg: string) => void;
}

/**
 * 一条消息。长按弹菜单：引用 / 复制 / 撤回（自己的、2 分钟内）/ 删除（仅本机）。
 *
 * 拆成独立组件不是为了复用，而是因为 useLongPress 是 hook ——
 * 在 messages.map 里直接调 hook 会违反 hooks 规则（数量随消息条数变化）。
 */
function MessageItem({
  m, mine, isRoom, senderName, myAvatar, myName, onOpenImage, onRecall, onDelete, onQuote, onToast,
}: MessageItemProps) {
  const [sheetOpen, setSheetOpen] = useState(false);
  const lp = useLongPress(() => setSheetOpen(true));

  // 已撤回：不画气泡，居中一条灰字（与时间分隔同一节奏），
  // 这样它既不像一条正常消息，也还能看出「这里原本有条消息」。
  if (m.recalled) {
    return (
      <div className="msg-recalled">
        <span>{mine ? '你撤回了一条消息' : `${senderName} 撤回了一条消息`}</span>
      </div>
    );
  }

  const createdMs = new Date(m.created_at).getTime();
  const canRecall =
    mine && m.kind !== 'system' && !Number.isNaN(createdMs) &&
    Date.now() - createdMs <= RECALL_WINDOW_MS;
  const isImage = m.kind === 'image' && !!m.blob_id;
  // 语音：kind 是唯一判据（服务端只在 kind==='voice' 时才下发 duration_ms）。
  // blob_id 为空 = 已被撤回 / 已清理，此时按普通文本兜底，不画一个点不动的播放器。
  const isVoice = m.kind === 'voice' && !!m.blob_id;
  // v0.19.0 / R7：机器人 sender 恒定展示「AI」标识，不可关闭。
  const fromBot = !!m.sender?.is_bot;

  // v0.20.0：引用对所有未撤回消息开放（图片也能引用 —— 引用的是「那条图」，
  // 不是图里的文字）。已撤回的消息在上面就 return 了，天然进不来。
  // 菜单顺序：引用 → 复制 → 撤回 → 删除。
  const actions = [];
  actions.push({ key: 'quote', label: '引用', onSelect: onQuote });
  // 图片没有正文、语音的正文是服务端合成的「[语音] N″」——两者都不该出现「复制」。
  if (!isImage && !isVoice) {
    actions.push({
      key: 'copy',
      label: '复制',
      onSelect: () => {
        void copyText(m.text).then((ok) => onToast(ok ? '已复制' : '复制失败，请长按文字手动选择'));
      },
    });
  }
  if (canRecall) {
    actions.push({
      key: 'recall',
      label: '撤回',
      hint: '2 分钟内',
      danger: true,
      onSelect: onRecall,
    });
  }
  actions.push({
    key: 'delete',
    label: '删除',
    hint: '仅本机',
    danger: true,
    onSelect: onDelete,
  });

  return (
    <>
      <div className={`msg-row ${mine ? 'mine' : 'other'}`}>
        {!mine && (
          <Avatar objectKey={m.sender?.avatar_object ?? null} name={senderName} size={34} />
        )}
        <div className="msg-main">
          {!mine && isRoom && (
            <div className="msg-sender">
              {senderName}
              {fromBot && <span className="bot-ai-chip">AI</span>}
            </div>
          )}
          {!mine && !isRoom && fromBot && (
            <div className="msg-sender"><span className="bot-ai-chip">AI</span></div>
          )}
          <div
            className={`bubble lp-target${isImage ? ' bubble--img' : ''}${isVoice ? ' bubble--voice' : ''}`}
            {...lp.handlers}
          >
            {/* 引用块永远在内容上方，图片消息也一样（否则「引用了哪张图」看不出来）。 */}
            {m.quoted && <QuotePreview quoted={m.quoted} />}
            {isImage ? (
              <ImageMessage
                blobId={m.blob_id!}
                onClick={() => {
                  // 长按弹出的菜单与「点开大图」不能同时发生。
                  if (lp.consume()) return;
                  onOpenImage();
                }}
              />
            ) : isVoice ? (
              /* 语音的点击已经在 VoiceMessage 内部（单例播放器），所以这里用
                 **捕获阶段**挡掉长按之后浏览器补的那个 click —— 长按要出菜单，
                 不该顺带播一下。冒泡阶段拦不住：那时 inner 的 onClick 已经跑完。 */
              <span
                className="av-voice-hit"
                onClickCapture={(e) => {
                  if (lp.consume()) {
                    e.stopPropagation();
                    e.preventDefault();
                  }
                }}
              >
                <VoiceMessage
                  blobId={m.blob_id!}
                  durationMs={typeof m.duration_ms === 'number' ? m.duration_ms : 0}
                  mine={mine}
                />
              </span>
            ) : (
              <span className="bubble-text">{renderMessageText(m.text, m.mentions)}</span>
            )}
          </div>
        </div>
        {mine && <Avatar objectKey={myAvatar} name={myName} size={34} />}
      </div>
      <ActionSheet
        open={sheetOpen}
        onClose={() => setSheetOpen(false)}
        actions={actions}
      />
    </>
  );
}

export default function ChatWindowPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  // 能力判定（ARCH-AV §2.8.4 的唯一入口）：本页只问「语音消息这一维能不能用」，
  // 不自己读 MediaRecorder / permissions —— 入口按钮与探测页必须得出同一份结论。
  const av = useAvCapability();
  const voiceCap = av.voiceMsg;
  // 通话状态与动作。只读 `phase` 和一个 dispatch 入口 —— 本页不自己拼通话状态。
  const call = useCall();

  const [key, setKey] = useState('');
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [muted, setMuted] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [pendingPhoto, setPendingPhoto] = useState<PendingPhoto | null>(null);
  // v0.39.0 语音：`recording` 为 true 时挂载录制浮层（它自己 portal 到 body 并开始录）。
  const [recording, setRecording] = useState(false);
  const [pendingVoice, setPendingVoice] = useState<PendingVoice | null>(null);
  const [hasMore, setHasMore] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [sendFailed, setSendFailed] = useState(false);
  const [emojiOpen, setEmojiOpen] = useState(false);
  // v0.41.0 微信式输入栏：
  //   · `voiceMode` —— 输入框与「按住 说话」二选一（切换键决定，**不清空草稿**）；
  //   · `plusOpen`  —— 「+」面板，与表情面板**互斥**（微信里两者抢同一块空间）。
  const [voiceMode, setVoiceMode] = useState(false);
  const [plusOpen, setPlusOpen] = useState(false);
  const [recentEmoji, setRecentEmoji] = useState<string[]>(() => loadRecentEmoji());
  const [hint, setHint] = useState('');
  const [announceOpen, setAnnounceOpen] = useState(false);
  // v0.20.0：引用目标（长按菜单「引用」设置）与 @ 选择器状态。
  const [quoteTarget, setQuoteTarget] = useState<MessageView | null>(null);
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionKeyword, setMentionKeyword] = useState('');
  const [mentionItems, setMentionItems] = useState<RoomMemberBrief[]>([]);
  const [mentionActive, setMentionActive] = useState(0);
  // @ 的替换区间（text 里从 '@' 到光标）。用 ref 而不是 state：选中候选的那一刻
  // 必须读到**当下**的区间，state 的异步更新会拿到上一次的值。
  const mentionRangeRef = useRef<{ start: number; end: number } | null>(null);
  // 输入区容器：用于「点 input 之外关闭 @ 选择器」的命中判定。
  const composeRef = useRef<HTMLDivElement | null>(null);
  // 重试必须复用同一个 client_msg_id，否则服务端幂等键失效 → 重复消息。
  const pendingIdRef = useRef<string | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  // 「拍摄」用独立 input：`capture="environment"` 才会直接起相机，
  // 和相册选图（`fileRef`）是两个不同的用户意图，不能共用同一个 input。
  const cameraRef = useRef<HTMLInputElement | null>(null);
  const textRef = useRef<HTMLInputElement | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  // 滚动锚点：向前插入历史前记录 scrollHeight，插入后按增量补偿 scrollTop。
  const anchorHeightRef = useRef<number | null>(null);
  const stickBottomRef = useRef(true);
  const loadingMoreRef = useRef(false);
  // 首屏加载完成前不允许「滚到顶自动加载」，否则会一次把全部历史拉回来。
  const readyRef = useRef(false);
  const hasMoreRef = useRef(false);
  // 待发送照片的本地预览地址：卸载 / 发送完成时必须 revoke，否则内存里的
  // Blob 会一直挂着（连续发十几张就是几十 MB）。
  const pendingUrlRef = useRef<string | null>(null);

  const conversationType = params.conversation_type ?? 'direct';
  const peerId = params.peer_id ? Number(params.peer_id) : undefined;
  const roomId = params.room_id ? Number(params.room_id) : undefined;
  const chatParams: OpenChatParams = {
    conversation_type: conversationType,
    conversation_key: params.conversation_key || undefined,
    peer_id: peerId,
    room_id: roomId,
  };

  useEffect(() => {
    let k = params.conversation_key ?? '';
    if (!k) {
      if (conversationType === 'room' && roomId != null) k = `r:${roomId}`;
      else if (conversationType === 'direct' && peerId != null && account) {
        k = `d:${Math.min(account.id, peerId)}:${Math.max(account.id, peerId)}`;
      }
    }
    setKey(k);
    stickBottomRef.current = true;
    void (async () => {
      await rt.openChat(chatParams);
      readyRef.current = true;
      const more = rt.hasMoreFor(k);
      hasMoreRef.current = more;
      setHasMore(more);
    })();
    return () => {
      rt.setActiveKey(null);
      readyRef.current = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const messages = key ? rt.messagesFor(key) : [];

  // 草稿：进入会话时恢复，切换会话时各自保存（localStorage，不落服务端）。
  useEffect(() => {
    if (!key) return;
    try {
      setText(localStorage.getItem(DRAFT_PREFIX + key) ?? '');
    } catch {
      setText('');
    }
    pendingIdRef.current = null;
    setSendFailed(false);
  }, [key]);

  // 语音播放器是**全站单例**（`av/player.ts` 里只有一个 <audio>）：
  // 切会话 / 离开页面时必须 stop，否则上一段语音会在新会话里继续出声，
  // 而且「任何时刻只有一条在播」这条验收也会在跨页时被打破。
  useEffect(() => () => voicePlayer.stop(), [key]);

  function updateText(v: string) {
    setText(v);
    try {
      if (v) localStorage.setItem(DRAFT_PREFIX + key, v);
      else localStorage.removeItem(DRAFT_PREFIX + key);
    } catch {
      /* 隐私模式写不进去：只是丢草稿，不影响发送 */
    }
  }

  // ── v0.20.0：@ 选择器 ──────────────────────────────────────
  //
  // 判定「正在输入 @」的唯一依据：光标前最后一个 '@' 到光标之间**不含空白**。
  // 出现空白就说明这个 @ 已经写完（或压根不是 @ 人，而是在打正文），立刻收起。
  // 只在群聊生效：私聊 @ 人没有语义，服务端也不落提及。

  function closeMention() {
    setMentionOpen(false);
    setMentionItems([]);
    setMentionKeyword('');
    setMentionActive(0);
    mentionRangeRef.current = null;
  }

  function detectMention(value: string, cursor: number) {
    if (!isRoom) {
      if (mentionOpen) closeMention();
      return;
    }
    const head = value.slice(0, cursor);
    const at = head.lastIndexOf('@');
    if (at < 0) {
      if (mentionOpen) closeMention();
      return;
    }
    const kw = head.slice(at + 1);
    // 空白即结束；超长说明用户在打正文，不是 @ 人（也避免拿一整段去查成员）。
    if (/[\s\u3000]/.test(kw) || kw.length > 24) {
      if (mentionOpen) closeMention();
      return;
    }
    mentionRangeRef.current = { start: at, end: cursor };
    setMentionKeyword(kw);
    setMentionActive(0);
    setMentionOpen(true);
  }

  function onTextChange(e: ChangeEvent<HTMLInputElement>) {
    const v = e.target.value;
    updateText(v);
    const cursor = e.target.selectionStart ?? v.length;
    detectMention(v, cursor);
  }

  /** 把「@ 关键字」整段替换成「@username + 一个空格」，光标落到空格之后。 */
  function selectMention(username: string) {
    const range = mentionRangeRef.current;
    if (!range) return;
    const before = text.slice(0, range.start);
    const after = text.slice(range.end);
    // 🔴 这个空格是必须的：服务端从 '@' 一直读到空白 / 终止符为止，
    // 不补空格时「@客服你好」会被整段当成用户名 → @ 不到任何人。
    const inserted = `@${username} `;
    updateText(before + inserted + after);
    closeMention();
    const pos = before.length + inserted.length;
    // 等 React 把新值刷进 input 之后再摆光标，否则 setSelectionRange 会被覆盖。
    window.setTimeout(() => {
      const el = textRef.current;
      if (!el) return;
      el.focus();
      try {
        el.setSelectionRange(pos, pos);
      } catch {
        /* 老内核不支持：光标留在末尾，不影响继续输入 */
      }
    }, 0);
  }

  // 候选成员：200ms 防抖；请求失败静默（聊天页的错误横幅只留给「发送失败」，
  // 候选列表拉不到最多是不弹，不该让人以为消息发不出去）。
  useEffect(() => {
    if (!mentionOpen || !roomId) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void (async () => {
        try {
          const data = await api<{ members: RoomMemberBrief[] }>(
            `/rooms/${roomId}/members?q=${encodeURIComponent(mentionKeyword)}&limit=20`,
          );
          if (!cancelled) {
            setMentionItems(data.members ?? []);
            // 新一批候选到了，高亮回到第一项 —— 否则上一批的第 5 项高亮会
            // 落在「一个新的、完全不相干的成员」身上，回车选中会点错人。
            setMentionActive(0);
          }
        } catch {
          if (!cancelled) setMentionItems([]);
        }
      })();
    }, 200);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [mentionOpen, mentionKeyword, roomId]);

  // 点输入区之外关闭选择器（inside 判定包含候选列表本身，否则点候选会先被关掉）。
  useEffect(() => {
    if (!mentionOpen) return;
    function onDocPointerDown(ev: Event) {
      const el = composeRef.current;
      const t = ev.target;
      if (el && t instanceof Node && el.contains(t)) return;
      closeMention();
    }
    document.addEventListener('pointerdown', onDocPointerDown);
    // 兜底：极老内核没有 PointerEvent，只监听 pointerdown 会「点了外面也不关」。
    document.addEventListener('mousedown', onDocPointerDown);
    return () => {
      document.removeEventListener('pointerdown', onDocPointerDown);
      document.removeEventListener('mousedown', onDocPointerDown);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mentionOpen]);

  /**
   * 键盘：选择器打开时方向键 / Enter 归选择器，**这一支必须最先 return** ——
   * 否则 Enter 会既选中候选、又走到底下的「发送」，把半截「@客服」当消息发出去。
   */
  function onInputKeyDown(e: ReactKeyboardEvent<HTMLInputElement>) {
    if (mentionOpen && mentionItems.length > 0) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        setMentionActive((i) => (i + 1) % mentionItems.length);
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        setMentionActive((i) => (i - 1 + mentionItems.length) % mentionItems.length);
        return;
      }
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        const target = mentionItems[Math.min(mentionActive, mentionItems.length - 1)];
        if (target) selectMention(target.username);
        return;
      }
    }
    if (e.key === 'Escape' && mentionOpen) {
      e.preventDefault();
      closeMention();
      return;
    }
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      void sendText();
    }
  }

  useLayoutEffect(() => {
    const el = bodyRef.current;
    if (!el) return;
    const anchor = anchorHeightRef.current;
    if (anchor != null) {
      el.scrollTop += el.scrollHeight - anchor;
      anchorHeightRef.current = null;
      return;
    }
    if (stickBottomRef.current) el.scrollTop = el.scrollHeight;
  }, [messages]);

  // 本地预览插入时也要贴底，否则缩略图出现在视口外，用户以为没发出去。
  useLayoutEffect(() => {
    if (!pendingPhoto || !stickBottomRef.current) return;
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [pendingPhoto?.url]);

  // 语音 pending 行同理。依赖只取「有没有」而不是 progress：
  // 上传期间每涨 1% 都强行贴底的话，用户想上翻看看历史会被一直拽回来。
  const voicePendingVisible = pendingVoice !== null;
  useLayoutEffect(() => {
    if (!voicePendingVisible || !stickBottomRef.current) return;
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [voicePendingVisible]);

  // 表情面板一展开，可视区就矮了一截。此时如果用户原本贴着底，
  // 必须重新贴底，否则最后一条消息被新出现的面板挤到看不见的地方。
  useLayoutEffect(() => {
    if (!emojiOpen) return;
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    stickBottomRef.current = true;
  }, [emojiOpen]);

  const loadEarlier = useCallback(async () => {
    if (loadingMoreRef.current || !hasMoreRef.current) return;
    const el = bodyRef.current;
    anchorHeightRef.current = el ? el.scrollHeight : null;
    loadingMoreRef.current = true;
    setLoadingMore(true);
    try {
      const res = await rt.loadMore(chatParams);
      hasMoreRef.current = res.has_more;
      setHasMore(res.has_more);
    } catch (err) {
      anchorHeightRef.current = null;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      loadingMoreRef.current = false;
      setLoadingMore(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rt, conversationType, peerId, roomId]);

  function onScroll() {
    const el = bodyRef.current;
    if (!el) return;
    stickBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < STICK_THRESHOLD_PX;
    if (readyRef.current && el.scrollTop < 24) void loadEarlier();
  }

  const conv = rt.conversations.find((c) => c.conversation_key === key);
  const title =
    params.title ||
    (conv?.peer ? conv.peer.nickname || conv.peer.username : '') ||
    (conv?.room ? conv.room.name : '') ||
    (key ? '聊天' : '加载中…');
  // 群聊要渲染发送者身份；私聊只有对方一个人，不必重复昵称。
  const isRoom = conversationType === 'room';
  // v0.19.0 / v2：含机器人的会话展示统一全局性隐私话术；
  // 不写例外式表述、不暗示其他会话是端到端加密、不把默认关闭解释成密码学限制。
  const hasBotMessages = messages.some((m) => !!(m.sender && m.sender.is_bot));
  // 群公告优先取会话列表里的房间视图（/conversations 的每个房间项都带最新公告）；
  // 从群详情点「进入聊天」进来时该群可能还没有任何消息、也就没有会话项，
  // 这时用群详情页传来的 announce 兜底 —— 省掉一次「打开聊天就拉全量成员」的请求。
  const roomAnnounce = (conv?.room?.announcement || params.announce || '').trim();

  /** 一闪而过的提示（复制成功等）。不复用错误横幅：那是红色、且会一直挂着。 */
  function showHint(msg: string) {
    setHint(msg);
    window.setTimeout(() => setHint((h) => (h === msg ? '' : h)), 1600);
  }

  // ── 通话入口（v0.40.0，v0.41.0 挪进「+」面板）─────────────────
  //
  // 只在**私聊**出现：群聊暂不支持（服务端的 invite 是 1v1 语义，
  // 拿 room_id 去当 peer_id 会发起一通打不通的电话）。
  //
  // `peerId` 优先取会话项里的 `conv.peer.id`：它带着最新昵称，而 `params.peer_id`
  // 是进页面那一刻的 URL 快照；会话项还没回来时（冷启动直链）再退回 params。
  const callPeerId = conv?.peer?.id ?? peerId;
  const callInProgress = call.state.phase !== 'idle';
  // 不做通话的会话（群聊 / 对端还没解析出来）传 `null` 给面板 → 那两格不渲染。
  const callsAvailable = !isRoom && callPeerId != null;

  function startCall(mediaType: MediaType): void {
    if (call.state.phase !== 'idle' || callPeerId == null) return;
    call.dispatch({
      type: 'local/prepare',
      role: 'caller',
      callId: null,
      mediaType,
      // `peerName` 只用于通话界面上的显示名，和标题栏保持一致。
      peerId: callPeerId,
      peerName: title,
    });
  }

  // ── 输入栏的两个派生值（v0.41.0）─────────────────────────────
  // `holdMode`：语音态**且**语音能力没有被整体隐藏。`voiceCap.hidden` 中途变 true
  //   时切换键就不渲染了，若还按 voiceMode 渲染长条，用户会卡在一个再也退不出去
  //   的「按住 说话」上（输入框没了、切换键也没了）。所以两个条件都要。
  // `canSendText`：有实际内容才渲染发送键 —— 微信空输入框上**没有**发送键，
  //   这里也不是「disabled 一个灰键」，而是根本不渲染。
  const holdMode = voiceMode && !voiceCap.hidden;
  const canSendText = !holdMode && text.trim().length > 0;

  /** 把表情插到光标处，而不是一律追加到末尾 —— 在句子中间补一个笑脸是常事。 */
  function insertEmoji(emoji: string) {
    // v0.41.0：语音态输入框没渲染（`textRef.current === null`）。表情只能先追加
    // 到草稿上，同时切回键盘 —— 否则用户点了一个表情，屏幕上什么都不会发生。
    if (holdMode) setVoiceMode(false);
    const el = textRef.current;
    const start = el && el.selectionStart != null ? el.selectionStart : text.length;
    const end = el && el.selectionEnd != null ? el.selectionEnd : text.length;
    updateText(text.slice(0, start) + emoji + text.slice(end));
    // 等 React 把新值刷进 input 之后再摆光标，否则 setSelectionRange 会被覆盖。
    window.setTimeout(() => {
      // 重新取一次：上面可能刚从语音态切回文本态，那一刻 `el` 还是 null。
      const target = el ?? textRef.current;
      if (!target) return;
      target.focus();
      const pos = start + emoji.length;
      try {
        target.setSelectionRange(pos, pos);
      } catch {
        /* 老内核不支持：光标留在末尾，不影响继续输入 */
      }
    }, 0);
    const next = [emoji, ...recentEmoji.filter((e) => e !== emoji)].slice(0, EMOJI_RECENT_MAX);
    setRecentEmoji(next);
    try {
      localStorage.setItem(EMOJI_RECENT_KEY, JSON.stringify(next));
    } catch {
      /* 隐私模式写不进去：只是丢「最近使用」 */
    }
  }

  async function sendText(retry = false) {
    const t = text.trim();
    if (!t || busy) return;
    const clientMsgId = retry && pendingIdRef.current ? pendingIdRef.current : newId();
    pendingIdRef.current = clientMsgId;
    setBusy(true);
    setError('');
    setSendFailed(false);
    stickBottomRef.current = true;
    try {
      await rt.sendText({
        conversation_type: conversationType,
        peer_id: peerId,
        room_id: roomId,
        text: t,
        client_msg_id: clientMsgId,
        // v0.20.0：引用只对「这一条」有效，发送成功后立刻收掉引用条。
        quoted_message_id: quoteTarget?.message_id,
      });
      updateText('');
      pendingIdRef.current = null;
      setMuted(false);
      setQuoteTarget(null);
      closeMention();
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'muted') {
        setMuted(true);
        setError('你已被禁言，暂时无法发送消息');
      } else {
        setError(err instanceof Error ? err.message : String(err));
        // 网络类失败：文字留在输入框，允许用同一个 client_msg_id 重试。
        setSendFailed(true);
      }
    } finally {
      setBusy(false);
    }
  }

  /** 丢弃本地预览（发送成功或彻底失败时调用），顺带释放 objectURL。 */
  const dropPending = useCallback(() => {
    if (pendingUrlRef.current) {
      URL.revokeObjectURL(pendingUrlRef.current);
      pendingUrlRef.current = null;
    }
    setPendingPhoto(null);
  }, []);

  // 卸载（退出会话）时把预览地址还回去。
  useEffect(() => dropPending, [dropPending]);

  /** 上传 + 落消息。失败留在气泡上，允许原样重试（blob 还在内存里）。 */
  const uploadAndSend = useCallback(
    async (blob: Blob) => {
      const meta = { conversation_type: conversationType, peer_id: peerId, room_id: roomId };
      try {
        setPendingPhoto((cur) => (cur ? { ...cur, failed: false, progress: 0 } : cur));
        const res = await uploadImage(blob, meta, (p) => {
          const ratio = p.total > 0 ? p.loaded / p.total : 0;
          setPendingPhoto((cur) =>
            cur && !cur.failed ? { ...cur, progress: Math.min(1, ratio) } : cur,
          );
        });
        if (!res.blob_id) throw new Error('上传失败：未返回 blob_id');
        setPendingPhoto((cur) => (cur ? { ...cur, progress: 1 } : cur));
        await rt.sendImage({ ...meta, blob_id: res.blob_id });
        dropPending();
        setMuted(false);
      } catch (err) {
        const code = err instanceof Error ? (err as { code?: string }).code : undefined;
        if (code === 'muted') {
          setMuted(true);
          setError('你已被禁言，暂时无法发送消息');
          dropPending();
        } else if (code === 'payload_too_large') {
          setError('图片过大，请选择更小的图片');
          dropPending();
        } else {
          setError(err instanceof Error ? err.message : String(err));
          // 网络类失败：保留预览，点一下图上的「重试」重发同一份 blob。
          setPendingPhoto((cur) => (cur ? { ...cur, failed: true } : cur));
        }
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [rt, conversationType, peerId, roomId, dropPending],
  );

  /**
   * 上传一条语音，然后落成消息（v0.39.0）。
   *
   * 两步顺序不可换：先 `POST /voices` 拿 blob_id，再 `POST /messages` 带上
   * blob_id + duration_ms。服务端对语音消息会重验「blob 是我自己的、未过期」，
   * 所以不存在「先发消息再补音频」的路径。
   *
   * 失败时把 clip 留在 pending 气泡上：音频还在内存里，点一下能重发同一份
   * （服务端按明文 SHA256 去重，重传不会产生第二个 blob）。
   */
  async function uploadAndSendVoice(clip: VoiceClip): Promise<void> {
    // 服务端 1..60000 毫秒硬校验（与迁移 0037 的 check 约束逐字一致）。
    // 录满 60s 时四舍五入会得到 60000，仍在界内；这里再夹一次是防「录制侧改了上限」。
    const durationMs = Math.min(60000, Math.max(1, Math.round(clip.durationMs)));

    // ⚠️ `uploadVoice` 的 target 是 camelCase，而图片的 `uploadImage` 吃 snake_case
    // 的 meta —— 两个对象不能复用，写混了上传会 400（缺少 peer_id / room_id）。
    const target: { conversationType: 'direct' | 'room'; peerId?: number; roomId?: number } = {
      conversationType: conversationType === 'room' ? 'room' : 'direct',
    };
    if (target.conversationType === 'direct' && peerId != null) target.peerId = peerId;
    if (target.conversationType === 'room' && roomId != null) target.roomId = roomId;

    setPendingVoice({ clip, durationMs, progress: 0, failed: false });
    setError('');
    stickBottomRef.current = true;
    try {
      const res = await uploadVoice(clip, target, (ratio) => {
        setPendingVoice((cur) => (cur && !cur.failed ? { ...cur, progress: Math.min(1, ratio) } : cur));
      });
      setPendingVoice((cur) => (cur ? { ...cur, progress: 1 } : cur));
      await rt.sendVoice({
        conversation_type: target.conversationType,
        peer_id: peerId,
        room_id: roomId,
        blob_id: res.blobId,
        duration_ms: durationMs,
      });
      setPendingVoice(null);
      setMuted(false);
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'muted') {
        setMuted(true);
        setError('你已被禁言，暂时无法发送消息');
        setPendingVoice(null);
      } else if (code === 'payload_too_large') {
        setError('语音过大（上限 4MB），请缩短后重发');
        setPendingVoice(null);
      } else if (code === 'invalid_voice' || code === 'invalid_message' || code === 'not_friend' || code === 'not_room_member') {
        // 这几种都是「重试也不会成功」，直接收起 pending，别让用户白点。
        setError(err instanceof Error ? err.message : '这段录音无法发送');
        setPendingVoice(null);
      } else {
        setError(err instanceof Error ? err.message : String(err));
        setPendingVoice((cur) => (cur ? { ...cur, failed: true } : cur));
      }
    }
  }

  // 🔴 录制浮层的三个回调必须是**稳定引用**。
  //
  // `VoiceRecorderBar` 只在挂载时 start()，而它的 effect 依赖 [onCancelled, onError] ——
  // 依赖一变就会「清理（cancel 当前录音）→ 重新 start()」。本页每次 WS 到消息、
  // 每次进度更新都会重渲染，内联箭头函数必然每次都是新引用，于是录到一半的音频
  // 会被静默取消。所以外壳用 useMemo 固定只创建一次，实现走 ref 取最新闭包。
  const voiceCbRef = useRef({
    recorded: (_clip: VoiceClip): void => {},
    cancelled: (_why: VoiceCancelReason): void => {},
    failed: (_code: VoiceRecordError): void => {},
  });
  voiceCbRef.current = {
    recorded: (clip) => {
      setRecording(false);
      void uploadAndSendVoice(clip);
    },
    cancelled: (why) => {
      setRecording(false);
      // gesture = 用户自己上滑取消的，不用提示（他刚刚就是要取消）。
      if (why === 'background') showHint('录音已取消：录音时切到其它应用会中断麦克风');
      else if (why === 'error') showHint('录音失败，请重试');
      // v0.41.0：`short` 只有「按住说话」会发（误触点一下）。不提示的话用户
      // 会觉得「我明明按了，什么都没发生」；微信在这一步说的是同一句话。
      else if (why === 'short') showHint('说话时间太短');
    },
    failed: (code) => {
      setRecording(false);
      setError(VOICE_ERROR_TEXT[code] || VOICE_ERROR_TEXT.unknown);
    },
  };
  const voiceRecorderCbs = useMemo(
    () => ({
      onRecorded: (clip: VoiceClip): void => voiceCbRef.current.recorded(clip),
      onCancelled: (why: VoiceCancelReason): void => voiceCbRef.current.cancelled(why),
      onError: (code: VoiceRecordError): void => voiceCbRef.current.failed(code),
    }),
    [],
  );

  /**
   * 选到图片后的统一入口（v0.41.0 起被「相册」与「拍摄」两格共用）。
   *
   * `input` 是触发它的那个 `<input type="file">` —— 处理完必须把它的 `value`
   * 清空，否则**同一张图连选两次不会触发 change**（值没变）。两个 input 各有
   * 自己的 ref，所以由调用方把自己那个传进来，不能一股脑清 `fileRef`。
   */
  async function onPickImage(file: File | undefined, input: HTMLInputElement | null = null) {
    if (!file || uploading) return;
    setUploading(true);
    setError('');
    stickBottomRef.current = true;
    try {
      // 先本地压缩（长边 1600 / ≤900KB）：上行体积小一个数量级，手机流量也省。
      const compressed = await compressImage(file, CHAT_IMAGE_OPTIONS);
      if (pendingUrlRef.current) URL.revokeObjectURL(pendingUrlRef.current);
      const url = URL.createObjectURL(compressed.blob);
      pendingUrlRef.current = url;
      setPendingPhoto({ url, progress: 0, blob: compressed.blob, failed: false });
      await uploadAndSend(compressed.blob);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
      const el = input ?? fileRef.current;
      if (el) el.value = '';
    }
  }

  return (
    <SubPage
      title={
        // 群聊里群名可点 → 进群详情（头像 / 群公告 / 成员都在那儿）。
        // 此前聊天页是「死胡同」：进了群聊就再也回不到详情页，只能退回列表重进。
        isRoom && roomId ? (
          <button
            type="button"
            className="sub-title-link"
            onClick={() => nav.push('room_detail', { room_id: String(roomId) })}
            title="查看群详情"
            style={{
              pointerEvents: 'auto',
              background: 'transparent',
              border: 0,
              padding: 0,
              font: 'inherit',
              color: 'inherit',
              cursor: 'pointer',
              maxWidth: '56vw',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {title}
          </button>
        ) : (
          // 私聊标题要截断：`.sub-title` 是绝对定位居中的、本身 `nowrap`，
          // 一个超长昵称会直接顶出屏幕两侧（群聊标题早就用 inline maxWidth 挡过，
          // 私聊此前因为标题短没人看见）。v0.41.0 起右侧的通话入口挪走了，
          // 但截断仍然需要 —— 它挡的是「标题自己比视口宽」，与右槽无关。
          <span className="sub-title--trunc">{title}</span>
        )
      }
      onBack={nav.pop}
      // v0.41.0：导航栏右侧**不再放通话入口** —— 语音 / 视频通话挪进了
      // 输入栏的「+」面板（微信就是这样）。`right` 这一整块随之去掉。
      flush
    >
      {(error || sendFailed) && (
        <div className="banner sub-banner" data-kind="error">
          <span>{error || '发送失败，请重试'}</span>
          {sendFailed && (
            <button type="button" className="banner-retry" disabled={busy} onClick={() => void sendText(true)}>
              重试
            </button>
          )}
        </div>
      )}
      {muted && <div className="mute-banner">你已被禁言，暂时无法发送消息</div>}

      {/* v0.19.0 / v2 §1.2.1-2：含机器人的会话恒定展示全局性隐私说明（不可关闭）。
          逐字采用统一话术，不写例外式表述、不暗示其他会话是端到端加密。
          本次新增的隐私变化是「内容发送给第三方 AI 厂商」，与加密模型无关。 */}
      {hasBotMessages && (
        <div className="bot-warn bot-warn--chat">{BOT_PRIVACY_NOTICE}</div>
      )}

      {/* 群公告条：只占一行，点一下展开全文。不做自动滚动跑马灯 ——
          公告是「需要时看一眼」的信息，不该在眼前一直动。 */}
      {isRoom && roomAnnounce && (
        <button
          type="button"
          className="room-announce"
          onClick={() => setAnnounceOpen((v) => !v)}
          aria-expanded={announceOpen}
        >
          <span className="room-announce-icon" aria-hidden="true">
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M3 11l14-7v16L3 13z" />
              <path d="M7 12v6a2 2 0 0 0 4 0v-4" />
            </svg>
          </span>
          <span className="room-announce-body">
            <span className="room-announce-tag">群公告</span>
            <span className={`room-announce-text${announceOpen ? ' room-announce-text--open' : ''}`}>
              {roomAnnounce}
            </span>
          </span>
        </button>
      )}

      <div className="chat-win">
        <div className="msg-list" ref={bodyRef} onScroll={onScroll}>
          {hasMore && (
            <button type="button" className="load-earlier" disabled={loadingMore} onClick={() => void loadEarlier()}>
              {loadingMore ? '加载中…' : '加载更早消息'}
            </button>
          )}
          {messages.length === 0 && <div className="empty">还没有消息，打个招呼吧</div>}
          {messages.map((m, i) => {
            const mine = m.sender != null && account != null && m.sender.id === account.id;
            const prev = i > 0 ? messages[i - 1] : undefined;
            const senderName = m.sender_deleted
              ? '已注销用户'
              : (m.sender?.nickname || m.sender?.username || '未知用户');
            return (
              <div key={m.message_id}>
                {shouldShowDivider(prev, m) && (
                  <div className="msg-time-divider">
                    <span>{dividerText(m.created_at)}</span>
                  </div>
                )}
                <MessageItem
                  m={m}
                  mine={mine}
                  isRoom={isRoom}
                  senderName={senderName}
                  myAvatar={account?.avatar_object ?? null}
                  myName={account?.nickname || account?.username || '我'}
                  onOpenImage={() => nav.push('image_viewer', { blob_id: m.blob_id! })}
                  onRecall={() => {
                    void rt
                      .recallMessage(m.message_id)
                      .then(() => showHint('已撤回'))
                      .catch((err: unknown) => {
                        const code = err instanceof Error ? (err as { code?: string }).code : undefined;
                        setError(
                          code === 'recall_expired'
                            ? '超过 2 分钟，消息无法撤回'
                            : err instanceof Error
                              ? err.message
                              : '撤回失败，请重试',
                        );
                      });
                  }}
                  onDelete={() => rt.removeLocalMessage(key, m.message_id)}
                  onQuote={() => {
                    setQuoteTarget(m);
                    // 引用后马上要打字，把焦点送回输入框（桌面上省一次点击）。
                    textRef.current?.focus();
                  }}
                  onToast={showHint}
                />
              </div>
            );
          })}

          {pendingPhoto && (
            <div className="msg-row mine">
              <div className="msg-main">
                <div className="bubble bubble--img">
                  <div
                    className={`img-msg img-msg--local${pendingPhoto.failed ? ' img-msg--failed' : ''}`}
                  >
                    <img src={pendingPhoto.url} alt={pendingPhoto.failed ? '发送失败' : '正在发送'} />
                    {!pendingPhoto.failed && (
                      <div className="img-upload-mask">
                        <span>{Math.round(pendingPhoto.progress * 100)}%</span>
                      </div>
                    )}
                    {pendingPhoto.failed && (
                      <button
                        type="button"
                        className="img-retry"
                        onClick={() => void uploadAndSend(pendingPhoto.blob)}
                      >
                        发送失败，点此重试
                      </button>
                    )}
                  </div>
                </div>
              </div>
              <Avatar
                objectKey={account?.avatar_object ?? null}
                name={account?.nickname || account?.username || '我'}
                size={34}
              />
            </div>
          )}

          {/* 发送中的语音：与图片的 pending 行同构 —— 上行期间屏幕上要有东西。
              失败后点一下重发同一份 clip（服务端按 SHA256 去重，不会产生第二个 blob）。 */}
          {pendingVoice && (
            <div className="msg-row mine">
              <div className="msg-main">
                <div className="bubble bubble--voice">
                  <button
                    type="button"
                    className={`av-voice av-voice-mine${pendingVoice.failed ? ' av-voice-failed' : ''}`}
                    aria-label={pendingVoice.failed ? '语音发送失败，点此重试' : '语音发送中'}
                    onClick={() => {
                      if (pendingVoice.failed) void uploadAndSendVoice(pendingVoice.clip);
                    }}
                  >
                    <span className="av-voice-icon" aria-hidden="true">
                      {pendingVoice.failed ? '!' : '↑'}
                    </span>
                    <span className="av-voice-dur">
                      {formatVoiceDuration(pendingVoice.durationMs)}
                      {pendingVoice.failed
                        ? ' 发送失败，点此重试'
                        : ` 发送中 ${Math.round(pendingVoice.progress * 100)}%`}
                    </span>
                  </button>
                </div>
              </div>
              <Avatar
                objectKey={account?.avatar_object ?? null}
                name={account?.nickname || account?.username || '我'}
                size={34}
              />
            </div>
          )}
        </div>

        {/* 表情面板：Unicode 字符走文本通道，不需要新消息类型。
            刻意不做「点外面关闭」——面板占了输入法原来的位置，
            手指要去点消息区时会被遮罩吃掉一次点击，反而烦。 */}
        {emojiOpen && (
          <div className="emoji-panel">
            {recentEmoji.length > 0 && (
              <>
                <div className="emoji-head">
                  <span>最近使用</span>
                </div>
                <div className="emoji-grid">
                  {recentEmoji.map((e) => (
                    <button
                      key={`recent-${e}`}
                      type="button"
                      className="emoji-btn"
                      onClick={() => insertEmoji(e)}
                    >
                      {e}
                    </button>
                  ))}
                </div>
              </>
            )}
            <div className="emoji-head">
              <span>常用</span>
            </div>
            <div className="emoji-grid">
              {EMOJIS.map((e) => (
                <button key={e} type="button" className="emoji-btn" onClick={() => insertEmoji(e)}>
                  {e}
                </button>
              ))}
            </div>
          </div>
        )}

        {/* 「+」面板（v0.41.0）：与表情面板**抢同一块空间**，所以两者互斥
            （开关在各自的按钮里互相 setXxx(false)）。面板本身只认能力输出，
            不自己判 MediaRecorder / permissions。
            拍摄用独立 input：`capture="environment"` 才会直接起相机。 */}
        {plusOpen && (
          <PlusPanel
            onPickAlbum={() => fileRef.current?.click()}
            onTakePhoto={() => cameraRef.current?.click()}
            voiceCall={callsAvailable ? av.voiceCall : null}
            videoCall={callsAvailable ? av.videoCall : null}
            callBusy={callInProgress}
            onCall={startCall}
            onHint={showHint}
          />
        )}

        {/* v0.20.0 输入区容器：@ 选择器与引用条都以它为定位锚点。
            不用 portal / position:fixed —— 聊天页在 SubPage 里滚动，
            fixed 定位会在键盘弹出时错位。 */}
        <div className="chat-compose" ref={composeRef}>
          {mentionOpen && mentionItems.length > 0 && (
            <div className="mention-picker" role="listbox" aria-label="选择要 @ 的成员">
              {mentionItems.map((u, i) => (
                <button
                  key={u.id}
                  type="button"
                  role="option"
                  aria-selected={i === mentionActive}
                  className={`mention-item${i === mentionActive ? ' mention-item--active' : ''}`}
                  // 用 mousedown / touchstart 而不是 click：click 之前 input 会先失焦，
                  // iOS 上失焦会收键盘、光标位置也没了。
                  onMouseDown={(ev) => {
                    ev.preventDefault();
                    selectMention(u.username);
                  }}
                  onTouchStart={(ev) => {
                    ev.preventDefault();
                    selectMention(u.username);
                  }}
                >
                  <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} size={28} />
                  <span className="mention-item-name">
                    {u.nickname || u.username}
                    {u.account_kind === 'bot' && <span className="bot-ai-chip">AI</span>}
                  </span>
                  <span className="mention-item-username">@{u.username}</span>
                </button>
              ))}
            </div>
          )}
          {quoteTarget && (
            <div className="quote-bar">
              <div className="quote-bar-main">
                <span className="quote-bar-name">
                  {quoteTarget.sender
                    ? quoteTarget.sender.nickname || quoteTarget.sender.username
                    : '未知'}
                </span>
                <span className="quote-bar-text">
                  {quoteTarget.kind === 'image'
                    ? '[图片]'
                    : quoteTarget.kind === 'voice'
                      ? '[语音]'
                      : truncateRunes(quoteTarget.text, 40)}
                </span>
              </div>
              <button
                type="button"
                className="quote-bar-close"
                aria-label="取消引用"
                onClick={() => setQuoteTarget(null)}
              >
                ×
              </button>
            </div>
          )}
          {/* v0.41.0 微信式三段式输入栏：
                [切换键] [输入框 或 按住 说话] [表情] [发送 / +]
              · 最右一格是**二选一**：输入框空着时是「+」，有文字时换成绿色「发送」。
                这是微信的行为（8.0.43 官方更新说明：「一旦输入文字后，+ 就会被
                替换成发送按钮」），不是我们自己发明的规则 —— 两者共存的话，
                375px 上要挤 5 个固定件，输入框只剩 141px，比微信难用得多。
              · 语音态**不清空** `text`：切换键长得很小，误触是常事，回来时草稿必须还在。
              · 语音态没有发送键（输入框根本没渲染）→ 最右一格恒为「+」，即使草稿
                里还有文字（那是切回键盘才发的东西）。 */}
          <div className="chat-input">
            {/* ① 语音 / 键盘切换键。能不能用**只**问 `voiceCap`（useAvCapability）：
                  · hidden  → 整个不渲染（非安全上下文 / 内核不支持 / 服务端关了开关）；
                  · kind==='no' → 渲染但灰着，**仍然可点**，点一下把 `AvCapability.text`
                    说清楚 —— 静默失效会让用户以为是自己手机坏了、反复点；
                  · kind==='retry'（device_busy）→ 照常可切，真录失败会在 onError 里
                    给出「稍后重试」；提前禁掉等于替用户决定他占用没占用。 */}
            {!voiceCap.hidden && (
              <button
                type="button"
                className={`chat-input-icon${voiceCap.kind === 'no' ? ' chat-input-icon--off' : ''}`}
                aria-label={
                  voiceCap.kind === 'no'
                    ? voiceCap.text || '语音消息不可用'
                    : holdMode
                      ? '切换到键盘'
                      : '切换到按住说话'
                }
                aria-disabled={voiceCap.kind === 'no'}
                aria-pressed={holdMode}
                title={voiceCap.kind === 'no' ? voiceCap.text : holdMode ? '切换到键盘' : '按住说话'}
                onClick={() => {
                  if (voiceCap.kind === 'no') {
                    showHint(voiceCap.text || '当前设备无法录音');
                    return;
                  }
                  setVoiceMode((v) => !v);
                  // 两个面板都占输入框上方那块地方，切态时一起收掉。
                  setEmojiOpen(false);
                  setPlusOpen(false);
                }}
              >
                {holdMode ? (
                  // 键盘：语音态点它回到打字
                  <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
                    <rect x="2.5" y="6" width="19" height="12" rx="2.5" />
                    <path d="M6.5 10h.01M9.5 10h.01M12.5 10h.01M15.5 10h.01M18 10h.01M7.5 13h.01M10.5 13h.01M13.5 13h.01M16.5 13h.01" />
                    <path d="M8.5 16h7" />
                  </svg>
                ) : (
                  // 声波：文本态点它进入「按住 说话」
                  <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
                    <circle cx="12" cy="12" r="2.1" fill="currentColor" stroke="none" />
                    <path d="M8.2 8.2a5.4 5.4 0 0 0 0 7.6" />
                    <path d="M15.8 8.2a5.4 5.4 0 0 1 0 7.6" />
                    <path d="M5.6 5.6a9 9 0 0 0 0 12.8" />
                    <path d="M18.4 5.6a9 9 0 0 1 0 12.8" />
                  </svg>
                )}
              </button>
            )}
            {/* ② 输入框 或 「按住 说话」，二选一（微信就是这样切换的） */}
            {holdMode ? (
              // 录音三态（按住 / 松手发送 / 上滑取消）与 60s 上限都在组件里，
              // 三个回调复用录制浮层那一份稳定引用（`voiceRecorderCbs`）——
              // 上传、失败文案、切后台提示只有一套实现。
              <HoldToTalk
                onRecorded={voiceRecorderCbs.onRecorded}
                onCancelled={voiceRecorderCbs.onCancelled}
                onError={voiceRecorderCbs.onError}
              />
            ) : (
              <input
                className="chat-input-text"
                ref={textRef}
                value={text}
                onChange={onTextChange}
                onKeyDown={onInputKeyDown}
                placeholder={uploading ? '图片上传中…' : (isRoom ? '发送消息，@机器人用户名 提问' : '发送消息')}
                disabled={busy || uploading}
              />
            )}
            {/* ③ 表情。与「+」面板互斥：开一个就关另一个（微信里两者抢同一块空间）。 */}
            <button
              type="button"
              className="chat-input-icon"
              aria-label={emojiOpen ? '收起表情' : '表情'}
              aria-expanded={emojiOpen}
              onClick={() => {
                setEmojiOpen((v) => !v);
                setPlusOpen(false);
              }}
            >
              <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
                <circle cx="12" cy="12" r="9" />
                <path d="M8.5 14.5a4.5 4.5 0 0 0 7 0" />
                <path d="M9 9.5h.01M15 9.5h.01" />
              </svg>
            </button>
            {/* ④ 有文字 → 绿色「发送」；没文字 → 「+」。见本节开头第 1 条。 */}
            {canSendText ? (
              <button
                type="button"
                className="chat-send"
                onClick={() => void sendText()}
                disabled={busy || uploading}
              >
                发送
              </button>
            ) : (
              <button
                type="button"
                className="chat-input-icon"
                aria-label={plusOpen ? '收起更多功能' : '更多功能'}
                aria-expanded={plusOpen}
                onClick={() => {
                  setPlusOpen((v) => !v);
                  setEmojiOpen(false);
                }}
              >
                <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M12 5v14M5 12h14" />
                </svg>
              </button>
            )}
            {/* 相册（走系统相册 / 文件选择器） */}
            <input
              ref={fileRef}
              type="file"
              accept="image/*"
              hidden
              onChange={(e) => void onPickImage(e.target.files?.[0], e.currentTarget)}
            />
            {/* 拍摄：`capture="environment"` 让移动端直接起后置相机（不进相册） */}
            <input
              ref={cameraRef}
              type="file"
              accept="image/*"
              capture="environment"
              hidden
              onChange={(e) => void onPickImage(e.target.files?.[0], e.currentTarget)}
            />
          </div>
        </div>
      </div>

      {hint && <div className="toast">{hint}</div>}

      {/* 录制浮层（v0.39.0）：挂载即开始录 —— 用户刚点了麦克风，手势成立，不违反
          自动播放 / 权限策略。它自己 `createPortal` 到 document.body（`.ptr-body`
          的 transform 会把 position:fixed 的包含块改掉），所以放在这一层没有布局影响，
          放这里只是因为「聊天页的语音入口」比一个独立文件更好找。 */}
      {recording && (
        <VoiceRecorderBar
          onRecorded={voiceRecorderCbs.onRecorded}
          onCancelled={voiceRecorderCbs.onCancelled}
          onError={voiceRecorderCbs.onError}
        />
      )}
    </SubPage>
  );
}
