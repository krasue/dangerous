/**
 * 媒体的唯一出入口（ARCH-AV §2.9 / §2.10）。
 *
 * 三个入口 + 一个出口，**别再加第四个入口**：
 *   - `acquireMic()`    正式采集（呼叫链路 `preparing` 阶段用，stream 要留全程）；
 *   - `acquireCamera()` 正式采集（`invite` 之后才调，失败不影响通话）；
 *   - `canaryMic()`     canary 实采（≤500ms 后**立刻**停流，只回答「采音可不可靠」）；
 *   - `releaseMedia()`  **唯一**释放出口（8 个出口全走它）。
 *
 * 🔴 canary 与呼叫实采**必须是两条代码路径**，不许复用一个函数。
 * 复用的两种坏法都只在真机上偶发、单测抓不住：
 *   - canary 把自己的流停掉 → 呼叫刚开始就没声音；
 *   - canary 的超时逻辑掐断正式呼叫 → 500ms 后通话自己断了。
 *
 * 本文件**不 import 任何 av 模块**（处在依赖链最底层）：probe.ts 用它，
 * pipeline.ts 只用它的类型。这样能保证 probe → media → pipeline 不成环。
 */

/** 媒体相关的失败码（是 AvReason 的子集，由 pipeline.ts 做包含性断言防漂移）。 */
export type MediaFailure =
  | 'perm_denied_mic'
  | 'no_mic_device'
  | 'perm_denied_cam'
  | 'no_cam_device'
  | 'device_busy'
  | 'unknown';

/** 带失败码的错误：调用方按 `code` 分派，不要靠 message 字符串匹配。 */
export class MediaError extends Error {
  code: MediaFailure;
  constructor(code: MediaFailure, message: string) {
    super(message);
    this.name = 'MediaError';
    this.code = code;
  }
}

/**
 * 一次通话持有的媒体。
 *
 * 🔴 两个字段**各自可能为 null**，不要假设「要么都有、要么都没有」：
 * 麦克风在 `preparing` 就到手，摄像头可能到 `calling` 中期才到手（也可能永远不到）。
 */
export interface MediaSession {
  mic: MediaStream | null;
  cam: MediaStream | null;
  /** 已释放标记。`releaseMedia()` 幂等的依据（终态路径天然会被触发两次）。 */
  released: boolean;
}

export function newMediaSession(): MediaSession {
  return { mic: null, cam: null, released: false };
}

function mediaDevices(): MediaDevices | null {
  if (typeof navigator === 'undefined') return null;
  const md = navigator.mediaDevices;
  return md && typeof md.getUserMedia === 'function' ? md : null;
}

/**
 * 把 `getUserMedia` 的浏览器异常翻译成我们的原因码。
 *
 * 逐个名字判而不是只判 `NotAllowedError`：安卓各家 WebView 抛的名字不一样
 * （`PermissionDeniedError` / `DevicesNotFoundError` 是旧 Chromium 的写法），
 * 漏判的后果是「用户明明拒了权限，界面却说未知错误」。
 */
function mapGumError(err: unknown, kind: 'mic' | 'cam'): MediaError {
  const name = err && typeof err === 'object' && 'name' in err ? String((err as { name: unknown }).name) : '';
  const msg = err && typeof err === 'object' && 'message' in err ? String((err as { message: unknown }).message) : '';

  if (name === 'NotAllowedError' || name === 'PermissionDeniedError' || name === 'SecurityError') {
    return new MediaError(kind === 'mic' ? 'perm_denied_mic' : 'perm_denied_cam', msg || '权限被拒绝');
  }
  if (name === 'NotFoundError' || name === 'DevicesNotFoundError' || name === 'OverconstrainedError') {
    // 🔴 「设备不存在」是**实证结论**，只有这里（真实申请抛出）才算数。
    // `enumerateDevices()` 返回 0 条不能当证据：iOS Safari 未授权时就是空表。
    return new MediaError(kind === 'mic' ? 'no_mic_device' : 'no_cam_device', msg || '找不到设备');
  }
  if (name === 'NotReadableError' || name === 'TrackStartError' || name === 'AbortError') {
    // 设备被别的应用独占（会议软件、另一个标签页）——**临时**状态，可重试。
    return new MediaError('device_busy', msg || '设备被占用');
  }
  return new MediaError('unknown', msg || (err instanceof Error ? err.message : '未知错误'));
}

