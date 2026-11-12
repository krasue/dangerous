/**
 * 决策层（ARCH-AV §2.8.4）：四步流水线 +
 * 「原因码 → kind / 文案」的唯一映射表。
 *
 *   ① 事实采集      probe.ts 负责（这里只读 Facts）
 *   ② 单维度定码    按 §2.8.3 的 10 级优先级，每个维度取出**唯一**一个码
 *   ③ 微信叠加      **判定**叠加（只改 ok/unknown）+ **文案**叠加（所有码）
 *   ④ 跨维度校验    `degrade` 只在「降级目标（语音通话）**最终**可用」时成立
 *                    （最终 = ③ 叠加之后 **且** 功能开关之后）
 *
 * 🔴 ③ 必须在 ④ 之前（顺序不可调换）：先校验再叠加会出现「校验时语音看起来可用、
 * 叠加后语音被 A/B 禁用」的漏洞，产出非法的 `degrade`。
 *
 * 🔴 `runPipeline` 的纯度声明（**除 `navigator.userAgent` 外**）：同一份
 * (facts, config) 永远给同一份输出，可以被反复调用（挂载 / canary 回来 /
 * 首次点视频实测 三个触发点各自整条重跑）。不许做缓存、不许读时间、
 * 不许发请求 —— 那些都在 useAvCapability.ts 里。
 *
 * ⚠️ 那个例外是 ③ 步的 `isWeChat()`（`applyWechat` 里读 UA）。写清楚是因为
 * 一句假的纯度声明比没有声明更糟：它会让人在别处依赖「两次调用必然同值」。
 * 实际影响为零（UA 在会话内不变），但它确实让这个契约无法被单测直接验证。
 * 要真变成纯函数，就得把 UA 提进 Facts —— 那是改签名的事，今天不做。
 */
import type { DimFacts, Facts, SecureContextKind } from './probe';
import type { MediaFailure } from './media';
import { AV_DIMS, AV_WECHAT_BRANCH, WECHAT_HINT, isWeChat } from './wechat';
import type { AvDim } from './wechat';

/** 全站只允许这 4 个业务 kind（第 5 个 `wait` 是探测页的 UI 过渡态，不是业务 kind）。 */
export type AvKind = 'ok' | 'degrade' | 'retry' | 'no';

/** 14 个原因码，与 PRD §9.3 表逐行对应，不多不少。 */
export type AvReason =
  // ① 环境不成立（env）
  | 'insecure_context'
  | 'unsupported_api'
  | 'os_too_old'
  | 'wechat_blocked'
  // ② 能力 / 权限 / 设备（capability）
  | 'codec_unsupported'
  | 'negotiation_unavailable'
  | 'perm_denied_mic'
  | 'perm_denied_cam'
  | 'no_mic_device'
  | 'no_cam_device'
  | 'device_busy'
  | 'canary_fake_success'
  | 'unknown'
  | 'ok';

export type AvCategory = 'env' | 'capability';

export interface AvCapability {
  kind: AvKind;
  /** true = 整个按钮不渲染（只有 insecure_context / unsupported_api / 功能开关关闭）。 */
  hidden: boolean;
  reasonCode: AvReason;
  category: AvCategory;
  /** 可直接展示的中文。业务层不得自行拼接（否则必然出现探测页一套、应用里另一套）。 */
  text: string;
  /** 一行技术事实，探测页原值可见，便于 QA 逐条比对。 */
  reason: string;
  /** 仅 insecure_context 时非 null。 */
  contextDetail: SecureContextKind | null;
  /** 仅 kind === 'degrade' 时有值（降级目标就是语音通话）。 */
  degradeTo?: 'audio';
}

export interface AvCapabilitySet {
  voiceMsg: AvCapability;
  voiceCall: AvCapability;
  videoCall: AvCapability;
  /** 探测 B 的可见状态（探测页展示用）。 */
  canaryState: 'idle' | 'running' | 'done';
  /** 只有 `retry` 态会调它；**绝不放启动路径**。 */
  rerunCanary: () => Promise<void>;
}

