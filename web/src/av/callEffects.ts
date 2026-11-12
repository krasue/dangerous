/**
 * 状态机 → 副作用 的**翻译层**（ARCH-AV §2.9 / PRD §7.2）。
 *
 * `callMachine.reduce()` 只回答一件事：「收到这个事件之后状态变成什么」。
 * 它**不说**「因此需要对外做哪些动作」。这两件事合在一起写会有两个后果：
 *   1. reducer 不再是纯函数（要发 REST、起定时器、申请媒体），于是每一条迁移都
 *      只能靠端到端验证 —— 而端到端验证不出「多余的一次 hangup」这种问题；
 *   2. 副作用跑进组件里（`useEffect` 里看 phase 变化再决定干什么），就测不动了：
 *      要断言「frame/state 到终态时不该再发 hangup」，得挂一个 React 树 + mock fetch。
 *
 * 所以这里是一个**纯函数**：`(action, before, after) → CallEffect[]`。
 * 由 `CallProvider` 执行。判据是「依赖当参数放，别当环境要」——
 * 同一份输入永远得到同一份输出，这批断言才能在 `test:av` 里直接跑。
 *
 * 🔴 **本文件零运行时 import**（只允许 `import type`）。这不是洁癖：
 * `signal.ts` 顶部 `import { api }`，一旦这里运行时 import 它，
 * `av-callmachine.selftest.ts` 想跑这批断言就得把整个 REST 客户端拉进依赖图。
 * 代价是 `isTerminal` 在这里有一份**同义副本**（`isTerminalPhase`）——
 * 自测里有一条断言逐 phase 比对两者，漂了就红。
 *
 * ── 两个刻意的约定，都不是随手写的 ───────────────────────────
 *
 * ① **invite 不是一个 effect kind。**
 *
 *    `POST /api/v1/calls` 的返回值 `call_id` 是**下一个 action（`local/prepared`）
 *    的入参**。如果把它做成 `{ kind: 'invite' }`，执行层就必须拿 effect 的结果
 *    反向喂回状态机 —— 纯函数立刻不纯（effect 里带上了「下一步要 dispatch 什么」），
 *    而且 `effectsFor` 的返回类型会变成「副作用 + 状态迁移」的混合体。
 *
 *    所以拆成两半：
 *      · `inviteFor(snapshot)` 一个**纯判据**（「此刻该不该发 invite、发给谁」）；
 *      · `CallProvider` 里三行胶水（媒体到手 → `inviteFor` → `inviteCall()` →
 *        `dispatch(local/prepared)`）。
 *
 *    `preparing → calling` 这一格的 effect 因此**只有 `disarmTimer`，一个 signal 都没有**。
 *    这一条被自测钉住了：谁往那一格里加 `signal`，就是给主叫发第二次 invite。
 *
 * ② **`seq` 只给 `0` 占位。**
 *
 *    上行 seq 由 `signal.nextUpSeq(callId)` 单点递增。那是**模块级可写状态**，
 *    `effectsFor` 调它就是副作用，而且会让「同一份输入同一份输出」不成立
 *    （同一个 action 连算两次会得到 1 和 2）。所以这里一律写 `seq: 0`，
 *    执行层在 `sendSignal` 之前用 `nextUpSeq()` 覆盖。
 *    ⚠️ 判断这层有没有写错时，**不要**断言 seq 是几 —— 它恒为 0。
 *
 * ── 判迁移的方式：比相位，不比 `action.type` ───────────────────
 *
 * `reduce()` 里同一个 action 在不同 phase 下可能是空操作（`local/cancel` 只在
 * preparing/calling 生效，`local/accept` 只在 ringing 生效）。靠 `action.type`
 * 推断「发生了迁移」会把空操作也算成迁移，于是「点了取消但其实什么都没变」
 * 也会发一次 cancel 信令。所以先把 `before.phase !== after.phase` 作为门槛，
 * `action.type` 只用来**选动作动词**（cancel / reject / hangup / accept），
 * 不用来猜有没有迁移。
 */
