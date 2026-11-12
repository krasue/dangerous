// 客户端通话状态机（web/src/av/callMachine.ts）自测：零依赖、不进 vite build。
//
// 测的是**纯 reducer**：没有 React、没有网络、没有定时器，所以每条迁移都能
// 用手拨事件精确复现。这里守的是几条「写错了界面上看不出来」的红线：
//   · 除 `call.state` 外没有任何帧能收敛终态（结构性：action 联合里就没那几个成员）；
//   · `result` / `reason` / `ended_at` 带 omitempty，键**不存在**时不能当成空串；
//   · 摄像头失败**不产生状态迁移**（T2b：逐字段相等，只有标记变化）；
//   · 终态不可逆（WS 重连会重放旧帧）；
//   · 每个非终态状态都有定时器（任何状态都不许"停住不动"）。
//
// 跑法（Node ≥ 22.6）：
//   node --experimental-strip-types web/scripts/av-callmachine.selftest.ts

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

// ── 铺源码到临时目录（Node ESM 要求显式扩展名）──────────────
const SRC = new URL('../src/av/', import.meta.url);
const FILES = ['wechat.ts', 'media.ts', 'probe.ts', 'pipeline.ts', 'signal.ts', 'callMachine.ts', 'callFrames.ts', 'frameToAction.ts', 'callEffects.ts'] as const;

const staged = mkdtempSync(join(tmpdir(), 'av-cm-'));
process.on('exit', () => {
  rmSync(staged, { recursive: true, force: true });
});
for (const f of FILES) {
  const src = readFileSync(new URL(f, SRC), 'utf8');
  writeFileSync(join(staged, f), src.replace(/from '(\.\/[A-Za-z0-9_-]+)'/g, "from '$1.ts'"));
}

const cm = (await import(pathToFileURL(join(staged, 'callMachine.ts')).href)) as unknown as typeof import(
  '../src/av/callMachine.ts'
);
const { reduce, isTerminal, timersFor, terminalText, IDLE, shouldApplyDownSeq } = cm;
const { actionForFrame } = (await import(pathToFileURL(join(staged, 'frameToAction.ts')).href)) as unknown as typeof import(
  '../src/av/frameToAction.ts'
);
const { callFrameTypeOf } = (await import(pathToFileURL(join(staged, 'callFrames.ts')).href)) as unknown as typeof import(
  '../src/av/callFrames.ts'
);
const { effectsFor, inviteFor, calleePlan } = (await import(pathToFileURL(join(staged, 'callEffects.ts')).href)) as unknown as typeof import(
  '../src/av/callEffects.ts'
);
type CallSnapshot = import('../src/av/callMachine.ts').CallSnapshot;
type CallAction = import('../src/av/callMachine.ts').CallAction;
type CallEffect = import('../src/av/callEffects.ts').CallEffect;

function run(state: CallSnapshot, actions: CallAction[]): CallSnapshot {
  return actions.reduce((s, a) => reduce(s, a), state);
}

const CALLER_START: CallAction[] = [
  { type: 'local/prepare', role: 'caller', callId: null, mediaType: 'audio', peerId: 2, peerName: 'bob' },
  { type: 'local/prepared', callId: 'call_1' },
];

// ── 1. 主叫 happy path ─────────────────────────────────────
{
  let s = run({ ...IDLE }, CALLER_START);
  eq('1.1 preparing → calling', s.phase, 'calling');
  eq('1.2 角色', s.role, 'caller');
  eq('1.3 callId 落位', s.callId, 'call_1');

  s = reduce(s, { type: 'frame/ringing', data: { call_id: 'call_1', seq: 1 } });
  eq('1.4 ringing 帧不改变状态（仅文案）', s.phase, 'calling');
  eq('1.5 但记下 ringAck', s.ringAck, true);

  s = reduce(s, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } });
  eq('1.6 accept → connected', s.phase, 'connected');

  s = reduce(s, { type: 'local/media-connected' });
  eq('1.7 ICE 成功 → active', s.phase, 'active');

  s = reduce(s, { type: 'local/hangup' });
  eq('1.8 挂断 → ended', s.phase, 'ended');
  eq('1.9 文案', terminalText(s), '通话已结束');
}

// ── 2. 🔴 结构性红线：没有那四个帧的入口 ───────────────────
{
  const src = readFileSync(new URL('callMachine.ts', new URL('../src/av/', import.meta.url)), 'utf8');
  for (const forbidden of ['frame/reject', 'frame/cancel', 'frame/hangup', 'frame/busy']) {
    check(
      `2.x action 联合里不得存在 ${forbidden}`,
      !src.includes(`'${forbidden}'`),
      `源码里出现了 ${forbidden} —— 这四种帧没有生产者，写 handler 就等于把"永不触发"的路径当成终态出口`,
    );
  }
  check('2.5 只有 call.state 能写终态', src.includes("case 'frame/state'"), 'frame/state 的 case 不见了');
}

// ── 3. call.state 的终态映射（PRD §7.2）─────────────────────
{
  const callerInCalling = run({ ...IDLE }, CALLER_START);

  const rejected = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'rejected' },
  });
  eq('3.1 rejected', rejected.phase, 'rejected');
  eq('3.2 rejected 文案', terminalText(rejected), '对方已拒绝');

  const missed = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'missed', reason: 'no_answer' },
  });
  eq('3.3 missed', missed.phase, 'missed');
  eq('3.4 missed 文案', terminalText(missed), '无人接听');

  const busy = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'busy' },
  });
  eq('3.5 busy → failed', busy.phase, 'failed');
  eq('3.6 busy 文案', terminalText(busy), '对方正在通话中');

  const iceFailed = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'failed', reason: 'ice_failed' },
  });
  eq('3.7 ice_failed → failed', iceFailed.phase, 'failed');
  eq('3.8 ice_failed 文案', terminalText(iceFailed), '连接失败');

  const peerOffline = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'ended', reason: 'peer_offline' },
  });
  eq('3.9 peer_offline 文案', terminalText(peerOffline), '对方已断开');

  const elsewhere = reduce(callerInCalling, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'canceled', reason: 'answered_elsewhere' },
  });
  eq('3.10 双设备竞态 → ended（主叫侧）', elsewhere.phase, 'ended');
  eq('3.11 双设备竞态文案', terminalText(elsewhere), '已在其它设备接听');
}

