/**
 * WebRTC 会话（ARCH-AV §2.6 / §2.6.1）。
 *
 * 三件事必须结构性保证，不能靠调用方记得：
 *   1. **只有一个 RTCPeerConnection**，`iceTransportPolicy:'all'`（默认）——
 *      候选优先级 host > srflx > relay，relay 只在没有可用直连对时被提名。
 *      gather relay 候选**不消耗媒体带宽**，所以「优先直连」是 ICE 自己做的，
 *      不需要「先 STUN 失败再关掉重建 PC」（那会多花 5–10s，还多一个失败态）。
 *   2. **整个通话只有一次 offer/answer**。静音 / 关摄像头一律
 *      `track.enabled=false`（保留 sender，不 `removeTrack`），永不重协商。
 *      这一条消掉了 glare、SDP 版本冲突、setRemoteDescription 时序一整类 bug。
 *   3. **ICE 候选批量合并发送**（一次 gather 出 10–20 条，逐条上行会把
 *      「跨节点 +1.5s」的验收指标撞穿）。规则见 `IceBatcher`。
 *
 * 本文件不碰任何 UI、不碰信令编码：候选交给回调，由 callMachine 转成
 * `POST /calls/{id}/signal {action:'ice'}`。
 */
import type { CallICECandidate, IceServerView } from './signal';

/** 一批最多 3 条：攒满就发（ARCH §2.6.1）。 */
const ICE_MAX_BATCH = 3;
/** 距第一次入缓冲最多 200ms 就发（先到者触发，不是"两条规则各写一份"）。 */
const ICE_MAX_DELAY_MS = 200;

export interface IceBatchOptions {
  maxBatch?: number;
  maxDelayMs?: number;
  /** 可注入的定时器（单测用假的，生产用 window.setTimeout）。 */
  setTimer?: (fn: () => void, ms: number) => number;
  clearTimer?: (h: number) => void;
}

/**
 * ICE 候选的批量缓冲。
 *
 * 规则（§2.6.1 表，逐条对应）：
 *   - 攒满 `maxBatch` 条 **或** 距首次入缓冲超过 `maxDelayMs`，**先到者触发**；
 *   - `flush()` 是**唯一**发送动作（两条触发路径共用它，绝不各写一份）；
 *   - `icegatheringstate === 'complete'` 时必须 `flush()` —— 否则最后不足
 *     3 条的尾巴会一直卡在缓冲里，等到 ICE 超时（「偶尔接通没声音」的经典成因）；
 *   - 不去重、不排序、不按类型分组：ICE 本身对顺序与重复都不敏感，
 *     **去重逻辑才是 bug 来源**；
 *   - flush 之后继续 trickle → 走同一条路径，不需要特殊分支。
 */
export class IceBatcher {
  private buf: CallICECandidate[] = [];
  private timer: number | null = null;
  private readonly maxBatch: number;
  private readonly maxDelayMs: number;
  private readonly setTimer: (fn: () => void, ms: number) => number;
  private readonly clearTimer: (h: number) => void;
  private readonly send: (batch: CallICECandidate[]) => void;
  /** 已经发出去的批次数（单测与排查用；生产不看它）。 */
  sentBatches = 0;

  constructor(send: (batch: CallICECandidate[]) => void, opts: IceBatchOptions = {}) {
    this.send = send;
    this.maxBatch = opts.maxBatch && opts.maxBatch > 0 ? opts.maxBatch : ICE_MAX_BATCH;
    this.maxDelayMs = opts.maxDelayMs && opts.maxDelayMs > 0 ? opts.maxDelayMs : ICE_MAX_DELAY_MS;
    this.setTimer =
      opts.setTimer ??
      ((fn, ms) => window.setTimeout(fn, ms) as unknown as number);
    this.clearTimer =
      opts.clearTimer ??
      ((h) => window.clearTimeout(h));
  }

  /** 入缓冲。攒满就立刻发。 */
  add(c: CallICECandidate): void {
    if (!c || typeof c.candidate !== 'string' || c.candidate.length === 0) {
      // 空候选串到对端只会让 addIceCandidate 抛错，源头就别再往下传。
      return;
    }
    this.buf.push(c);
    if (this.buf.length >= this.maxBatch) {
      this.flush();
      return;
    }
    if (this.timer === null) {
      this.timer = this.setTimer(() => {
        this.timer = null;
        this.flush();
      }, this.maxDelayMs);
    }
  }

  /**
   * 强制冲出缓冲里的全部候选。
   *
   * 空缓冲**不发**：服务端把空数组判成 `invalid_call`（「宁可拒绝一次明显的
   * 坏请求」），所以「flush 时没东西」必须是无操作，而不是发一个空批。
   */
  flush(): void {
    if (this.timer !== null) {
      this.clearTimer(this.timer);
      this.timer = null;
    }
    if (this.buf.length === 0) return;
    const batch = this.buf;
    this.buf = [];
    this.sentBatches += 1;
    this.send(batch);
  }

