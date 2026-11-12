/**
 * 事实层（ARCH-AV §2.8.8）：只产出**事实**，不含任何 A/B 产品结论。
 *
 * 探测 A（`probeA`）零副作用，绝不调 `getUserMedia` —— 它读的都是「浏览器
 * 有没有这个 API / OS 版本 / 安全上下文」这类不需要用户授权的东西。
 * 探测 B（`probeB`）是 canary 实采，**必须由用户意图触发**，绝不进启动流程。
 *
 * 🔴 本文件禁止出现 `wechat_blocked`、禁止按微信版本号区间猜结论。
 * 「微信内到底能不能用」是产品结论，唯一产出点是 pipeline.ts（§2.8.5）。
 */
import { canaryMic } from './media';
import type { MediaFailure } from './media';
import { AV_DIMS, isIOSBelowMin } from './wechat';
import type { AvDim } from './wechat';

/**
 * 安全上下文三态（§2.8.3）。
 *
 * 🔴 必须三态，不能一个布尔：点「继续访问」绕过证书警告时 `location.protocol`
 * 仍是 `'https:'` 而 `isSecureContext` 是 `false`。判错会把**证书问题**报成
 * **浏览器不支持**，进而砍掉整个微信分支 —— 而 cpolar 的证书链正好出过问题。
 */
export type SecureContextKind = 'secure' | 'cert_untrusted' | 'insecure_http';

/**
 * 单个维度的事实。
 *
 * 三个维度**各存一份**（互不覆盖）：视频维度的 `perm_denied_cam` 不能污染
 * 语音维度的结论，反之亦然。
 */
export interface DimFacts {
  /** 安全上下文三态。 */
  secure: SecureContextKind;
  /** `navigator.mediaDevices.getUserMedia` 可用（通话 / 录音都需要）。 */
  hasMediaApi: boolean;
  /** `RTCPeerConnection` 可用（只有通话两维度关心）。 */
  hasCallApi: boolean;
  /** `MediaRecorder` 可用（只有 voiceMsg 关心）。 */
  hasRecorderApi: boolean;
  /** 空 PC 试 `createOffer()` 失败（只有通话两维度关心）。 */
  negotiationFailed: boolean;
  /** iOS 低于 14.3。**事实**：它是否影响某维度由 pipeline 决定。 */
  osTooOld: boolean;
  /** `MediaRecorder.isTypeSupported` 至少一个音频容器可用（只有 voiceMsg 关心）。 */
  codecSupported: boolean;
  /** 枚举到的音频输入数；`null` = 未知（枚举不可用 / 未授权导致空表）。 */
  audioInputs: number | null;
  /** 枚举到的视频输入数；`null` = 未知。 */
  videoInputs: number | null;
  /** 用户拒过麦克风（来自探测器结论或实测异常）。 */
  micDenied: boolean;
  /** 用户拒过摄像头（WebKit 上**只能**来自首次实测）。 */
  camDenied: boolean;
  /** 实证「没有麦克风设备」（`GetUserMedia` 抛 NotFoundError）。 */
  noMicDevice: boolean;
  /** 实证「没有摄像头设备」。 */
  noCamDevice: boolean;
  /** 设备被别的应用独占（可重试）。 */
  deviceBusy: boolean;
  /** canary 假成功（给了流但 500ms 内没进 live）。 */
  canaryFakeSuccess: boolean;
  /** 这份事实的采集时刻。**旧结果不许覆盖新结论**（§2.8.4 第 5 条）。 */
  observedAt: number;
}

export interface Facts {
  voiceMsg: DimFacts;
  voiceCall: DimFacts;
  videoCall: DimFacts;
}

/** 一次「枚举设备」的结果。`null` 表示这次没拿到可信数量。 */
export interface DeviceCounts {
  audioInputs: number | null;
  videoInputs: number | null;
}

function emptyDim(now: number): DimFacts {
  return {
    secure: 'secure',
    hasMediaApi: false,
    hasCallApi: false,
    hasRecorderApi: false,
    negotiationFailed: false,
    osTooOld: false,
    codecSupported: false,
    audioInputs: null,
    videoInputs: null,
    micDenied: false,
    camDenied: false,
    noMicDevice: false,
    noCamDevice: false,
    deviceBusy: false,
    canaryFakeSuccess: false,
    observedAt: now,
  };
}

/**
 * 安全上下文三态判定。**只用 `window.isSecureContext`**，绝不用
 * `location.protocol` 代替它（它只能用来区分「证书问题」还是「协议问题」）。
 */
export function probeSecureContext(): SecureContextKind {
  if (typeof window === 'undefined') return 'insecure_http';
  // 极老内核没有这个属性（undefined）→ 按「非安全」处理，再由 protocol 分类。
  if (window.isSecureContext === true) return 'secure';
  const proto = typeof location !== 'undefined' ? location.protocol : '';
  return proto === 'https:' ? 'cert_untrusted' : 'insecure_http';
}

function hasMediaApi(): boolean {
  if (typeof navigator === 'undefined') return false;
  const md = navigator.mediaDevices;
  return !!md && typeof md.getUserMedia === 'function';
}