{
  // 被叫：主叫取消 → **未接**（T13，不是已拒接）。
  const callee = run({ ...IDLE }, [
    {
      type: 'frame/invite',
      data: {
        call_id: 'call_2',
        seq: 1,
        media_type: 'audio',
        from: { id: 7, username: 'alice', nickname: 'A' },
        started_at: '2026-11-12T10:00:00Z',
        ring_timeout_ms: 45000,
      },
    },
  ]);
  eq('4.1 invite → ringing', callee.phase, 'ringing');
  eq('4.2 主叫昵称', callee.peerName, 'A');

  const canceled = reduce(callee, {
    type: 'frame/state',
    data: { call_id: 'call_2', seq: 2, state: 'ended', result: 'canceled', reason: 'caller_cancel' },
  });
  eq('4.3 被叫侧取消 → missed', canceled.phase, 'missed');
  eq('4.4 文案', terminalText(canceled), '对方已取消');

  // 主叫侧同一个 result 是 ended。
  const caller = run({ ...IDLE }, CALLER_START);
  const callerCanceled = reduce(caller, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'canceled', reason: 'caller_cancel' },
  });
  eq('4.5 主叫侧同一个 result 是 ended', callerCanceled.phase, 'ended');

  // 双设备竞态：**被叫侧的败者设备**收到的是 result=canceled + reason=answered_elsewhere。
  //
  // 这一格原先没测，于是它一直错着：terminalFor 只收 result，canceled 分支再看
  // role/phase → 被叫 ringing 一律 'missed'，文案落到「对方已取消」。
  // 两个错叠在一起：把「已接听」说成「未接」（会诱导用户回拨，而他其实接过），
  // 还替主叫说了一句他没说过的话。
  //
  // 上面 3.10/3.11 只测了主叫侧 —— 主叫那条路本来就是对的，所以「测了主叫」
  // 看起来像覆盖了这个 case。**单侧覆盖**正是它活下来的原因。
  const elsewhereCallee = reduce(callee, {
    type: 'frame/state',
    data: { call_id: 'call_2', seq: 3, state: 'ended', result: 'canceled', reason: 'answered_elsewhere' },
  });
  eq('4.6 双设备竞态 → ended（被叫侧）', elsewhereCallee.phase, 'ended');
  eq('4.7 被叫侧文案是「已在其它设备接听」', terminalText(elsewhereCallee), '已在其它设备接听');

  // 🔴 反向守护（比 4.6/4.7 更重要）：**没有 reason 的被叫侧 canceled 仍是 missed**。
  // 这是 T6（主叫真取消）。没有这一条，下一个人会以为「被叫侧 canceled 一律是
  // answered_elsewhere」，然后把 `if (reason === ...)` 写成 unconditional 的
  // `return 'ended'`，T6 就坏了 —— 而 4.6/4.7 依然全绿。
  const realCancel = reduce(callee, {
    type: 'frame/state',
    data: { call_id: 'call_2', seq: 4, state: 'ended', result: 'canceled' },
  });
  eq('4.8 无 reason 的被叫侧取消仍是 missed（T6 反向守护）', realCancel.phase, 'missed');
  eq('4.9 且文案是「对方已取消」', terminalText(realCancel), '对方已取消');
}

// ── 5. 🔴 omitempty：键不存在 ≠ 空串 ────────────────────────
{
  const caller = run({ ...IDLE }, CALLER_START);
  // 终态帧**只有** state 与 seq：没有 result / reason / ended_at。
  const bare = reduce(caller, { type: 'frame/state', data: { call_id: 'call_1', seq: 3, state: 'ended' } });
  eq('5.1 无 result 的终态帧仍是终态', bare.phase, 'ended');
  eq('5.2 reason 落成空串而不是 "undefined"', bare.reason, '');
  eq('5.3 ended_at 落成空串', bare.endedAt, '');

  // 非终态帧里 result 键不存在 → 不许因为「读不到 result」就停在 connected 不收敛。
  const connected = reduce(caller, { type: 'frame/state', data: { call_id: 'call_1', seq: 3, state: 'connected' } });
  eq('5.4 state=connected → connected', connected.phase, 'connected');
  eq('5.5 非终态帧不写 result', connected.result, '');
}

// ── 6. 去重与乱序 ──────────────────────────────────────────
{
  const caller = run({ ...IDLE }, CALLER_START);
  const s1 = reduce(caller, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } });
  eq('6.1 seq 2 生效', s1.phase, 'connected');

  // 同 seq 重放（WS 重连）→ 整帧丢弃。
  const s2 = reduce(s1, { type: 'frame/state', data: { call_id: 'call_1', seq: 2, state: 'ended', result: 'ended' } });
  eq('6.2 同 seq 的帧被丢弃', s2.phase, 'connected');

  // 更旧的 seq（乱序）→ 丢弃。
  const s3 = reduce(s2, { type: 'frame/ringing', data: { call_id: 'call_1', seq: 1 } });
  eq('6.3 旧 seq 被丢弃', s3.lastDownSeq, 2);

  check('6.4 水位函数：严格大于才应用', shouldApplyDownSeq(5, 5) === false && shouldApplyDownSeq(5, 6) === true, '判据不是严格大于');
  check('6.5 水位函数：非法 seq 一律丢弃', shouldApplyDownSeq(0, NaN) === false, 'NaN 被当成有效序号');

  // 🔴 上行 seq 不许进这个水位：本 reducer 根本没有上行字段（结构性）。
  const fields = Object.keys(s1);
  check('6.6 状态里没有上行 seq 字段', !fields.includes('lastUpSeq') && !fields.includes('upSeq'), `字段：${fields.join(',')}`);
}