/** 服务端开关（`GET /av/config`）。**不是**原因码的一部分（§2.8.2）。 */
export interface AvConfig {
  av: boolean;
  voice_msg: boolean;
  voice_call: boolean;
  video_call: boolean;
  relay: boolean;
  cross_node: boolean;
  ring_timeout_ms: number;
}

/** 功能开关全开的默认值（配置还没回来时先按可用渲染，避免闪一下"维护中"）。 */
export const AV_CONFIG_DEFAULT: AvConfig = {
  av: true,
  voice_msg: true,
  voice_call: true,
  video_call: true,
  relay: false,
  cross_node: true,
  ring_timeout_ms: 45000,
};

/**
 * 原因码 → 用户读的一句话。
 *
 * `perm_denied_mic`（去翻权限）与 `no_mic_device`（换设备）**绝不能共用一句**：
 * 前者让用户去找开关，后者让用户插麦克风，给错就是白折腾。
 */
export const CODE_TEXT: Record<AvReason, string> = {
  insecure_context: '当前地址不是安全连接（HTTPS），浏览器不会开放麦克风。',
  unsupported_api: '当前浏览器不支持音视频所需的接口。',
  os_too_old: '系统版本过低，通话需要 iOS 14.3 及以上。',
  wechat_blocked: '微信内不支持音视频通话，请在浏览器打开。',
  codec_unsupported: '当前浏览器不支持可用的录音格式，只能发文字。',
  negotiation_unavailable: '当前浏览器无法建立点对点连接。',
  perm_denied_mic: '麦克风权限被拒绝，请在浏览器设置里允许后重试。',
  perm_denied_cam: '摄像头权限被拒绝，将以语音方式接通。',
  no_mic_device: '没有检测到可用的麦克风。',
  no_cam_device: '没有检测到可用的摄像头。',
  device_busy: '麦克风正被其它应用占用，稍后重试。',
  canary_fake_success: '麦克风看起来可用，但采集不到声音，暂不可用。',
  unknown: '',
  ok: '',
};

/** 原因码 → 「能不能自行修复」。探测页用它决定是给「去开权限」还是「换环境」。 */
export const CODE_HINT: Record<AvReason, 'self' | 'env' | 'retry' | 'none'> = {
  insecure_context: 'env',
  unsupported_api: 'env',
  os_too_old: 'env',
  wechat_blocked: 'env',
  codec_unsupported: 'env',
  negotiation_unavailable: 'env',
  perm_denied_mic: 'self',
  perm_denied_cam: 'self',
  no_mic_device: 'self',
  no_cam_device: 'self',
  device_busy: 'retry',
  canary_fake_success: 'retry',
  unknown: 'none',
  ok: 'none',
};

const ENV_CODES: ReadonlySet<AvReason> = new Set<AvReason>([
  'insecure_context',
  'unsupported_api',
  'os_too_old',
  'wechat_blocked',
]);

/**
 * 编译期断言：媒体层的失败码必须是 `AvReason` 的子集。
 *
 * 两处各写一份词汇表必然漂移（`media.ts` 想加一个 `mic_in_use`，`AvReason`
 * 忘了加 → 那个码进不了文案表，界面上变成空字符串）。这个类型只要有一处
 * 对不上就编译失败，而 TS 的类型别名不影响产物。
 */
export type MediaFailureIsAvReason = MediaFailure extends AvReason ? true : never;

/** 隐藏的两个码（§2.8.2 表：隐藏 = 不渲染）。 */
function isHiddenCode(code: AvReason): boolean {
  return code === 'insecure_context' || code === 'unsupported_api';
}

/**
 * 单维度内按 10 级优先级取**第一个**命中的码（§2.8.3）。
 *
 * 顺序即语义，改顺序就是改产品行为（例：把 `os_too_old` 挪到 `perm_denied_*`
 * 之后，iOS 14.2 上会先提示「去开麦克风权限」，用户照做之后仍然打不通）。
 */