function hasCallApi(): boolean {
  return typeof window !== 'undefined' && typeof window.RTCPeerConnection === 'function';
}

function hasRecorderApi(): boolean {
  return typeof window !== 'undefined' && typeof window.MediaRecorder === 'function';
}

/**
 * 录音容器支持情况（运行时探测，不写死浏览器差异）。
 *
 * Safari 只出 `audio/mp4`，Chromium 系出 `audio/webm;codecs=opus`。
 * 两个都 false 才是 `codec_unsupported`（只影响语音消息，**不影响通话**：
 * 合并这两个结论会让「能打电话的人发不了语音」或反过来）。
 *
 * 🔴 一条规则贯穿两个分支：**探测器坏了 ≠ 被探的东西坏了**。
 * 「没有 isTypeSupported」与「isTypeSupported 一调就抛」是同一件事 ——
 * 这个实现没法探。两个分支必须给同一个答案（乐观），否则「抛不抛异常」
 * 这个与能力无关的实现细节会决定用户能不能发语音。
 *
 * 两个方向的代价不对称，所以选乐观：
 *   - 误判「不支持」→ 语音功能对一个**能用的**浏览器**永久隐藏**，用户无法恢复；
 *   - 误判「支持」→ 用户点语音、录音失败、看到一句报错。**可恢复、可诊断**。
 */
export function probeCodec(): boolean {
  if (!hasRecorderApi()) return false;
  const MR = window.MediaRecorder;
  if (typeof MR.isTypeSupported !== 'function') {
    // 没这个方法 → 探不了 → 乐观（同下）。
    return true;
  }
  try {
    return MR.isTypeSupported('audio/webm;codecs=opus') || MR.isTypeSupported('audio/mp4');
  } catch {
    // 一调就抛 → 也是探不了 → 同向乐观。理由见函数注释，别在这里另写一套。
    return true;
  }
}

/**
 * 探测 A：**同步、零副作用、绝不调 `getUserMedia`**。
 *
 * 为什么同步：它跑在挂载路径上，异步会让入口按钮先按乐观值渲染、之后再"跳变"，
 * 而 PRD 把「先显示可用、之后静默不更新」算缺陷（§9.3.2）。宁可先给一份
 * 保守的同步事实，异步的两件事（`createOffer` 试一次、`enumerateDevices`）
 * 由 `probeNegotiation()` / `probeDevices()` 单独补丁回来 —— 两者都不弹权限框。
 */
export function probeA(now: number = Date.now()): Facts {
  const secure = probeSecureContext();
  const gum = hasMediaApi();
  const pc = hasCallApi();
  const mr = hasRecorderApi();
  const codec = probeCodec();
  const os = isIOSBelowMin();

  const base = emptyDim(now);
  base.secure = secure;
  base.hasMediaApi = gum;
  base.hasCallApi = pc;
  base.hasRecorderApi = mr;
  base.codecSupported = codec;
  base.osTooOld = os;

  return {
    // 语音消息只需要「采音 + 录音容器」，与 RTCPeerConnection 无关。
    voiceMsg: { ...base },
    // 通话需要「采音 + 建链」。
    voiceCall: { ...base },
    videoCall: { ...base },
  };
}

/**
 * 空 PC 试一次 `createOffer()`：能抛错就说明这个内核的协商实现是坏的
 * （`RTCPeerConnection` 存在但一用就废，典型是老 X5 内核）。
 *
 * 零副作用：不申请设备、不联网（没配 ICE server 不会发 STUN 包），试完立刻 close。
 */
export async function probeNegotiation(): Promise<boolean> {
  if (!hasCallApi()) return true; // 没这个 API 是 unsupported_api 的事，不在这里重复判
  let pc: RTCPeerConnection | null = null;
  try {
    pc = new window.RTCPeerConnection();
    await pc.createOffer();
    return true;
  } catch {
    return false;
  } finally {
    if (pc) {
      try {
        pc.close();
      } catch {
        /* 已经关了 */
      }
    }
  }
}

/**
 * 枚举设备数量（**不弹权限框**）。
 *
 * 🔴 枚举为 0 **不能**判「没有设备」：iOS Safari 未授权时返回空表。
 * 所以这里返回 `null`（未知）而不是 `0`，由 pipeline 决定怎么用：
 * 只有「videoinput 为 0 且 audioinput > 0」这一组才敢下 `no_cam_device` 的结论。
 */
export async function probeDevices(): Promise<DeviceCounts> {
  const out: DeviceCounts = { audioInputs: null, videoInputs: null };
  if (typeof navigator === 'undefined') return out;
  const md = navigator.mediaDevices;
  if (!md || typeof md.enumerateDevices !== 'function') return out;
  try {
    const list = await md.enumerateDevices();
    if (!list || list.length === 0) return out; // 空表 = 未知，不是 0
    out.audioInputs = list.filter((d) => d.kind === 'audioinput').length;
    out.videoInputs = list.filter((d) => d.kind === 'videoinput').length;
    return out;
  } catch {
    return out;
  }
}