/**
 * 正式申请麦克风。**只在用户的点击同步链路上调用**（ARCH §2.9 步 2）：
 * 先 `await` 网络再申请会丢掉 transient activation，iOS 上表现为「点了没反应」。
 *
 * 拿到后把 stream 记进 session；失败抛 `MediaError`（调用方据此决定
 * 「不发 invite」——幽灵呼叫 = 0 是结构性保证，不是补偿逻辑）。
 */
export async function acquireMic(session: MediaSession): Promise<MediaStream> {
  const md = mediaDevices();
  if (!md) throw new MediaError('unknown', '浏览器不支持 getUserMedia');
  if (session.released) throw new MediaError('unknown', '通话已结束，不再申请麦克风');
  let stream: MediaStream;
  try {
    stream = await md.getUserMedia({ audio: true });
  } catch (err) {
    throw mapGumError(err, 'mic');
  }
  // 🔴 到手时**再判一次** `released`。授权框可能开着十几秒，这期间通话可能已经
  // 结束（用户取消 / 本地 30s 超时 / 对方挂断）并走过一次 `releaseMedia()`。
  //
  // 这里原来写的是 `session.released = false;` —— 那等于**把释放标记翻回去**，
  // 后果是这路流再也没人 stop：用户看到「没人通话，麦克风指示灯却长亮」。
  // 对一个以隐私为定位的产品，这种信任损伤不可逆。所以不翻标记，直接停掉并拒绝。
  //
  // 🔴 这条与 `CallProvider` 里的「幽灵呼叫」复查是**两件事**，别合并：
  //    那边管「本端已经结束，就不许再发 invite 让对方响」；这边管「已经释放的
  //    session，不许再往里塞新流」。前者是产品行为，后者是资源所有权。
  if (session.released) {
    stopStream(stream, 'mic-acquired-after-release');
    throw new MediaError('unknown', '通话已结束，麦克风已丢弃');
  }
  session.mic = stream;
  return stream;
}

/**
 * 正式申请摄像头（`invite` 之后、`calling` 期间）。
 *
 * 🔴 失败**不影响通话**：这里抛出去的错误由调用方落成 `camera_unavailable`
 * 标记，**不得**产生任何状态迁移（否则「我只是不想露脸，电话却挂了」）。
 */
export async function acquireCamera(session: MediaSession): Promise<MediaStream> {
  const md = mediaDevices();
  if (!md) throw new MediaError('unknown', '浏览器不支持 getUserMedia');
  if (session.released) throw new MediaError('unknown', '通话已结束，不再申请摄像头');
  let stream: MediaStream;
  try {
    stream = await md.getUserMedia({ video: true });
  } catch (err) {
    throw mapGumError(err, 'cam');
  }
  // 与 `acquireMic` 同一条判据、同一段理由（见上）。摄像头比麦克风更容易撞上：
  // 视频通话里麦克风先到手、摄像头可能晚十几秒（用户在权限框上犹豫），
  // 而这段时间足够对方把电话挂掉。
  if (session.released) {
    stopStream(stream, 'cam-acquired-after-release');
    throw new MediaError('unknown', '通话已结束，摄像头已丢弃');
  }
  session.cam = stream;
  return stream;
}

/** canary 的结论：要么可用，要么带一个原因码。 */
export interface CanaryResult {
  ok: boolean;
  /**
   * `canary_fake_success` = 内核给了流，但 500ms 内 track 没进 `live`
   * （「接通了却没人听得见」的那种假成功）。它不是设备/权限问题，是观测结论，
   * 所以不走 `MediaFailure`，直接给 pipeline 用的原因码。
   */
  code: MediaFailure | 'canary_fake_success' | null;
}

/** canary 的观察窗口：500ms 内 track 没进 `live` 就判「假成功」（ARCH §2.8.8）。 */
const CANARY_WINDOW_MS = 500;
const CANARY_POLL_MS = 50;

function waitReadyStateLive(stream: MediaStream, timeoutMs: number): Promise<boolean> {
  const tracks = stream.getAudioTracks();
  if (tracks.length === 0) return Promise.resolve(false);
  const alreadyLive = tracks.every((t) => t.readyState === 'live');
  if (alreadyLive) return Promise.resolve(true);

  return new Promise<boolean>((resolve) => {
    let settled = false;
    let timer: number | undefined;
    let deadline: number | undefined;
    const finish = (v: boolean) => {
      if (settled) return;
      settled = true;
      if (timer !== undefined) window.clearInterval(timer);
      if (deadline !== undefined) window.clearTimeout(deadline);
      resolve(v);
    };
    timer = window.setInterval(() => {
      if (tracks.every((t) => t.readyState === 'live')) finish(true);
      else if (tracks.some((t) => t.readyState === 'ended')) finish(false);
    }, CANARY_POLL_MS);
    deadline = window.setTimeout(() => finish(false), timeoutMs);
  });
}