import type { CallAction, CallSnapshot, ClientPhase, MediaType } from './callMachine';
import type { SignalRequest } from './signal';

/**
 * 定时器语义。四个 reason 是**闭集**，与 PRD §7.2 的四个计时器一一对应。
 *
 * 三个有生产者，一个有意识没有：
 *   · `prepare_timeout`  ← `preparing` 的 30s（本文件 ②）；
 *   · `ice_timeout`      ← 迁移到 `connected` 的 15s（本文件 ⑤ / ⑧）；
 *   · `media_watchdog`   ← 迁移到 `active` 的 15s（本文件 ⑧）；
 *   · `ring_timeout`     **没有**生产者，而且永远不该有：振铃 45s 归服务端
 *     （它到点自己推 `call.state{missed}`），客户端再判一次会让两端各发一次终态。
 */
export type TimerReason = 'prepare_timeout' | 'ring_timeout' | 'ice_timeout' | 'media_watchdog';

export type CallEffect =
  | {
      kind: 'signal';
      callId: string;
      /**
       * `seq` 由执行层用 `nextUpSeq()` 覆盖，effectsFor 只给 0 占位。
       * 断言这一层时不要看 seq。
       */
      body: SignalRequest;
    }
  | { kind: 'armTimer'; ms: number; reason: TimerReason }
  | { kind: 'disarmTimer' }
  | { kind: 'acquireMedia'; mediaType: MediaType }
  | { kind: 'releaseMedia' };

/**
 * `preparing` 的 30s。**必须**与 `callMachine.timersFor('preparing').preparingMs` 同值。
 *
 * 为什么不 import 过来：本文件零运行时 import（见文件头）。所以这个值在两处存在，
 * 自测里有一条断言只钉「armTimer 的 ms 是 30000」—— 改一处忘另一处会立刻红。
 */
const PREPARE_TIMEOUT_MS = 30_000;

/**
 * ICE 兜底：`connected` 之后 15s 还没到 `active` → `failed / ice_failed`。
 * **必须**与 `callMachine.timersFor('connected').iceMs` 同值，理由同上
 * （本文件不能运行时 import 它）。自测 17.x 有一条断言专门比对两者。
 */
export const ICE_TIMEOUT_MS = 15_000;

/**
 * 媒体看门狗：`active` 之后 15s 检查一次「接通了却没人听得见」。
 * **必须**与 `callMachine.timersFor('active').mediaWatchdogMs` 同值。
 *
 * 🔴 它不是「15s 没声音就挂断」的定时器，是**观测点**：到点只提示，不迁移状态。
 * 把它写成挂断，就会把「对方在安静的房间」判成「通话失败」。
 */
export const MEDIA_WATCHDOG_MS = 15_000;

/**
 * `callMachine.isTerminal` 的同义副本（本文件不能运行时 import 它）。
 *
 * 用 switch 而不是数组闭集：往 `ClientPhase` 加一个终态时，数组写法会静默漏掉，
 * switch 至少和 `isTerminal` 长得一样，diff 时看得见。
 * 自测里有一条断言在 10 个 phase 上逐一比对两份实现。
 */
function isTerminalPhase(phase: ClientPhase): boolean {
  switch (phase) {
    case 'ended':
    case 'missed':
    case 'rejected':
    case 'failed':
      return true;
    default:
      return false;
  }
}

/**
 * 造一条 `signal` effect。
 *
 * `callId` 为空时返回**空数组**而不是发一条 `callId: ''` ——
 * 上行路由是 `/api/v1/calls/{id}/signal`，空 id 会变成一次 404 请求，
 * 而它的唯一作用是把「本端状态没收敛」伪装成「服务端出了问题」。
 */