// ── 7. 终态不可逆 ──────────────────────────────────────────
{
  const caller = run({ ...IDLE }, CALLER_START);
  const ended = reduce(caller, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'rejected' },
  });
  eq('7.1 先到 rejected', ended.phase, 'rejected');

  // 迟到的 connected / accept 不许把终态改回去。
  const late = run(ended, [
    { type: 'frame/state', data: { call_id: 'call_1', seq: 9, state: 'connected' } },
    { type: 'frame/accept', data: { call_id: 'call_1', seq: 10 } },
    { type: 'local/media-connected' },
  ]);
  eq('7.2 终态不被迟到帧改写', late.phase, 'rejected');

  // 唯一合法出口。
  const cleared = reduce(ended, { type: 'local/close-after-terminal' });
  eq('7.3 展示完成 → idle', cleared.phase, 'idle');
}

// ── 8. T2b：摄像头失败不产生状态迁移 ──────────────────────
{
  let s: CallSnapshot = run({ ...IDLE }, CALLER_START);
  s = reduce(s, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } });
  const before = { ...s };
  const after = reduce(s, { type: 'local/camera-unavailable' });
  eq('8.1 状态不变', after.phase, before.phase);
  eq('8.2 打上 cameraUnavailable 标记', after.cameraUnavailable, true);
  // 逐字段相等（除 cameraUnavailable）：这条是 PRD 明写的单测要求。
  const diff = Object.keys(after).filter(
    (k) => k !== 'cameraUnavailable' && JSON.stringify((after as unknown as Record<string, unknown>)[k]) !==
      JSON.stringify((before as unknown as Record<string, unknown>)[k]),
  );
  eq('8.3 除标记外逐字段相等', diff.join(','), '');
  eq('8.4 通话照常继续', after.phase, 'connected');
}

// ── 9. 每个非终态状态都有定时器（不许停住不动）──────────────
{
  const phases: CallSnapshot['phase'][] = ['idle', 'preparing', 'calling', 'ringing', 'connected', 'active'];
  for (const p of phases) {
    const t = timersFor(p);
    if (p === 'idle') {
      eq('9.x idle 没有定时器', t, null);
    } else {
      check(`9.x ${p} 必须有定时器`, t !== null, '没有定时器的状态会永远停在那里');
    }
  }
  check('9.6 preparing 的 30s 与 calling 的 45s 是两个计时器', timersFor('preparing')?.preparingMs === 30000, 'preparing 不是 30s');
  check('9.7 connected 的 15s ICE 兜底', timersFor('connected')?.iceMs === 15000, 'connected 没有 15s');
  check('9.8 active 的媒体看门狗', timersFor('active')?.mediaWatchdogMs === 15000, 'active 没有看门狗');
  eq('9.9 终态没有定时器', timersFor('ended'), null);
}

// ── 10. T0c：preparing 的三个出口三句文案 ──────────────────
{
  const base = run({ ...IDLE }, [{ type: 'local/prepare', role: 'caller', callId: null, mediaType: 'audio', peerId: 2, peerName: 'bob' }]);
  eq('10.1 preparing', base.phase, 'preparing');

  const cancelled = reduce(base, { type: 'local/cancel' });
  eq('10.2 用户取消 → ended', cancelled.phase, 'ended');
  eq('10.3 用户取消的文案不提权限', /权限/.test(terminalText(cancelled)), false);

  const denied = reduce(base, { type: 'local/prepare-failed', reason: 'perm_denied_mic', note: '麦克风权限被拒绝' });
  eq('10.4 麦克风不可用 → failed', denied.phase, 'failed');
  eq('10.5 原因码保留', denied.reason, 'perm_denied_mic');

  const timeout = reduce(base, { type: 'local/prepare-timeout' });
  eq('10.6 本地 30s → ended', timeout.phase, 'ended');
  eq('10.7 30s 文案说明是权限', timeout.note, '未获得麦克风权限，已取消');
}

// ── 11. T14：非 idle 收到 invite 不弹来电界面 ──────────────
{
  let s = run({ ...IDLE }, CALLER_START);
  const before = s.phase;
  s = reduce(s, {
    type: 'frame/invite',
    data: {
      call_id: 'call_other',
      seq: 1,
      media_type: 'audio',
      from: { id: 9, username: 'carol', nickname: 'C' },
      started_at: '2026-11-12T10:00:00Z',
      ring_timeout_ms: 45000,
    },
  });
  eq('11.1 正在通话时收到 invite 不改状态', s.phase, before);
  eq('11.2 也不改成 ringing', s.phase === 'ringing', false);
  eq('11.3 但水位推进', s.lastDownSeq, 1);
}

// ── 12. 被叫 T10 / T11 ─────────────────────────────────────
{
  const invite: CallAction = {
    type: 'frame/invite',
    data: {
      call_id: 'call_2',
      seq: 1,
      media_type: 'video',
      from: { id: 7, username: 'alice', nickname: 'A' },
      started_at: '2026-11-12T10:00:00Z',
      ring_timeout_ms: 45000,
    },
  };
  const ringing = run({ ...IDLE }, [invite]);
  const accepted = reduce(ringing, { type: 'local/accept' });
  eq('12.1 接听 → connected', accepted.phase, 'connected');
  // media_type 是 UX 提示（主叫意图），不是媒体事实 —— 状态机上只是记录下来。
  eq('12.2 media_type 只是记录', ringing.mediaType, 'video');

  const rejected = reduce(ringing, { type: 'local/reject', busy: false });
  eq('12.3 拒接 → rejected', rejected.phase, 'rejected');
  const busy = reduce(ringing, { type: 'local/reject', busy: true });
  eq('12.4 本设备忙 → failed(busy)', busy.phase, 'failed');
  eq('12.5 忙的原因码', busy.reason, 'busy');
}

// ── 13. state 是闭集三值：canceled 是 result 的词 ───────────
{
  const caller = run({ ...IDLE }, CALLER_START);
  const canceledAsState = reduce(caller, {
    type: 'frame/state',
    data: { call_id: 'call_1', seq: 3, state: 'canceled' as unknown as 'ended', result: 'canceled' },
  });
  eq('13.1 非法 state 不驱动迁移', canceledAsState.phase, 'calling');
  eq('13.2 但水位推进（避免死循环重放）', canceledAsState.lastDownSeq, 3);
  check('13.3 canceled 永远不是 phase', canceledAsState.phase !== ('canceled' as unknown as string), 'canceled 被写进了 phase');
}

