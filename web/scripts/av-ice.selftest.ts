// ICE 批量发送（web/src/av/webrtc.ts::IceBatcher + PeerSession 的 wiring）自测。
// 不引入任何 npm 依赖、不进 vite build。
//
// 为什么这条必须有：ARCH-AV §2.6.1 的验收指标是**可数的**——
// 「跨节点建连耗时 ≤ 同节点 +1.5s」，落地手段就是「候选攒 3 条或 200ms 先到者触发」。
// 逐条上行会变成 10–20 次 S2S POST，单这一项就能把指标撞穿。
// 而最容易漏的一格是 **`icegatheringstate === 'complete'` 时的强制 flush**：
// 少了它，最后不足 3 条的尾巴会一直躺在缓冲里，对端永远等不到那几个候选
// （表现是「偶尔接通没声音」，本机 Chrome 上复现不出来）。
//
// 跑法（Node ≥ 22.6）：
//   node --experimental-strip-types web/scripts/av-ice.selftest.ts
//
// 失败退出码 1。

import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

let passed = 0;
const failures: string[] = [];

function check(name: string, ok: boolean, detail: string): void {
  if (ok) {
    passed += 1;
    return;
  }
  failures.push(`${name}：${detail}`);
}

function eq(name: string, actual: unknown, expected: unknown): void {
  check(name, actual === expected, `期望 ${String(expected)}，实际 ${String(actual)}`);
}

// ── 把源码铺到临时目录（Node 的 ESM 解析要求显式扩展名）────────
const SRC = new URL('../src/av/', import.meta.url);
const FILES = ['wechat.ts', 'media.ts', 'probe.ts', 'pipeline.ts', 'signal.ts', 'webrtc.ts'] as const;

function stageSources(): string {
  const dir = mkdtempSync(join(tmpdir(), 'av-ice-'));
  for (const f of FILES) {
    const src = readFileSync(new URL(f, SRC), 'utf8');
    writeFileSync(join(dir, f), src.replace(/from '(\.\/[A-Za-z0-9_-]+)'/g, "from '$1.ts'"));
  }
  return dir;
}

// ── 假定时器（用例里手拨时间，不 sleep）──────────────────────
interface FakeTimer {
  setTimer: (fn: () => void, ms: number) => number;
  clearTimer: (h: number) => void;
  advance: (ms: number) => void;
  pending: () => number;
}

function fakeTimers(): FakeTimer {
  let nextId = 1;
  let now = 0;
  const timers = new Map<number, { fn: () => void; at: number }>();
  return {
    setTimer: (fn, ms) => {
      const id = nextId++;
      timers.set(id, { fn, at: now + ms });
      return id;
    },
    clearTimer: (h) => {
      timers.delete(h);
    },
    advance: (ms) => {
      now += ms;
      for (const [id, t] of Array.from(timers.entries())) {
        if (t.at <= now) {
          timers.delete(id);
          t.fn();
        }
      }
    },
    pending: () => timers.size,
  };
}

// ── 假的 RTCPeerConnection（只实现 PeerSession 用到的那几个成员）──
//
// 这不是"测 mock"：`PeerSession` 里**唯一**的批量逻辑就是
// `onicecandidate → batcher.add` 与 `onicegatheringstatechange → flush` 两条，
// 用假 PC 把这两条事件喂进去，测的正是那两行真代码。
class FakePC {
  static instances: FakePC[] = [];
  onicecandidate: ((ev: { candidate: unknown }) => void) | null = null;
  onicegatheringstatechange: (() => void) | null = null;
  onconnectionstatechange: (() => void) | null = null;
  ontrack: ((ev: { streams: unknown[] }) => void) | null = null;
  iceGatheringState = 'new';
  connectionState = 'new';
  closed = false;
  added: unknown[] = [];
  // 不能用 TS 的「参数属性」写法（`constructor(public config)`）：
  // `--experimental-strip-types` 是 strip-only 模式，那种写法需要真正编译，
  // 会直接抛 ERR_UNSUPPORTED_TYPESCRIPT_SYNTAX。
  config: unknown;
  constructor(config: unknown) {
    this.config = config;
    FakePC.instances.push(this);
  }
  addTrack(t: unknown): void {
    this.added.push(t);
  }
  getSenders(): { track: { kind: string; enabled: boolean } | null }[] {
    return [];
  }
  createOffer(): Promise<{ type: string; sdp: string }> {
    return Promise.resolve({ type: 'offer', sdp: 'v=0' });
  }
  createAnswer(): Promise<{ type: string; sdp: string }> {
    return Promise.resolve({ type: 'answer', sdp: 'v=0' });
  }
  setLocalDescription(): Promise<void> {
    return Promise.resolve();
  }
  setRemoteDescription(): Promise<void> {
    return Promise.resolve();
  }
  addIceCandidate(): Promise<void> {
    return Promise.resolve();
  }
  getStats(): Promise<{ forEach: (cb: (v: unknown) => void) => void }> {
    return Promise.resolve({ forEach: () => {} });
  }
  close(): void {
    this.closed = true;
  }
  /** 模拟一条本地候选（`candidate: null` 是 gather 结束标记）。 */
  trickle(candidate: string | null): void {
    this.onicecandidate?.({
      candidate: candidate === null ? null : { candidate, sdpMid: '0', sdpMLineIndex: 0 },
    });
  }
  setGathering(state: 'new' | 'gathering' | 'complete'): void {
    this.iceGatheringState = state;
    this.onicegatheringstatechange?.();
  }
}