function signalFx(callId: string | null, body: Omit<SignalRequest, 'seq'>): CallEffect[] {
  if (!callId) return [];
  return [{ kind: 'signal', callId, body: { ...body, seq: 0 } }];
}

/**
 * 主叫侧「该发 invite 了」的判据。**返回 null = 此刻不该发。**
 *
 * 为什么不是 effect：见文件头 ①。
 *
 * 四个条件一个都不能少：
 *   · `preparing` —— 只有这一个相位允许发 invite。`calling` 已经发过了（防重复），
 *     `idle` / 终态 / `ringing` 发了就是幽灵呼叫；
 *   · `role === 'caller'` —— 被叫永远不主动 invite（它的 `preparing` 只可能是
 *     「接听时正在拿媒体」）；
 *   · `peerId != null` —— 没有对端 id 的 invite 服务端会直接 400；
 *   · `mediaType != null` —— 音频 / 视频是 invite 的必填字段，猜一个默认值等于
 *     「用户点了视频，对方收到的是语音」。
 */
export function inviteFor(after: CallSnapshot): { peerId: number; mediaType: MediaType } | null {
  if (after.phase !== 'preparing') return null;
  if (after.role !== 'caller') return null;
  if (after.peerId == null) return null;
  if (after.mediaType == null) return null;
  return { peerId: after.peerId, mediaType: after.mediaType };
}

/**
 * 被叫接听之后的下一步：**立刻 answer，还是先等 offer**。
 *
 * ── 为什么它是一个被单独抽出来、单独断言的纯函数 ──────────────
 *
 * offer 与被叫的「点接听」是两条独立的时间线，谁先到都有可能：
 *
 *   ① offer 早到（主叫建连接很快，或信令快、用户手慢）
 *      → 接听那一刻 `pendingOfferRef` 里已经有 SDP，必须**立刻** `acceptOffer`
 *        + 回 `answer`；
 *   ② offer 晚到（常见：用户秒接，主叫还在 `createOffer`）
 *      → 接听时手上什么都没有，只能等 `onRemoteSdp` 那半条路把它送进来。
 *
 * 两个方向少写一个，现象是「**一半的来电接不通**」—— 而且它是**时序相关**的：
 * 你手测接得通的顺序，换台机器、换个网络就换成了另一条路径。这种 bug 靠手测
 * 永远只能证明「这一台这一次通了」，所以判断本身必须是纯的、可断言的。
 *
 * ── 三个取值，不是两个 ───────────────────────────────────────
 *
 * 说明里给的形状是 `'wait_offer' | 'answer_now'`。这里多一个 `'not_accepted'`，
 * 理由是：`idle` / `ringing` 与「已接听但还在等 offer」在语义上是**两件不同的事**
 * （前者的正确动作是「什么都别做」，后者是「offer 一到就 answer」）。合并成一个
 * 值之后，`calleePlan` 就没法把「用户还没接听」这个前置条件表达出来，调用方
 * 还得在函数外面再判一次 `phase` —— 那道外置判断不在断言范围内。
 *
 * `active` **不**算已接听：被叫的媒体与 answer 一定发生在到 `active` 之前，
 * 到了 `active` 还来问这个问题说明状态已经跑歪了，此时不动比乱答一次安全。
 */
export type CalleePlan = 'not_accepted' | 'wait_offer' | 'answer_now';

export function calleePlan(phase: ClientPhase, hasPendingOffer: boolean): CalleePlan {
  if (phase !== 'connected') return 'not_accepted';
  return hasPendingOffer ? 'answer_now' : 'wait_offer';
}