// ── 14. isTerminal 的闭集 ──────────────────────────────────
{
  eq('14.1 ended 是终态', isTerminal('ended'), true);
  eq('14.2 missed 是终态', isTerminal('missed'), true);
  eq('14.3 rejected 是终态', isTerminal('rejected'), true);
  eq('14.4 failed 是终态', isTerminal('failed'), true);
  eq('14.5 connected 不是终态', isTerminal('connected'), false);
  eq('14.6 idle 不是终态', isTerminal('idle'), false);
}

// ── 15. 帧 → 动作的映射（frameToAction.ts）──────────────────
//
// 这张表的错法是「看起来对」：`call.ringing` 与 `call.accept` 的**载荷类型
// 完全相同**（都是 CallControlData），两个目标 action 的 type 也都是合法字面量
// —— 互换它们：零类型错误、零 lint、零 tsc。现象是两端对同一件事有不同理解
// （被叫直接跳通话中 / 主叫永远响铃）。
//
// 注意 `call.offer` / `call.answer` **不是**这种风险：它们曾合并进同一格，
// 给它们各写一条断言只会得到两条恒真的。现在它们带 `kind` 分开，才值得断言。
{
  eq('15.1 invite', actionForFrame({ type: 'call.invite', data: {} })?.type, 'frame/invite');
  eq('15.2 ringing', actionForFrame({ type: 'call.ringing', data: {} })?.type, 'frame/ringing');
  eq('15.3 accept', actionForFrame({ type: 'call.accept', data: {} })?.type, 'frame/accept');
  // 方向必须带下来（不靠下游从 role 推断）。
  //
  // ⚠️ 这两条**刻意合并**了「type 是 frame/sdp」与「kind 对不对」两件事：合并
  // 之前它们是两条（`→ sdp` + `kind 是 offer`），而前者被后者严格包含 —— 留着
  // 就是虚报哨兵数（一条强断言 + 一条它的弱副本，弱的那条永远不会单独红）。
  // 合并之后每条仍然是**独立哨兵**：
  //   把 offer 那格的 kind 写成 'answer' → 只有 15.4 红（15.5 不动）；
  //   把 answer 那格改成别的 action      → 只有 15.5 红。
  const offer = actionForFrame({ type: 'call.offer', data: {} });
  const answer = actionForFrame({ type: 'call.answer', data: {} });
  check(
    '15.4 offer → frame/sdp 且 kind=offer',
    offer?.type === 'frame/sdp' && offer.kind === 'offer',
    offer?.type === 'frame/sdp' ? `kind 实际是 ${String(offer.kind)}` : `动作 type 实际是 ${String(offer?.type)}`,
  );
  check(
    '15.5 answer → frame/sdp 且 kind=answer',
    answer?.type === 'frame/sdp' && answer.kind === 'answer',
    answer?.type === 'frame/sdp' ? `kind 实际是 ${String(answer.kind)}` : `动作 type 实际是 ${String(answer?.type)}`,
  );
  eq('15.6 ice', actionForFrame({ type: 'call.ice', data: {} })?.type, 'frame/ice');
  eq('15.7 state', actionForFrame({ type: 'call.state', data: {} })?.type, 'frame/state');

  // 非 call 帧一律 null —— 通用广播会把**所有**帧都送过来（消息 / 通知 / 同步批），
  // 适配层必须自己筛掉，而不是指望传输层按前缀过滤。
  eq('15.8 message 帧 → null', actionForFrame({ type: 'message', data: {} }), null);
  eq('15.9 notice 帧 → null', actionForFrame({ type: 'notice', data: {} }), null);

  // 🔴 call.hangup 有常量声明但**全仓库没有生产者**（拒接/挂断一律是
  // call.state{state:'ended'}）。若适配层认了它，就有了第二个终态来源。
  // 🔴 闭集外有**四个**「有常量声明但没有生产者」的帧名。逐个断言，不要合成
  // 一条：合成之后「三个里坏了一个」只告诉你坏了一个，还得手工二分才知道是哪个。
  eq('15.10 call.hangup → null', actionForFrame({ type: 'call.hangup', data: {} }), null);
  eq('15.10b call.busy → null', actionForFrame({ type: 'call.busy', data: {} }), null);
  eq('15.10c call.reject → null', actionForFrame({ type: 'call.reject', data: {} }), null);
  eq('15.10d call.cancel → null', actionForFrame({ type: 'call.cancel', data: {} }), null);

  // 载荷原样透传：不许在适配层重建对象（那会悄悄丢掉没列出的字段）。
  const inviteData = { call_id: 'c1', seq: 1, media_type: 'audio', from: { id: 7, username: 'a', nickname: 'A' }, started_at: '', ring_timeout_ms: 45000 };
  const inviteAction = actionForFrame({ type: 'call.invite', data: inviteData });
  check('15.11 载荷是同一个对象（原样透传）', inviteAction?.type === 'frame/invite' && inviteAction.data === inviteData, '载荷被重建了');

  // 15.12 是**输入层**的断言，不是 15.4 / 15.5 的副本。
  //
  // `callFrameTypeOf` 是 `actionForFrame` 的输入：上面每一条都**经过**它，但没有
  // 一条**钉**它。这不是空覆盖 —— 它把 `call.offer` 误映射成 `'call.answer'`
  // 时 15.4 会红，两个都返回 null 时 15.4/15.5 也会红。差的是**定位**：报错只会
  // 说「结果不对」，不会说「输入错了」。
  //
  // ⚠️ 作用范围（别让它冒充第二个哨兵）：它只证明「两个都被认出来了」，
  // **不证明「它们被认成不同的东西」**。后者由 15.4 / 15.5 间接保证（两条期望
  // 的 kind 不同）。所以它属于「前置 + 定位」：前置不成立时，15.4/15.5 的
  // 失败信息就没有意义 —— 你会去对着映射表查半天，而问题在收窄函数里。
  check(
    '15.12 callFrameTypeOf 同时认得 offer 与 answer（前置，不证明方向）',
    callFrameTypeOf('call.offer') !== null && callFrameTypeOf('call.answer') !== null,
    `offer=${String(callFrameTypeOf('call.offer'))} answer=${String(callFrameTypeOf('call.answer'))}`,
  );
}