/** 探测 B 的结果：**只描述采音这一件事**，不覆盖任何其它维度。 */
export interface ProbeBResult {
  micDenied: boolean;
  noMicDevice: boolean;
  deviceBusy: boolean;
  canaryFakeSuccess: boolean;
  /** 一行技术事实，给探测页展示（便于 QA 逐条比对）。 */
  detail: string;
}

/**
 * 探测 B（canary 实采，≤500ms）。
 *
 * 🔴 只有两个触发时机，都不能是启动流程：
 *   ① 用户主动点「开始检测」；② 该 origin 上麦克风**已授权**
 *      （`navigator.permissions.query({name:'microphone'})` 为 `granted`；
 *      Safari 没实现这个查询 → 一律当作未授权）。
 *
 * canary **只能下判，不能上判**：它通过不能推翻 `os_too_old` 这类硬规则
 * （iOS 14.2 上 canary 偶发通过，以它为准就会把系统级限制静默改成"支持"）。
 */
export async function probeB(): Promise<ProbeBResult> {
  const r = await canaryMic();
  const base: ProbeBResult = {
    micDenied: false,
    noMicDevice: false,
    deviceBusy: false,
    canaryFakeSuccess: false,
    detail: r.ok ? 'canary: ok（采音 500ms 内进入 live）' : `canary: ${r.code ?? 'unknown'}`,
  };
  if (r.ok) return base;
  const code: MediaFailure | 'canary_fake_success' | null = r.code;
  if (code === 'perm_denied_mic') return { ...base, micDenied: true };
  if (code === 'no_mic_device') return { ...base, noMicDevice: true };
  if (code === 'device_busy') return { ...base, deviceBusy: true };
  if (code === 'canary_fake_success') return { ...base, canaryFakeSuccess: true };
  // 'unknown' / null：观测不到结论 → 不改判（乐观放行），只留 detail。
  return base;
}

/**
 * 这份 origin 上麦克风是否**已授权**（用来判断 canary 能不能自动跑）。
 *
 * Safari 未实现 `permissions.query({name:'microphone'})`（会抛 TypeError），
 * 一律当作未授权 —— 宁可少跑一次 canary，也不要无端弹窗。
 */
export async function micAlreadyGranted(): Promise<boolean> {
  if (typeof navigator === 'undefined') return false;
  const perms = navigator.permissions;
  if (!perms || typeof perms.query !== 'function') return false;
  try {
    // `microphone` 不在 TS 的 `PermissionName` 联合里（规范加了、lib.dom 还没跟），
    // 所以走 `unknown` 转一次；运行时不支持时抛 TypeError，被 catch 吃掉。
    const st = await perms.query({ name: 'microphone' as unknown as PermissionName });
    return st.state === 'granted';
  } catch {
    return false;
  }
}

// ── FactsStore：可写回的事实容器（§2.8.4 的五条要求） ──────────────
//
// 🔴 它**不能**是组件里的 `useState` 初值：写回要靠层层传回调，必有一处漏传，
// 而漏传的表现正是「先显示可用、之后静默不更新」。

export type FactsListener = (facts: Facts) => void;

export class FactsStore {
  private facts: Facts;
  private listeners: Set<FactsListener> = new Set();

  constructor(initial: Facts) {
    this.facts = initial;
  }

  get(): Facts {
    return this.facts;
  }

  /** 整份替换（只给 `probeA` 用：它是事实的起点）。 */
  replace(next: Facts): void {
    this.facts = next;
    this.emit();
  }

  /**
   * 给**单个维度**打补丁，返回是否真的写入。
   *
   * 🔴 `observedAt` 防老化覆盖：异步结果回来时若比已存值**旧**，直接丢弃 ——
   * 否则一个慢的旧探测会盖掉刚拿到的新结论（WebKit 上尤其常见：首次点视频的
   * 实测结果与挂载时的 canary 可能乱序返回）。
   */
  patch(dim: AvDim, patch: Partial<DimFacts>, observedAt: number = Date.now()): boolean {
    const cur = this.facts[dim];
    if (cur.observedAt > observedAt) return false;
    this.facts = {
      ...this.facts,
      [dim]: { ...cur, ...patch, observedAt },
    };
    this.emit();
    return true;
  }

  /** 给三个维度打同一个补丁（env 类事实：安全上下文 / OS / 协商能力）。 */
  patchAll(patch: Partial<DimFacts>, observedAt: number = Date.now()): void {
    let changed = false;
    const next = { ...this.facts };
    for (const dim of AV_DIMS) {
      const cur = next[dim];
      if (cur.observedAt > observedAt) continue;
      next[dim] = { ...cur, ...patch, observedAt };
      changed = true;
    }
    if (!changed) return;
    this.facts = next;
    this.emit();
  }

  subscribe(fn: FactsListener): () => void {
    this.listeners.add(fn);
    return () => {
      this.listeners.delete(fn);
    };
  }

  private emit(): void {
    for (const fn of this.listeners) fn(this.facts);
  }
}

export { AV_DIMS };
export type { AvDim };