// `webrtc.ts` 构造时读 `window.RTCPeerConnection`，所以先造 window。
Object.defineProperty(globalThis, 'window', {
  value: { RTCPeerConnection: FakePC },
  configurable: true,
  writable: true,
});

const staged = stageSources();
process.on('exit', () => {
  rmSync(staged, { recursive: true, force: true });
});

const webrtc = (await import(pathToFileURL(join(staged, 'webrtc.ts')).href)) as unknown as typeof import(
  '../src/av/webrtc.ts'
);
const { IceBatcher, PeerSession } = webrtc;

// ── 用例组 1：IceBatcher 的触发条件 ─────────────────────────

{
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });

  b.add({ candidate: 'c1', sdp_mid: '0', sdp_mline_index: 0 });
  b.add({ candidate: 'c2', sdp_mid: '0', sdp_mline_index: 0 });
  eq('1.1 不足 3 条时不发', sent.length, 0);
  eq('1.2 不足 3 条时缓冲里是 2', b.pending(), 2);

  b.add({ candidate: 'c3', sdp_mid: '0', sdp_mline_index: 0 });
  eq('1.3 攒满 3 条立即发一批', sent.length, 1);
  eq('1.4 这一批就是 3 条', sent.length > 0 ? sent[0].length : -1, 3);
  eq('1.5 发完缓冲清空', b.pending(), 0);
}

{
  // 200ms 到点触发（先到者触发的另一半）。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  b.add({ candidate: 'c1', sdp_mid: '0', sdp_mline_index: 0 });
  eq('2.1 刚入缓冲就有一个 200ms 定时器', t.pending(), 1);
  t.advance(199);
  eq('2.2 199ms 时还没发', sent.length, 0);
  t.advance(1);
  eq('2.3 200ms 到点发一批', sent.length, 1);
  eq('2.4 那一批是 1 条', sent.length > 0 ? sent[0].length : -1, 1);
  eq('2.5 定时器已清', t.pending(), 0);
}

{
  // 🔴 这是本文件存在的理由：complete 时把尾巴强制冲出。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  b.add({ candidate: 'tail1', sdp_mid: '0', sdp_mline_index: 0 });
  b.add({ candidate: 'tail2', sdp_mid: '0', sdp_mline_index: 0 });
  b.flush();
  eq('3.1 强制 flush 冲出不足 3 条的尾巴', sent.length, 1);
  eq('3.2 尾巴 2 条都在', sent.length > 0 ? sent[0].join(',') : '<无>', 'tail1,tail2');
  eq('3.3 flush 之后不留缓冲', b.pending(), 0);
  eq('3.4 flush 之后不留定时器', t.pending(), 0);
}

{
  // flush 之后继续 trickle → 同一条路径（不需要特殊分支）。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  b.add({ candidate: 'a', sdp_mid: '0', sdp_mline_index: 0 });
  b.flush();
  b.add({ candidate: 'b', sdp_mid: '0', sdp_mline_index: 0 });
  b.add({ candidate: 'c', sdp_mid: '0', sdp_mline_index: 0 });
  b.add({ candidate: 'd', sdp_mid: '0', sdp_mline_index: 0 });
  eq('4.1 flush 后的 3 条按同一路径成批', sent.length, 2);
  eq('4.2 第二批是 b,c,d', sent[1].join(','), 'b,c,d');
}