// ── 16. 状态机 → 副作用（callEffects.ts）────────────────────
//
// 这一节守的是「多一条 / 少一条**对外动作**」：状态迁移本身是对的、界面也是对的，
// 但发出去的信令多一条或少一条。端到端**看不见**它：
//   · 多一条 accept → 服务端把本端当成第二个接听者（双设备竞态那套 losers 帧打到自己）；
//   · 多一条 hangup → 中继/信令成本统计里多算一条（PRD Q8 的成本可见性整块失真）；
//   · 少一条 releaseMedia → 麦克风一直亮着，而界面上这通电话已经结束了。
//
// 能给编译器抓的错不写断言。这里全是编译器抓不到的（`effectsFor` 返回
// `CallEffect[]`，多一条少一条都是合法类型）。判「迁移是否发生」一律比相位
// （`before.phase !== after.phase`），不比 `action.type` —— 同一个 action
// 在不同 phase 下是空操作，靠 `action.type` 猜会把空操作也算成迁移。
//
// ⚠️ **不要**断言 signal 的 `seq` 是几：`effectsFor` 是纯函数，只给 0 占位，
// 真正的号由 `CallProvider` 用 `nextUpSeq()` 覆盖（见 callEffects.ts 文件头 ②）。
{
  const PREPARE: CallAction = {
    type: 'local/prepare', role: 'caller', callId: null, mediaType: 'audio', peerId: 2, peerName: 'bob',
  };
  const PREPARE_CALLEE: CallAction = {
    type: 'local/prepare', role: 'callee', callId: 'call_2', mediaType: 'video', peerId: 7, peerName: 'A',
  };
  const INVITE_CALLEE: CallAction = {
    type: 'frame/invite',
    data: {
      call_id: 'call_2',
      seq: 1,
      media_type: 'video',
      from: { id: 7, username: 'alice', nickname: 'A' },
      started_at: '2026-11-12T10:00:00Z',
      ring_timeout_ms: 45000,
    },
  };

  const idle: CallSnapshot = { ...IDLE };
  const preparing = reduce(idle, PREPARE);
  const calling = reduce(preparing, { type: 'local/prepared', callId: 'call_1' });
  const ringing = reduce({ ...IDLE }, INVITE_CALLEE);
  const connected = reduce(calling, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } });
  const active = reduce(connected, { type: 'local/media-connected' });

  /** 与 `CallProvider.apply()` 同构：先 reduce 拿 after，再把三元组交给 effectsFor。 */
  function fxOf(s: CallSnapshot, a: CallAction): CallEffect[] {
    return effectsFor(a, s, reduce(s, a));
  }
  const kindsOf = (fx: CallEffect[]): string => fx.map((e) => e.kind).join(',');
  const sigsOf = (fx: CallEffect[]): Extract<CallEffect, { kind: 'signal' }>[] =>
    fx.filter((e): e is Extract<CallEffect, { kind: 'signal' }> => e.kind === 'signal');
  const timersOf = (fx: CallEffect[]): Extract<CallEffect, { kind: 'armTimer' }>[] =>
    fx.filter((e): e is Extract<CallEffect, { kind: 'armTimer' }> => e.kind === 'armTimer');

  // ── 准备阶段（T0a / T0b / T0c）──
  eq(
    '16.1 local/prepare → acquireMedia 在 armTimer 之前',
    kindsOf(fxOf(idle, PREPARE)),
    'acquireMedia,armTimer',
  );

  const prepareTimer = timersOf(fxOf(idle, PREPARE))[0];
  check(
    '16.2 preparing 的表是 30s / prepare_timeout',
    prepareTimer?.ms === 30000 && prepareTimer.reason === 'prepare_timeout',
    prepareTimer
      ? `实际 ${String(prepareTimer.ms)}ms / ${String(prepareTimer.reason)}（必须与 callMachine.timersFor('preparing').preparingMs 同值）`
      : '没有 armTimer —— 准备阶段没有定时器就等于可以永远停在 preparing',
  );

  // 🔴 这一格**一个 signal 都不能有**：invite 走 `inviteFor` + CallProvider 的三行胶水，
  // 不是 effect（返回值里的 call_id 是下一个 action 的入参，做成 effect 就不纯了）。
  // 这一格里出现 signal = 主叫发第二次 invite。
  eq(
    '16.3 local/prepared 只 disarmTimer（不发 signal —— invite 不是 effect）',
    kindsOf(fxOf(preparing, { type: 'local/prepared', callId: 'call_1' })),
    'disarmTimer',
  );

  // ── 被叫接听（T10）──
  //
  // 期望里带上 `armTimer`：接听那一刻状态机就进了 `connected`，ICE 兜底的 15s
  // 从这一刻开始算（17.1/17.2 单独钉它的值与语义）。
  const acceptFx = fxOf(ringing, { type: 'local/accept' });
  eq('16.4 local/accept → signal 在前、acquireMedia 在后，末尾起 ICE 兜底', kindsOf(acceptFx), 'signal,acquireMedia,armTimer');
  const acceptSig = sigsOf(acceptFx)[0];
  check(
    '16.5 接听发的是 accept，且 call_id 是本通电话',
    acceptSig?.body.action === 'accept' && acceptSig.callId === 'call_2',
    `action=${String(acceptSig?.body.action)} callId=${String(acceptSig?.callId)}`,
  );

  // ── 被叫拒接（T11 / T14）──
  check(
    '16.6 local/reject{busy:true} → reason=busy',
    sigsOf(fxOf(ringing, { type: 'local/reject', busy: true }))[0]?.body.reason === 'busy',
    '主叫靠这两个字把「对方已拒绝」换成「对方正在通话中」',
  );
  check(
    '16.7 local/reject{busy:false} → reason 为空',
    sigsOf(fxOf(ringing, { type: 'local/reject', busy: false }))[0]?.body.reason === '',
    '非忙的拒接带上 busy，主叫会看到「对方正在通话中」——那是假话',
  );
  eq(
    '16.8 local/reject → signal + disarmTimer（被叫从没拿过媒体，不该有 releaseMedia）',
    kindsOf(fxOf(ringing, { type: 'local/reject', busy: false })),
    'signal,disarmTimer',
  );

  // ── 挂断（T16）──
  const hangupFx = fxOf(connected, { type: 'local/hangup' });
  eq('16.9 local/hangup → 发的是 hangup', String(sigsOf(hangupFx)[0]?.body.action), 'hangup');
  check(
    '16.10 挂断必须释放媒体',
    hangupFx.some((e) => e.kind === 'releaseMedia'),
    `实际 ${kindsOf(hangupFx)} —— 不释放就是麦克风一直亮着，而界面上这通电话已经结束了`,
  );

  // ── 🔴 本节要害：服务端推来的终态**不许**再发一次 hangup ──
  //
  // 服务端刚告诉我们结束了，它当然知道。多发的这条 hangup 只做一件事：
  // 让「每个上行动作都被计入」的中继/信令成本统计多算一条（PRD Q8）。
  eq(
    '16.11 frame/state 到终态：只有 releaseMedia + disarmTimer，没有 signal',
    kindsOf(
      fxOf(calling, {
        type: 'frame/state',
        data: { call_id: 'call_1', seq: 3, state: 'ended', result: 'missed', reason: 'no_answer' },
      }),
    ),
    'releaseMedia,disarmTimer',
  );

  // ── 只推水位的帧 / 只改字段的动作：一律空 ──
  //
  // ⚠️ 说谎的实事先说清楚：16.13 / 16.14 是**契约断言**，不是「能单独红」的哨兵。
  // 变异实测：只把 `effectsFor` 的 ① 短路删掉，它们**仍然是绿的** —— 因为 ⑧「其余」
  // 也返回空数组，落到底部同样什么都不做。要红必须 ① 与 ⑧ **同时**改坏
  // （变异 M20：短路失效 + 其余格返回 releaseMedia → 16.12/13/14/15 一起红）。
  // 留着它们是因为 PRD 明写「摄像头失败不产生迁移」「静音不许动媒体」，
  // 且它们会在下一个人把逻辑改写成「按 action.type 分派」时立刻变成真哨兵。
  eq(
    '16.12 frame/state 只推水位（ringing）→ 空数组',
    kindsOf(fxOf(calling, { type: 'frame/state', data: { call_id: 'call_1', seq: 3, state: 'ringing' } })),
    '',
  );
  eq(
    '16.13 local/toggle-mute → 空数组（不许因为「状态变了」就顺手 releaseMedia）',
    kindsOf(fxOf(connected, { type: 'local/toggle-mute', muted: true })),
    '',
  );
  eq(
    '16.14 local/camera-unavailable → 空数组（T2b：逐字段不变，只有标记变化）',
    kindsOf(fxOf(connected, { type: 'local/camera-unavailable' })),
    '',
  );
  // ⚠️ 这一条的**期望值改过**（原来是「整个 kind 序列为空」）。原因：迁移到
  // `connected` 现在会起 ICE 兜底的 15s 表（17.1），于是「空数组」不再是它的
  // 正确期望。收窄成「没有信令」才是这一条**本来要守的东西** ——
  // 它对端接听时本端绝不能回一条 accept（那是替对方裁决），也不能顺手 hangup。
  // 定时器不是对外动作，把它算进「什么都不发」里只会让这条断言看起来更强。
  eq(
    '16.15 对端接听（frame/accept）→ 本端一条信令都不发',
    sigsOf(fxOf(calling, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } })).length,
    0,
  );

  // ── 收尾 ──
  eq(
    '16.16 preparing 阶段取消：一个信令都没发过，也就没有 cancel 可发',
    kindsOf(fxOf(preparing, { type: 'local/cancel' })),
    'releaseMedia,disarmTimer',
  );
  // 16.16b 不是 16.16 的副本：16.16 的快照 `callId` 是 null，所以它顺带钉住的是
  // `signalFx` 的**空 id 短路**（去掉那道短路就会发出一条 `callId: ''` 的上行，
  // 打到一个不存在的路由上）。而这一条用的是**已经有 call_id** 的 preparing 快照
  // （被叫侧接听前先拿媒体的形态），所以它约束的是「这个分支本身不发信令」——
  // 给 `preparing → 终态` 补一条 cancel，只有这一条会红。
  eq(
    '16.16b preparing → 终态：哪怕已经有 call_id 也不发任何信令',
    kindsOf(fxOf(reduce(idle, PREPARE_CALLEE), { type: 'local/prepare-failed', reason: 'perm_denied_mic', note: '麦克风权限被拒绝' })),
    'releaseMedia,disarmTimer',
  );
  eq(
    '16.17 通话中 clear（卸载 / 离开页面）→ releaseMedia + disarmTimer',
    kindsOf(fxOf(active, { type: 'clear' })),
    'releaseMedia,disarmTimer',
  );
  // 四个终态各走一遍：这一条同时也是 `callEffects.isTerminalPhase` 与
  // `callMachine.isTerminal` 的**逐值一致性哨兵**（那边是本文件不能 import 的
  // 同义副本，漏一个终态就会有一格落到「其余 → 空数组」）。
  const terminalPhases: CallSnapshot['phase'][] = ['ended', 'missed', 'rejected', 'failed'];
  const notClosed = terminalPhases.filter(
    (p) => kindsOf(fxOf({ ...connected, phase: p }, { type: 'local/close-after-terminal' })) !== 'releaseMedia,disarmTimer',
  );
  eq('16.18 四个终态都能被 close-after-terminal 收尾', notClosed.join(','), '');

  // ── inviteFor：主叫侧「该发 invite 了」的纯判据 ──
  eq('16.19 inviteFor(idle) → null', inviteFor(idle), null);

  const spec = inviteFor(preparing);
  check(
    '16.20 inviteFor(preparing + caller) → {peerId, mediaType}',
    spec?.peerId === 2 && spec.mediaType === 'audio',
    spec ? `实际 ${String(spec.peerId)}/${String(spec.mediaType)}` : '返回了 null —— 主叫永远发不出 invite',
  );
  eq('16.21 inviteFor(preparing + callee) → null（被叫不主动 invite）', inviteFor(reduce(idle, PREPARE_CALLEE)), null);
  // 🔴 防重复 invite：`calling` 已经发过一次了。
  eq('16.22 inviteFor(calling) → null（防重复 invite）', inviteFor(calling), null);

  // ── 纯度的形状：seq 只能是 0 占位 ──
  eq(
    '16.23 signal 的 seq 恒为 0 占位（执行层才 nextUpSeq）',
    Number(sigsOf(acceptFx)[0]?.body.seq),
    0,
  );
}