export function codeForDim(dim: AvDim, f: DimFacts): AvReason {
  // 1 安全上下文必须先判：非安全上下文下浏览器**根本不暴露** mediaDevices，
  //   不先判就会把「协议错了」误报成「内核不支持」。
  if (f.secure !== 'secure') return 'insecure_context';

  // 2 API 真不存在。
  if (!f.hasMediaApi) return 'unsupported_api';
  if (dim === 'voiceMsg') {
    if (!f.hasRecorderApi) return 'unsupported_api';
  } else if (!f.hasCallApi) {
    return 'unsupported_api';
  }

  // 3 硬规则：iOS < 14.3（**只影响通话两个维度**）。
  //   语音消息走 MediaRecorder，iOS 12 就能用，把它一起关掉是无谓的损失。
  if (dim !== 'voiceMsg' && f.osTooOld) return 'os_too_old';

  // 4 协商能力（同样只影响通话）。
  if (dim !== 'voiceMsg' && f.negotiationFailed) return 'negotiation_unavailable';

  // 5 微信叠加不在这里 —— 它是 ③ 步，且只改 ok/unknown。

  // 6 权限 / 设备。麦克风优先于摄像头：麦克风是通话的**必要条件**，
  //   麦克风不行时摄像头的问题没有意义（§2.8.6 表首行）。
  if (f.micDenied) return 'perm_denied_mic';
  if (dim === 'videoCall' && f.camDenied) return 'perm_denied_cam';
  if (f.noMicDevice) return 'no_mic_device';
  if (dim === 'videoCall' && f.noCamDevice) return 'no_cam_device';
  // 枚举只作辅助：**只有**「videoinput=0 且 audioinput>0」才敢下「没摄像头」的结论。
  // 空表一律是未知（iOS Safari 未授权时就是空表），乐观放行。
  if (dim === 'videoCall' && f.videoInputs === 0 && (f.audioInputs ?? 0) > 0) return 'no_cam_device';

  // 7 临时占用，可重试。
  if (f.deviceBusy) return 'device_busy';

  // 8 canary 观测（最后一道观测，压不过上面的硬规则）。
  if (f.canaryFakeSuccess) return 'canary_fake_success';

  // 9 编码只影响录音，范围最窄。
  if (dim === 'voiceMsg' && !f.codecSupported) return 'codec_unsupported';

  // 10 放行。
  return 'ok';
}

/** 原因码 → kind（映射表，照抄 §2.8.2，不得发挥）。 */
export function kindFor(code: AvReason): AvKind {
  if (code === 'ok' || code === 'unknown') return 'ok';
  // 🔴 `degrade` 与 `retry` 绝不能画成红色禁用：前者会把「想通但不想露脸」判成
  // 「你不能打电话」，后者会让用户以为要重启电脑。
  if (code === 'perm_denied_cam') return 'degrade';
  if (code === 'device_busy') return 'retry';
  return 'no';
}

function capFor(dim: AvDim, code: AvReason, f: DimFacts, opts?: { noDegrade?: boolean }): AvCapability {
  let kind = kindFor(code);
  let degradeTo: 'audio' | undefined;
  // ④ 步把 degrade 资格取消时，即使码还是 perm_denied_cam 也只能是 no。
  if (kind === 'degrade' && opts && opts.noDegrade) {
    kind = 'no';
  }
  if (kind === 'degrade') degradeTo = 'audio';

  const cap: AvCapability = {
    kind,
    hidden: isHiddenCode(code),
    reasonCode: code,
    category: ENV_CODES.has(code) ? 'env' : 'capability',
    text: CODE_TEXT[code],
    reason: `${dim}: secure=${f.secure} media=${f.hasMediaApi} call=${f.hasCallApi} ` +
      `rec=${f.hasRecorderApi} codec=${f.codecSupported} os_old=${f.osTooOld} ` +
      `neg=${f.negotiationFailed} mic_denied=${f.micDenied} cam_denied=${f.camDenied} ` +
      `no_mic=${f.noMicDevice} no_cam=${f.noCamDevice} busy=${f.deviceBusy} ` +
      `canary=${f.canaryFakeSuccess} in(au/vd)=${String(f.audioInputs)}/${String(f.videoInputs)}`,
    contextDetail: code === 'insecure_context' ? f.secure : null,
  };
  if (degradeTo) cap.degradeTo = degradeTo;
  return cap;
}