/**
 * 一次状态迁移 → 需要对外做的动作。**纯函数**：不改任何模块状态、不读时间、不读 DOM。
 *
 * 对照表（`before` = reduce 前，`after` = reduce 后）：
 *
 * | 迁移                                   | effects |
 * |----------------------------------------|---------|
 * | `→ preparing`（`local/prepare` 生效）    | acquireMedia, armTimer(30s, prepare_timeout) |
 * | `preparing → calling`（`local/prepared`） | disarmTimer（**无 signal**，invite 走 inviteFor） |
 * | `preparing → 终态`                       | releaseMedia, disarmTimer |
 * | `calling → ended`（`local/cancel`）       | signal(cancel), releaseMedia, disarmTimer |
 * | `ringing → connected`（`local/accept`）   | signal(accept), acquireMedia, armTimer(15s, ice_timeout) |
 * | `calling → connected`（`frame/accept` 等） | armTimer(15s, ice_timeout) |
 * | `connected → active`（`local/media-connected`） | armTimer(15s, media_watchdog) |
 * | `ringing → 终态`（`local/reject`）        | signal(reject{reason}), disarmTimer |
 * | `connected/active → 终态`（`local/hangup`）| signal(hangup + 中继事实 + media_state), releaseMedia, disarmTimer |
 * | `connected → 终态`（`timer/ice-timeout`）  | signal(ice_failed), releaseMedia, disarmTimer |
 * | **任何** `frame/*` 导致的迁移到终态        | releaseMedia, disarmTimer（**无 signal**） |
 * | `终态 → idle`（clear / close-after-terminal） | releaseMedia, disarmTimer |
 * | 其余（含 `frame/*` 只推水位、`local/toggle-*`） | 空 |
 */