// ── 17. 接上媒体之后的副作用：ICE 兜底 / 看门狗 / 中继事实 / 被叫 answer 时机 ──
//
// 这一节守的东西全部是「**界面上看不出来**」的：
//   · ICE 兜底的 15s 没人起 → 卡在「已接通」永远不动，谁也不知道该挂；
//   · 挂断不带中继事实 → 恒 0，与「真的没走中继」在聚合里同形（Q8 静默失效）；
//   · 挂断的 signal 排到 releaseMedia 后面 → PC 先关、`getStats()` 拒绝，
//     于是 relay_used 永远 false（**看起来**只是网络没走中继）；
//   · 被叫的 answer 只写了「等 offer」或只写了「立刻 answer」中的一半 →
//     一半的来电接不通，且只在某一种时序下复现。
//
// ⚠️ 与第 16 节同规矩：不断言 signal 的 `seq` 是几（它恒为 0 占位）。
{
  const PREPARE_CALLER: CallAction = {
    type: 'local/prepare', role: 'caller', callId: null, mediaType: 'video', peerId: 2, peerName: 'bob',
  };
  const idle: CallSnapshot = { ...IDLE };
  const preparing = reduce(idle, PREPARE_CALLER);
  const calling = reduce(preparing, { type: 'local/prepared', callId: 'call_1' });
  const connected = reduce(calling, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } });
  const active = reduce(connected, { type: 'local/media-connected' });

  function fxOf(s: CallSnapshot, a: CallAction): CallEffect[] {
    return effectsFor(a, s, reduce(s, a));
  }
  const kindsOf = (fx: CallEffect[]): string => fx.map((e) => e.kind).join(',');
  const sigsOf = (fx: CallEffect[]): Extract<CallEffect, { kind: 'signal' }>[] =>
    fx.filter((e): e is Extract<CallEffect, { kind: 'signal' }> => e.kind === 'signal');
  const timersOf = (fx: CallEffect[]): Extract<CallEffect, { kind: 'armTimer' }>[] =>
    fx.filter((e): e is Extract<CallEffect, { kind: 'armTimer' }> => e.kind === 'armTimer');

  // ── ICE 兜底：从「connected」开始算 15s ──
  //
  // 两条进入 connected 的路各钉一条：主叫（`frame/accept`）与被叫（`local/accept`）。
  // 只写一条的话，另一条走的是 `effectsFor` ⑤ 那个分支，改坏了不会红。
  const callerIce = timersOf(fxOf(calling, { type: 'frame/accept', data: { call_id: 'call_1', seq: 2 } }))[0];
  check(
    '17.1 主叫 calling → connected 起 armTimer(15000, ice_timeout)',
    callerIce?.ms === 15000 && callerIce.reason === 'ice_timeout',
    callerIce ? `实际 ${String(callerIce.ms)}ms / ${String(callerIce.reason)}` : '没有 armTimer —— 卡在「已接通」永远不会收敛',
  );

  const calleeRinging = reduce(
    { ...IDLE },
    {
      type: 'frame/invite',
      data: {
        call_id: 'call_2',
        seq: 1,
        media_type: 'audio',
        from: { id: 7, username: 'alice', nickname: 'A' },
        started_at: '',
        ring_timeout_ms: 45000,
      },
    },
  );
  const calleeAcceptFx = fxOf(calleeRinging, { type: 'local/accept' });
  const calleeIce = timersOf(calleeAcceptFx)[0];
  check(
    '17.1b 被叫 ringing → connected 也起同一个 ICE 兜底（两条路都要有）',
    calleeIce?.ms === 15000 && calleeIce.reason === 'ice_timeout',
    calleeIce ? `实际 ${String(calleeIce.ms)}ms / ${String(calleeIce.reason)}` : '被叫接听后没有任何兜底 —— 只会在主叫侧失败',
  );

  // ── 媒体看门狗：从「active」开始算 15s ──
  const dog = timersOf(fxOf(connected, { type: 'local/media-connected' }))[0];
  check(
    '17.2 connected → active 起 armTimer(15000, media_watchdog)',
    dog?.ms === 15000 && dog.reason === 'media_watchdog',
    dog ? `实际 ${String(dog.ms)}ms / ${String(dog.reason)}` : '没有看门狗 —— 「接通了却没人听得见」永远不会被说出来',
  );

  // ── 与 `callMachine.timersFor()` 的逐值一致性（两处常量，必须同值）──
  //
  // `callEffects.ts` 零运行时 import（见它的文件头），所以这两组数字在仓库里
  // 存在两份。改一处忘另一处不会报错，只会让某一种时序下的兜底早/晚几秒。
  eq('17.3 ICE 兜底的 15s 与 timersFor(connected).iceMs 同值', 15000, timersFor('connected')?.iceMs);
  eq('17.4 看门狗的 15s 与 timersFor(active).mediaWatchdogMs 同值', 15000, timersFor('active')?.mediaWatchdogMs);

  // ── 🔴 挂断必须带中继事实（Q8）──
  //
  // 守的是「不报就是恒 0」那个陷阱：这三个字段**没键**时，服务端收到的是
  // 「没报」；而管理侧聚合把「没报」与「真的没走中继」算成同一个 0。
  // 于是成本可见性静默失效，界面上显示 0，数据上看不出来。
  //
  // `effectsFor` 只能给占位值（真实值要 `peer.getStats()`，那是异步的、
  // 在 `CallProvider` 里覆盖）。所以这里断言的是**键存在**，不是值对不对。
  const hangupFx = fxOf(connected, { type: 'local/hangup' });
  const hangupBody = sigsOf(hangupFx)[0]?.body;
  check(
    '17.5 hangup 的 body 里 relay_used 必须**有键**（哪怕是 false）',
    !!hangupBody && 'relay_used' in hangupBody,
    `实际 body 的键：${hangupBody ? Object.keys(hangupBody).join(',') : '（没有 signal）'} —— 缺键 = 服务端恒 0 = 成本统计静默失真`,
  );
  check(
    '17.6 hangup 的 body 里两个字节数字段也必须**有键**',
    !!hangupBody && 'relay_bytes_in' in hangupBody && 'relay_bytes_out' in hangupBody,
    `实际 body 的键：${hangupBody ? Object.keys(hangupBody).join(',') : '（没有 signal）'}`,
  );
  // 与 17.5/17.6 不是同一条：那两个字段由执行层覆盖，`media_state` 是
  // `effectsFor` 从快照里直接读的（它没有别的数据源，写错就永远错）。
  const mutedHangup = sigsOf(fxOf({ ...connected, muted: true, camOff: true }, { type: 'local/hangup' }))[0]?.body;
  check(
    '17.7 hangup 的 media_state 必须是这一格的快照（静音/关摄像头是真的要报上去）',
    mutedHangup?.media_state?.muted === true && mutedHangup.media_state.cam_off === true,
    mutedHangup?.media_state
      ? `实际 muted=${String(mutedHangup.media_state.muted)} cam_off=${String(mutedHangup.media_state.cam_off)}`
      : '没有 media_state —— 挂断记录里看不出这通电话是静音打的',
  );
  // 🔴 顺序断言：signal 必须在 releaseMedia **之前**。
  // 反过来（先关 PC 再 `getStats()`）会让 `getStats()` 拒绝，
  // 于是 17.5/17.6 那三个字段虽然**有键**、值却永远是最小值 —— 键存在这条挡不住。
  eq(
    '17.8 挂断的 signal 必须排在 releaseMedia 之前（否则 getStats 已经关了）',
    kindsOf(hangupFx),
    'signal,releaseMedia,disarmTimer',
  );

  // ── T15：ICE 超时要上报 ice_failed ──
  //
  // `ice_failed` 是八个上行动作里最后一个没有生产者的。缺了它，服务端只能把
  // 「连接没打通」记成「有人挂断」—— 会话记录里一条能看出是网络问题，另一条看不出。
  const iceFailFx = fxOf(connected, { type: 'timer/ice-timeout' });
  eq(
    '17.9 timer/ice-timeout 到点必须上报 ice_failed',
    String(sigsOf(iceFailFx)[0]?.body.action),
    'ice_failed',
  );
  eq(
    '17.10 timer/ice-timeout 也要释放媒体（麦克风不能因为没连上就长亮）',
    kindsOf(iceFailFx),
    'signal,releaseMedia,disarmTimer',
  );

  // ── 🐕 看门狗**不是**挂断器 ──
  //
  // 17.2 只说「15s 到了有个表」；这两条守的是「那个表不许改状态」：
  // 到 active 的迁移只产出定时器（没有 signal / releaseMedia），而 ICE 超时
  // 在 active 里是**空操作**（`reduce` 只在 connected 里认它）。
  // 两条一起保证「对方在安静的房间」不会被判成「通话失败」。
  eq(
    '17.11 迁移到 active 只产出定时器（看门狗不许发信令），也不许释放媒体',
    kindsOf(fxOf(connected, { type: 'local/media-connected' })),
    'armTimer',
  );
  eq(
    '17.12 通话中（active）收到 ICE 超时 → 空操作（不许掐断已经在通话中的电话）',
    kindsOf(fxOf(active, { type: 'timer/ice-timeout' })),
    '',
  );

  // ── 🔴 被叫接听之后：立刻 answer 还是先等 offer ──
  //
  // 这两条路少写一条就是「一半的来电接不通」，而它**只在时序不同时复现**：
  // 用户秒接（offer 还没到）与信令快（offer 早到）走的是两个不同的分支。
  // 所以判断本身被抽成纯函数 `calleePlan`，六个输入组合逐个断言 ——
  // 合成一条的话，四种错法里只有一种能被告知。
  eq('17.13 calleePlan(idle, 无 offer) → 什么都不做', calleePlan('idle', false), 'not_accepted');
  eq('17.14 calleePlan(idle, 有 offer) → 什么都不做（还没接听就不许 answer）', calleePlan('idle', true), 'not_accepted');
  eq('17.15 calleePlan(ringing, 无 offer) → 什么都不做', calleePlan('ringing', false), 'not_accepted');
  // 🔴 这一格是整节最容易写错的一条：**offer 到了但用户还没点接听**。
  // 若把它判成 answer_now，就会在对方还在振铃时替用户接听 —— 双设备竞态那套
  // losers 帧会打到自己，而界面上「铃声停了」，看起来像对方挂断。
  eq('17.16 calleePlan(ringing, 有 offer) → 仍然不许 answer（用户还没点接听）', calleePlan('ringing', true), 'not_accepted');
  eq('17.17 calleePlan(connected, 无 offer) → 先等 offer', calleePlan('connected', false), 'wait_offer');
  eq('17.18 calleePlan(connected, 有 offer) → 立刻 answer', calleePlan('connected', true), 'answer_now');
}

// ── 结果 ────────────────────────────────────────────────────
if (failures.length > 0) {
  console.error(`av-callMachine 自测失败 ${failures.length} 条 / 共 ${passed + failures.length} 条：`);
  for (const f of failures) console.error('  · ' + f);
  process.exit(1);
}
console.log(`av-callMachine 自测通过：${passed} 条断言`);