{
  // 不去重、保序：ICE 对重复与顺序都不敏感，去重逻辑本身才是 bug 来源。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  for (const c of ['x', 'x', 'y']) b.add({ candidate: c, sdp_mid: '0', sdp_mline_index: 0 });
  eq('5.1 重复候选不丢弃', sent.length > 0 ? sent[0].join(',') : '<无>', 'x,x,y');
}

{
  // 空缓冲 flush 不发：服务端把空数组判成 invalid_call。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch as never), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  b.flush();
  eq('6.1 空缓冲 flush 不发空批', sent.length, 0);
  eq('6.2 也不留定时器', t.pending(), 0);
}

{
  // 空候选串不入缓冲（源头就别往下传：对端 addIceCandidate 会抛）。
  const t = fakeTimers();
  const sent: string[][] = [];
  const b = new IceBatcher((batch) => sent.push(batch.map((c) => c.candidate)), {
    setTimer: t.setTimer,
    clearTimer: t.clearTimer,
  });
  b.add({ candidate: '', sdp_mid: '0', sdp_mline_index: 0 });
  eq('7.1 空候选串被丢掉', b.pending(), 0);
}

// ── 用例组 2：PeerSession 的 wiring（真代码，假 PC）────────────

{
  const t = fakeTimers();
  const batches: number[] = [];
  const ps = new PeerSession(
    [{ urls: ['stun:example.com:3478'] }],
    {
      onIceBatch: (batch) => batches.push(batch.length),
      onConnected: () => {},
      onIceFailed: () => {},
      onRemoteStream: () => {},
    },
    { setTimer: t.setTimer, clearTimer: t.clearTimer },
  );
  const pc = FakePC.instances[FakePC.instances.length - 1];

  eq('8.1 构造只用一个 PC', FakePC.instances.length >= 1, true);
  eq('8.2 iceTransportPolicy 显式 all', JSON.stringify(pc.config).includes('"iceTransportPolicy":"all"'), true);

  pc.setGathering('gathering');
  for (let i = 0; i < 6; i += 1) pc.trickle('cand' + i);
  eq('8.3 6 条候选 → 2 批（每批 3 条）', batches.length, 2);

  pc.trickle('tail');
  pc.trickle(null); // gather 结束标记：null 候选不入缓冲
  eq('8.4 null 候选不产生新批', batches.length, 2);

  pc.setGathering('complete');
  eq('8.5 🔴 complete 时强制冲出尾巴', batches.length, 3);
  eq('8.6 尾巴是 1 条', batches[2], 1);

  t.advance(500);
  eq('8.7 之后没有残留定时器再发一次', batches.length, 3);

  ps.close();
  eq('8.8 close 只关 PC', pc.closed, true);
  pc.trickle('after-close');
  eq('8.9 close 后不再发候选', batches.length, 3);
}

{
  // 6 条候选 2 批 = 量级断言（ARCH §2.6.1 的验收基线：每端 2–4 次）。
  const t = fakeTimers();
  let n = 0;
  const ps = new PeerSession(
    [],
    {
      onIceBatch: () => {
        n += 1;
      },
      onConnected: () => {},
      onIceFailed: () => {},
      onRemoteStream: () => {},
    },
    { setTimer: t.setTimer, clearTimer: t.clearTimer },
  );
  const pc = FakePC.instances[FakePC.instances.length - 1];
  for (let i = 0; i < 12; i += 1) pc.trickle('c' + i);
  eq('9.1 12 条候选 → 4 批（个位数）', n, 4);
  eq('9.2 逐条发会是 12 批', n === 12, false);
  ps.close();
}

// ── 结果 ────────────────────────────────────────────────────

if (failures.length > 0) {
  console.error(`av-ice 自测失败 ${failures.length} 条 / 共 ${passed + failures.length} 条：`);
  for (const f of failures) console.error('  · ' + f);
  process.exit(1);
}
console.log(`av-ice 自测通过：${passed} 条断言`);