  /** 还没发出去的条数（单测断言「complete 之后没有残留缓冲」用）。 */
  pending(): number {
    return this.buf.length;
  }

  /** 停止计时器（挂断时调，避免一个 200ms 的定时器在通话结束后再发一帧）。 */
  dispose(): void {
    if (this.timer !== null) {
      this.clearTimer(this.timer);
      this.timer = null;
    }
    this.buf = [];
  }
}

/** 中继事实（Q8 成本可见性的唯一数据源）。 */
export interface RelayFacts {
  used: boolean;
  bytesIn: number;
  bytesOut: number;
}

export interface PeerHandlers {
  /** 一批本地候选（1–3 条）。调 `flush()` 或攒满 3 条时触发。 */
  onIceBatch: (batch: CallICECandidate[]) => void;
  /** 连接建立（connectionState === 'connected'）。 */
  onConnected: () => void;
  /** ICE 失败 / 断连（由 callMachine 决定上报 ice_failed 还是等待自愈）。 */
  onIceFailed: () => void;
  /** 远端轨道到手。**渲染以轨道为准**：`video` 轨真到了才显示视频区。 */
  onRemoteStream: (stream: MediaStream) => void;
}

/** `RTCPeerConnection.icecandidate` → 我们的候选结构（字段名不许有第二套）。 */
function toCandidate(init: RTCIceCandidate): CallICECandidate | null {
  const cand = init.candidate;
  if (!cand || cand.length === 0) return null;
  return {
    candidate: cand,
    sdp_mid: init.sdpMid ?? '0',
    sdp_mline_index: typeof init.sdpMLineIndex === 'number' ? init.sdpMLineIndex : 0,
  };
}

/**
 * 单个 PeerConnection 的封装。生命周期：`new` → (`addLocalStream`) →
 * `createOffer`/`acceptOffer` → `acceptAnswer` → (`addRemoteCandidates`) → `close`。
 *
 * 🔴 `close()` 只关 PC，**不释放本地媒体**：媒体由 `media.ts::releaseMedia()`
 * 单点释放（8 个出口全走它）。这里再停一次流，就会出现「PC 关了但
 * `released` 没置位」或反过来的一半状态。
 */
export class PeerSession {
  private pc: RTCPeerConnection;
  private batcher: IceBatcher;
  private closed = false;
  private remoteStream: MediaStream | null = null;

  constructor(iceServers: IceServerView[], handlers: PeerHandlers, iceOpts?: IceBatchOptions) {
    // `iceServers` 直接用服务端下发的那一份：`urls` / `username` / `credential`
    // 与 RTCIceServer 同名同形，前端不做任何转换（转换过一次就有一处会漏 credential）。
    this.pc = new window.RTCPeerConnection({
      iceServers: iceServers as RTCIceServer[],
      // 不做两段式重建：'all' 让 ICE 自己按 host > srflx > relay 的优先级挑。
      iceTransportPolicy: 'all',
    });
    this.batcher = new IceBatcher(handlers.onIceBatch, iceOpts);

    this.pc.onicecandidate = (ev) => {
      if (!ev.candidate) return;
      const c = toCandidate(ev.candidate);
      if (c) this.batcher.add(c);
    };

    this.pc.onicegatheringstatechange = () => {
      // 🔴 强制 flush：这是「最后不足 3 条的尾巴」唯一的出口。
      // 少了这一条，尾巴会一直躺在缓冲里，对端永远等不到那几个候选。
      if (this.pc.iceGatheringState === 'complete') this.batcher.flush();
    };

    this.pc.onconnectionstatechange = () => {
      const st = this.pc.connectionState;
      if (st === 'connected') handlers.onConnected();
      else if (st === 'failed') handlers.onIceFailed();
      // 'disconnected' **不**直接判失败：手机切网会短暂 disconnected 然后自愈，
      // 立刻上报 ice_failed 会把一次可恢复的抖动变成挂断（15s 兜底在 callMachine）。
    };

    this.pc.ontrack = (ev) => {
      const stream = ev.streams && ev.streams[0] ? ev.streams[0] : null;
      if (stream) {
        this.remoteStream = stream;
        handlers.onRemoteStream(stream);
      }
    };
  }

  /** 把本地流挂上去。多路（麦克风 + 摄像头）分别挂，保留各自的 sender。 */
  addLocalStream(stream: MediaStream | null): void {
    if (!stream || this.closed) return;
    for (const track of stream.getTracks()) this.pc.addTrack(track, stream);
  }

  /** 主叫：生成 offer。挂断后调用返回空串（不再抛，避免终态路径上炸出新错误）。 */
  async createOffer(): Promise<string> {
    if (this.closed) return '';
    const offer = await this.pc.createOffer();
    await this.pc.setLocalDescription(offer);
    return offer.sdp ?? '';
  }