export function effectsFor(action: CallAction, before: CallSnapshot, after: CallSnapshot): CallEffect[] {
  // ① 没有相位迁移 = 没有对外动作。
  //
  //    `local/toggle-mute` / `local/toggle-cam` / `local/camera-unavailable` /
  //    `frame/ringing` / `frame/state{ringing}` / `frame/sdp` / `frame/ice`
  //    全部落在这一条 —— 它们只改字段或下行水位。
  //
  //    🔴 这一条必须**最先**判。放进后面的任何一格，一次「静音」都会顺手
  //    走一趟 releaseMedia，把正在通的话掐了（`reduce` 对 toggle 是返回新对象，
  //    所以「对象变了」不能当成迁移判据，只能比 phase）。
  //
  //    ⚠️ 诚实的现状：今天删掉这一行，**所有输出都不变** —— ⑧「其余」也是空数组，
  //    落到底部同样什么都不做（变异实测：删掉本行，第 16 节 24 条全绿）。它的价值
  //    是**把「没有迁移」和「有迁移但不需要动作」分开**：一旦 ⑧ 有了第一条内容
  //    （接媒体之后迟早会有），这道短路就是唯一挡住「静音顺手关麦」的东西。
  //    自测 16.13 / 16.14 钉的是结果，而它们只有在 ① 与 ⑧ **同时**改坏时才红。
  if (before.phase === after.phase) return [];

  // 迁移成立之后，媒体类型与 call_id 取「新快照优先、旧快照兜底」：
  // 终态迁移里 `reduce` 会 `{...state}` 保留这两个字段，理论上有值；
  // 但 `IDLE` 的两个字段是 null，兜底是为了不把 null 塞进 effect。
  const mediaType: MediaType = after.mediaType ?? before.mediaType ?? 'audio';
  const callId = after.callId ?? before.callId;

  // ② idle → preparing（PRD T0a：点按钮，界面立刻可见）。
  //
  //    两条 effect 的**顺序有意义**：先拿媒体，再起 30s 表。
  //    反过来的话「30s 超时」会从还没开始拿设备就开始算，慢设备会被自己的定时器抢先。
  if (after.phase === 'preparing') {
    return [
      { kind: 'acquireMedia', mediaType },
      { kind: 'armTimer', ms: PREPARE_TIMEOUT_MS, reason: 'prepare_timeout' },
    ];
  }

  // ③ preparing → calling（PRD T0b：媒体到手，invite 已返回 call_id）。
  //    **只有 disarmTimer，没有 signal** —— 见文件头 ① 与 ②。
  if (before.phase === 'preparing' && after.phase === 'calling') {
    return [{ kind: 'disarmTimer' }];
  }

  // ④ preparing → 终态：prepare-failed / prepare-timeout / 用户在准备阶段按了取消。
  //    这一格里**一个信令都还没发出去**（callId 通常还是 null），
  //    所以既没有 cancel 可发，也没有媒体要 release 之外的事。
  if (before.phase === 'preparing' && isTerminalPhase(after.phase)) {
    return [{ kind: 'releaseMedia' }, { kind: 'disarmTimer' }];
  }

  // ⑤ ringing → connected。
  //
  //    只有 `local/accept`（本端按了接听）才「回 accept + 拿媒体」。
  //    服务端推来的 `call.state{connected}`（别的设备接了 / 主叫侧收到 accept）
  //    **什么都不能发**：再发一次 accept 是重复裁决，服务端会把本端当成
  //    第二个接听者，双设备竞态那套 losers 帧就会打到自己身上。
  //
  //    ICE 兜底（15s）在两条路上都要起：从这一刻起本端在状态机上就是「已接通」，
  //    而「已接通但候选永远没配对成功」正是它要抓的东西 —— 与谁把状态推到
  //    connected 无关。顺序放在 `acquireMedia` **之后**只是为了读起来对得上
  //    时序（`runEffects` 是同步遍历，`acquireMedia` 本身是异步的，真正防
  //    「授权弹窗开着就把表跑完」的是 `CallProvider` 里 `mediaInFlight` 那一段）。
  if (before.phase === 'ringing' && after.phase === 'connected') {
    const iceTimer: CallEffect = { kind: 'armTimer', ms: ICE_TIMEOUT_MS, reason: 'ice_timeout' };
    if (action.type !== 'local/accept') return [iceTimer];
    return [...signalFx(callId, { action: 'accept' }), { kind: 'acquireMedia', mediaType }, iceTimer];
  }

  // ⑥ 任何非 idle → idle（`clear` / `local/close-after-terminal`）。
  //
  //    判据写「到 idle」而不是「从终态到 idle」：`clear` 也是**通话中**会被派发的
  //    （CallProvider 卸载时、StrictMode 双挂载、将来「换账号」），而从通话中直接
  //    reset 到 idle 一样要把媒体和定时器收掉。写成 `isTerminal(before.phase)` 的话，
  //    那条路径会落到 ⑧「其余」→ 空数组 —— 麦克风一直亮着，而状态机上这通电话
  //    早就不存在了。收尾**必须幂等**：多 release 一次是空操作，少一次是资源泄漏。
  if (after.phase === 'idle') {
    return [{ kind: 'releaseMedia' }, { kind: 'disarmTimer' }];
  }

  // ⑦ 非终态 → 终态。**只有本地动作才对外发信令。**
  if (isTerminalPhase(after.phase)) {
    switch (action.type) {
      case 'local/cancel':
        // PRD T6：主叫在振铃期放弃。媒体是自己拿的，取消时一并放掉。
        return [...signalFx(callId, { action: 'cancel' }), { kind: 'releaseMedia' }, { kind: 'disarmTimer' }];

      case 'local/reject':
        // PRD T11 拒接 / T14 本设备忙。
        // `busy: true` 必须带 `reason: 'busy'` 上去 —— 主叫侧靠它把文案
        // 从「对方已拒绝」换成「对方正在通话中」；这两个字读起来差不多，
        // 对用户是「再等一会儿」和「别再打了」的区别。
        return [
          ...signalFx(callId, { action: 'reject', reason: action.busy ? 'busy' : '' }),
          { kind: 'disarmTimer' },
        ];

      case 'local/hangup':
        // PRD T16：任一方挂断。
        //
        // 🔴 中继事实（`relay_used` / `relay_bytes_*`）与 `media_state` 必须在
        //    body 里**有键**，哪怕值是零。理由不是「多带点信息更好」：
        //    这几个字段**不报就是恒 0**，而恒 0 在管理侧的聚合里与「真的没走中继」
        //    完全同形 —— 界面显示 0 而不是「无数据」，Q8 的成本可见性会**静默**失效，
        //    而且从数据上看不出来。
        //
        //    这里的 `false / 0 / 0` 是**占位值**：真实值由执行层用
        //    `peer.stats()` 覆盖（`CallProvider` 的 `factsOf`）。占位而不是省略，
        //    是为了让「忘了覆盖」表现为「值是零」而不是「键不存在」—— 后者连
        //    `JSON.stringify` 都会把键吃掉，服务端连「有人在挂断」都看不出来。
        //    `active_ms` 同理，它在执行层用接通时刻算（状态机不读时间）。
        //
        // 🔴 顺序也有依赖：signal 在 releaseMedia **之前**。执行层要在 PC
        //    关闭之前取 `getStats()`，而关 PC 是 releaseMedia 那一格的活。
        //    自测 17.12 钉的就是这个顺序。
        return [
          ...signalFx(callId, {
            action: 'hangup',
            relay_used: false,
            relay_bytes_in: 0,
            relay_bytes_out: 0,
            media_state: { muted: after.muted, cam_off: after.camOff },
          }),
          { kind: 'releaseMedia' },
          { kind: 'disarmTimer' },
        ];

      case 'timer/ice-timeout':
        // T15：`connected` 15s 还没到 `active`。
        //
        // 🔴 `ice_failed` 是 `signal.ts` 里八个上行动作中**唯一没有生产者**的那个
        //    （`callEffects.ts` 旧注释里点名过这件事）。它就是这里的生产者：
        //    服务端要知道这通电话是「连接没打通」而不是「有人挂断」—— 两者的
        //    结果词不同（`failed/ice_failed` vs `ended/ended`），会话记录里
        //    一条能看出是网络问题，另一条看不出。
        //
        //    媒体照样释放：麦克风不能因为「没连上」而一直亮着。
        return [
          ...signalFx(callId, { action: 'ice_failed' }),
          { kind: 'releaseMedia' },
          { kind: 'disarmTimer' },
        ];

      default:
        // 🔴 走到这里的是 `frame/state{ended}`（本笔还没有第二个生产者）：
        //    **不带 signal**。服务端刚刚告诉我们这通电话结束了，它当然知道 ——
        //    再发一次 hangup 是纯多余的请求，而服务端要把每个上行动作算进
        //    信令/中继成本统计里，多余的那条会让「成本可见性」整块失真
        //    （PRD Q8）。自测里钉住这一格的就是为了防「顺手补一个 hangup 更保险」。
        //
        //    ⚠️ 接 ICE 兜底时注意：`timer/ice-timeout` 也会落到这一格，
        //    而它**应该**发 `ice_failed`（signal.ts 里那个上行动作至今没有生产者）。
        //    到那时在这里加 `case 'timer/ice-timeout'`，别在别处另开一条上行路径。
        return [{ kind: 'releaseMedia' }, { kind: 'disarmTimer' }];
    }
  }

  // ⑧ 进入 `connected` / `active` 的其余路径：
  //      · `frame/accept` 的 calling → connected（对端接了，本端只需要等 SDP/ICE）；
  //      · `frame/state{connected}` 的 calling/ringing → connected；
  //      · `local/media-connected` 的 connected → active（ICE 通了，计时开始）。
  //    媒体本来就已经在手上，所以没有 acquire / release，**只有定时器**。
  if (after.phase === 'connected') {
    return [{ kind: 'armTimer', ms: ICE_TIMEOUT_MS, reason: 'ice_timeout' }];
  }
  if (after.phase === 'active') {
    return [{ kind: 'armTimer', ms: MEDIA_WATCHDOG_MS, reason: 'media_watchdog' }];
  }

  // ⑨ 其余迁移都没有对外动作。
  return [];
}