/**
 * 这个维度的功能开关是否关闭（`av` 总闸 + 按维度的分闸）。
 *
 * 抽出来是因为它有两个**语义不同**的读者：
 *   - `applySwitches` 用它决定要不要把这一格换成「功能维护中」；
 *   - ④ 步用它判「降级目标（语音通话）最终可不可用」。
 * 两处各写一份判断必然会漂（一处记得 `av` 总闸、另一处忘了）。
 */
function switchesOff(dim: AvDim, config: AvConfig): boolean {
  return (
    !config.av ||
    (dim === 'voiceMsg' && !config.voice_msg) ||
    (dim === 'voiceCall' && !config.voice_call) ||
    (dim === 'videoCall' && !config.video_call)
  );
}

/**
 * 功能开关叠加：关闭时 `hidden` + 独立文案（「功能维护中」）。
 *
 * 🔴 开关**不进** 14 个原因码：塞进去会污染「能力」语义，也会让探测页在灰度期
 * 一片红码（用户以为设备坏了，其实是我们关了功能）。
 */
function applySwitches(cap: AvCapability, dim: AvDim, config: AvConfig): AvCapability {
  if (!switchesOff(dim, config)) return cap;
  return {
    kind: 'no',
    hidden: true,
    reasonCode: 'unknown',
    category: 'capability',
    text: '功能维护中',
    reason: `${dim}: 服务端开关关闭（av=${String(config.av)} msg=${String(config.voice_msg)} ` +
      `voice=${String(config.voice_call)} video=${String(config.video_call)}）`,
    contextDetail: null,
  };
}

/** ③ 微信叠加。返回新码 + 新文案（**判定**与**文案**是两个动作，不可合并）。 */
function applyWechat(dim: AvDim, code: AvReason): { code: AvReason; text: string } {
  if (!isWeChat()) return { code, text: CODE_TEXT[code] };

  // (1) 判定叠加：只在底层为 ok / unknown 时改判。
  //     底层已是 insecure_context / unsupported_api / os_too_old 时**保留底层码** ——
  //     用户真实问题更上游，改成 wechat_blocked 会给错建议（典型：微信内 + iOS 13
  //     的正确答案是 os_too_old「需 iOS 14.3 及以上」，不是「在浏览器打开」）。
  let next = code;
  if (AV_WECHAT_BRANCH[dim] === 'B' && (code === 'ok' || code === 'unknown')) {
    next = 'wechat_blocked';
  }

  // (2) 文案叠加（不改变结论）：微信里被拒权限基本没有自救路径，
  //     照抄浏览器文案（「点地址栏左边的锁图标」）等于让用户走到死路。
  const hint = WECHAT_HINT[next];
  const base = CODE_TEXT[next];
  const text = hint && hint.length > 0 ? (base ? `${base}${hint}` : hint) : base;
  return { code: next, text };
}

export interface PipelineUi {
  canaryState?: 'idle' | 'running' | 'done';
  rerunCanary?: () => Promise<void>;
}

/**
 * 跑完整条流水线。
 *
 * 纯度：**除 ③ 步的 `navigator.userAgent` 外**（`applyWechat` 里读它），
 * 同一份输入永远得到同一份输出。那一个例外的影响为零（UA 在会话内是常量），
 * 但它确实存在 —— 所以这里不写「纯函数」三个字，写了就是假声明。
 * 要真变成纯函数，得把 UA 提进 `Facts`（改签名，今天不做）。
 */