  /** 被叫：吃下 offer，产出 answer。 */
  async acceptOffer(sdp: string): Promise<string> {
    if (this.closed) return '';
    await this.pc.setRemoteDescription({ type: 'offer', sdp });
    const answer = await this.pc.createAnswer();
    await this.pc.setLocalDescription(answer);
    return answer.sdp ?? '';
  }

  /** 主叫：吃下 answer。 */
  async acceptAnswer(sdp: string): Promise<void> {
    if (this.closed) return;
    await this.pc.setRemoteDescription({ type: 'answer', sdp });
  }

  /**
   * 逐条 `addIceCandidate`。
   *
   * 🔴 必须**逐条 try/catch**：`addIceCandidate` 的 rejection 会打断整个循环
   * （`Promise.all` 更糟，一条坏候选让其余全不生效），而 ICE 对「少一条候选」
   * 是能容忍的 —— 只要不是**全部**都失败。
   */
  async addRemoteCandidates(cands: CallICECandidate[] | null): Promise<void> {
    if (this.closed) return;
    const list = cands ?? []; // 服务端 nil 切片会序列化成 null
    for (const c of list) {
      try {
        await this.pc.addIceCandidate({
          candidate: c.candidate,
          sdpMid: c.sdp_mid,
          sdpMLineIndex: c.sdp_mline_index,
        });
      } catch {
        // 单条失败不影响其余：继续下一条。
      }
    }
  }

  /** 本地有没有远端视频轨（渲染以轨道为准，不用 media_type 预判）。 */
  hasRemoteVideo(): boolean {
    return !!this.remoteStream && this.remoteStream.getVideoTracks().length > 0;
  }

  remoteStreamOrNull(): MediaStream | null {
    return this.remoteStream;
  }

  /** 静音 = `track.enabled=false`，**不**重协商、不 removeTrack。 */
  setMicEnabled(enabled: boolean): void {
    this.setKindEnabled('audio', enabled);
  }

  /** 关摄像头同理：保留 sender，只翻 enabled。 */
  setCamEnabled(enabled: boolean): void {
    this.setKindEnabled('video', enabled);
  }

  private setKindEnabled(kind: 'audio' | 'video', enabled: boolean): void {
    if (this.closed) return;
    try {
      for (const sender of this.pc.getSenders()) {
        const t = sender.track;
        if (t && t.kind === kind) t.enabled = enabled;
      }
    } catch {
      /* PC 已经关了 —— 终态路径上不必抛 */
    }
  }

  /**
   * 中继事实：找 `state==='succeeded'` 且 `nominated` 的 `candidate-pair`，
   * 再看两端候选的 `candidateType`，任一为 `'relay'` 即 true。
   *
   * 字节数取该 pair 的 `bytesReceived` / `bytesSent`（上行 `hangup` 就带这三个值）。
   * 🔴 不报就是恒 0，而恒 0 与「真的没走中继」在聚合里完全同形 —— Q8 的
   * 成本可见性会静默失效，而且**看不出来**。
   */
  async stats(): Promise<RelayFacts> {
    const empty: RelayFacts = { used: false, bytesIn: 0, bytesOut: 0 };
    if (this.closed) return empty;
    let report: RTCStatsReport;
    try {
      report = await this.pc.getStats();
    } catch {
      return empty;
    }

    const byId = new Map<string, Record<string, unknown>>();
    const pairs: Record<string, unknown>[] = [];
    report.forEach((v) => {
      const stat = v as unknown as Record<string, unknown>;
      byId.set(String(stat.id), stat);
      if (stat.type === 'candidate-pair') pairs.push(stat);
    });

    const nominated =
      pairs.find((p) => p.state === 'succeeded' && p.nominated === true) ??
      pairs.find((p) => p.state === 'succeeded');
    if (!nominated) return empty;

    const local = byId.get(String(nominated.localCandidateId));
    const remote = byId.get(String(nominated.remoteCandidateId));
    const isRelay =
      (local && local.candidateType === 'relay') || (remote && remote.candidateType === 'relay');

    const num = (v: unknown): number => (typeof v === 'number' && isFinite(v) ? v : 0);
    return {
      used: !!isRelay,
      bytesIn: num(nominated.bytesReceived),
      bytesOut: num(nominated.bytesSent),
    };
  }

  /** 关 PC。**不**释放本地媒体（那是 `releaseMedia()` 的事）。 */
  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.batcher.dispose();
    try {
      this.pc.onicecandidate = null;
      this.pc.onicegatheringstatechange = null;
      this.pc.onconnectionstatechange = null;
      this.pc.ontrack = null;
      this.pc.close();
    } catch {
      /* 已经关了 */
    }
    this.remoteStream = null;
  }
}