/**
 * canary 实采（探测 B 的实际动作）。**只有两个触发时机**，都不能是启动流程：
 *   ① 用户主动点「开始检测」；② 该 origin 上麦克风已授权（`permissions.query`
 *      为 `granted`；Safari 不支持该 API → 一律当作未授权）。
 *
 * 🔴 把它写进 `App.tsx` 挂载流程就是产品事故：每个新用户一开应用就撞权限弹窗。
 * QA 有「首次登录后 3 分钟内无权限弹窗」这条硬断言盯着它。
 */
export async function canaryMic(): Promise<CanaryResult> {
  const md = mediaDevices();
  if (!md) return { ok: false, code: 'unknown' };

  const scratch = newMediaSession();
  try {
    const stream = await md.getUserMedia({ audio: true });
    scratch.mic = stream;
    const live = await waitReadyStateLive(stream, CANARY_WINDOW_MS);
    // 500ms 内没进 live：内核说给了流，实际不出数据 —— 这是「假成功」，
    // 真呼叫时表现为「接通了但对方听不见」。
    return live ? { ok: true, code: null } : { ok: false, code: 'canary_fake_success' };
  } catch (err) {
    const e = mapGumError(err, 'mic');
    return { ok: false, code: e.code };
  } finally {
    // 无论成败都停流：canary 唯一的产品目的是「拿一个结论」，不是占着麦克风。
    releaseMedia(scratch, 'canary');
  }
}

/**
 * **唯一**的媒体释放出口。任何分支都不许自己写 `track.stop()`。
 *
 * 两条硬要求（写在这里，因为这两条一起才叫「单点」）：
 *   1. **幂等**：终态路径天然会重复调用（服务端 `call.state` 与本端动作各一次），
 *      第二次必须是无害空操作，不抛异常。
 *   2. **支持部分释放**：两路到手时间不同，只停**已经拿到**的那一路；
 *      一路都没拿到时是空操作（**不报错**）。
 *
 * 漏掉的现象是「没人通话，麦克风指示灯却长亮」——对一个以隐私为定位的产品，
 * 这种信任损伤不可逆。所以 `why` 参数只是留痕，**不影响是否释放**。
 */
export function releaseMedia(session: MediaSession | null, why: string): void {
  if (!session) return;
  if (session.released) return;
  session.released = true;
  stopStream(session.mic, why);
  stopStream(session.cam, why);
  session.mic = null;
  session.cam = null;
}

function stopStream(stream: MediaStream | null, why: string): void {
  if (!stream) return;
  let tracks: MediaStreamTrack[] = [];
  try {
    tracks = stream.getTracks();
  } catch {
    tracks = [];
  }
  for (const t of tracks) {
    // 先判空再 stop：某些 WebView 上 track 已 ended 时 stop() 会抛。
    if (!t) continue;
    try {
      t.stop();
    } catch {
      /* 已经停了 —— 释放路径上不允许抛出去打断其它 track 的释放 */
    }
  }
  // 留痕但不打全量 stream（隐私：日志里不出现 deviceId / label）。
  void why;
}

// ── 录音容器探测（纯函数，可单测）───────────────────────────
//
// 优先级：webm/opus 体积最小，mp4 是 iOS Safari 的唯一选择。**写死任一种**
// 都会让另一半平台「上传成功但播放不了」，所以必须运行时探测。

/** 候选容器，顺序即优先级。 */
const AUDIO_MIME_CANDIDATES = ['audio/webm;codecs=opus', 'audio/webm', 'audio/mp4'];

/**
 * 选一个当前内核支持的音频容器；返回 `null` = 一个都不支持 → `codec_unsupported`。
 *
 * 🔴 它只影响**语音消息**，不影响通话（两套 API：`MediaRecorder` vs
 * `getUserMedia` + `RTCPeerConnection`）。合并这两个结论会让「能打电话的人
 * 发不了语音」，或反过来。
 *
 * `isSupported` 注入而不是直接读 `MediaRecorder`：这函数要能在没有 DOM 的
 * 环境（Node 自测）里跑，才能把优先级顺序钉死 —— 顺序错了只有特定机型的
 * 用户发不出语音，那种 bug 最难查。
 */
export function pickAudioMime(isSupported: (mime: string) => boolean): string | null {
  for (const m of AUDIO_MIME_CANDIDATES) {
    if (isSupported(m)) return m;
  }
  return null;
}