export function runPipeline(facts: Facts, config: AvConfig, ui?: PipelineUi): AvCapabilitySet {
  // ② 单维度定码（三个维度各自独立，互不推导）。
  const code: Record<AvDim, AvReason> = {
    voiceMsg: codeForDim('voiceMsg', facts.voiceMsg),
    voiceCall: codeForDim('voiceCall', facts.voiceCall),
    videoCall: codeForDim('videoCall', facts.videoCall),
  };

  // ③ 微信叠加（必须在 ④ 之前）。
  const wechat: Record<AvDim, { code: AvReason; text: string }> = {
    voiceMsg: applyWechat('voiceMsg', code.voiceMsg),
    voiceCall: applyWechat('voiceCall', code.voiceCall),
    videoCall: applyWechat('videoCall', code.videoCall),
  };

  const cap: Record<AvDim, AvCapability> = {
    voiceMsg: withText(capFor('voiceMsg', wechat.voiceMsg.code, facts.voiceMsg), wechat.voiceMsg.text),
    voiceCall: withText(capFor('voiceCall', wechat.voiceCall.code, facts.voiceCall), wechat.voiceCall.text),
    videoCall: withText(capFor('videoCall', wechat.videoCall.code, facts.videoCall), wechat.videoCall.text),
  };

  // ④ 跨维度校验：`degrade` 只在「降级目标（语音通话）**最终**可用」时成立。
  //
  //    「最终」= ③ 微信叠加之后 **且** 功能开关之后。这里原本只看了 ③ 的结果，
  //    而 `applySwitches` 在这段之后才跑 —— 于是 `voice_call=false` 的节点上
  //    会出现自相矛盾的一对：语音维度已经 hidden（「功能维护中」），视频维度
  //    却还挂着 `degradeTo:'audio'`，文案说「将以语音方式接通」。用户点下去
  //    进入的是一个语音也被关掉的状态。
  //
  //    所以判据必须是**开关后**的语音维度，不是开关前的码。
  if (cap.videoCall.kind === 'degrade') {
    const voiceCode = cap.voiceCall.reasonCode;
    const voiceOffBySwitch = switchesOff('voiceCall', config);
    const voiceUsable = !voiceOffBySwitch && (voiceCode === 'ok' || voiceCode === 'unknown');
    if (!voiceUsable) {
      if (voiceOffBySwitch) {
        // 降级目标本身被开关关掉。摄像头被拒时「视频通话」就等于「只剩音频」，
        // 而音频这个功能被关了 —— 所以它不是「摄像头的问题」，也不能说
        // 「将以语音方式接通」（那是假话）。
        //
        // 文案不自造：文案表是唯一来源，直接取语音维度开关后的那句
        // 「功能维护中」，两个维度对用户说的是同一件事。
        const voiceSwitched = applySwitches(cap.voiceCall, 'voiceCall', config);
        cap.videoCall = {
          kind: voiceSwitched.kind,
          hidden: voiceSwitched.hidden,
          reasonCode: voiceSwitched.reasonCode,
          category: voiceSwitched.category,
          text: voiceSwitched.text,
          reason: `videoCall: 降级目标被开关关闭（voice_call=${String(config.voice_call)}）` +
            '，摄像头不可用时的视频通话等价于语音通话',
          contextDetail: null,
        };
      } else {
        // 视频维度**改取语音维度的码**，degrade 资格取消。
        cap.videoCall = withText(
          capFor('videoCall', voiceCode, facts.videoCall, { noDegrade: true }),
          CODE_TEXT[voiceCode],
        );
        // 文案也要跟着语音维度（微信叠加过的版本），否则会出现
        // 「红字是麦克风被拒、下面建议是浏览器打开」这种两段拼接。
        if (isWeChat()) cap.videoCall.text = cap.voiceCall.text;
      }
    }
  }

  for (const dim of AV_DIMS) cap[dim] = applySwitches(cap[dim], dim, config);

  return {
    voiceMsg: cap.voiceMsg,
    voiceCall: cap.voiceCall,
    videoCall: cap.videoCall,
    canaryState: ui && ui.canaryState ? ui.canaryState : 'idle',
    rerunCanary: ui && ui.rerunCanary ? ui.rerunCanary : async () => {},
  };
}

function withText(cap: AvCapability, text: string): AvCapability {
  return { ...cap, text };
}

/** 两份能力集是否逐字段相等（用于跳过无意义的重渲染，§2.8.4 第 5 条）。 */
export function sameCapabilitySet(a: AvCapabilitySet, b: AvCapabilitySet): boolean {
  return (
    sameCap(a.voiceMsg, b.voiceMsg) &&
    sameCap(a.voiceCall, b.voiceCall) &&
    sameCap(a.videoCall, b.videoCall) &&
    a.canaryState === b.canaryState
  );
}

function sameCap(a: AvCapability, b: AvCapability): boolean {
  // 只比这四个字段：`reason` 是排障字符串、`degradeTo` 由 kind 推出、`text` 跟着码走。
  return a.kind === b.kind && a.hidden === b.hidden && a.reasonCode === b.reasonCode && a.text === b.text;
}
