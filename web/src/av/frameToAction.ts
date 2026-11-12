/**
 * WS 外层帧 → 状态机动作。**只有一个职责**：把 `call.*` 帧翻译成 `CallAction`。
 *
 * 为什么要单独一个文件，而不是写在 `CallProvider.tsx` 里：
 *
 * 1. 它是**纯函数**（不读 DOM、不读时间、不发请求），所以能在 `test:av` 里
 *    直接断言 —— 而 Provider 里有 React 与订阅生命周期，测不动；
 * 2. 这张映射表最容易犯的错是「看起来对」：`call.offer` 与 `call.answer` 都
 *    落到 `frame/sdp`，接反了不会有任何类型错误，现象是「接通了但对方听不到」。
 *    这种错误只有对照表被断言时才会被发现。
 *
 * 参数用结构类型 `{ type: string; data: unknown }` 而不是 `ws.WsFrame`：
 * `av/` 这一层不依赖传输层的类型，`WsFrame` 天然满足这个形状。
 */
import type { CallAction } from './callMachine';
import { callFrameTypeOf } from './callFrames';
import type {
  CallControlData,
  CallICEData,
  CallInviteData,
  CallSDPData,
  CallStateData,
} from './signal';

/** 认得出就返回动作，认不出返回 null（**不是**「返回一个空动作」）。 */
export function actionForFrame(frame: { type: string; data: unknown }): CallAction | null {
  const kind = callFrameTypeOf(frame.type);
  if (!kind) return null;

  // 这里的 `as` 是唯一的类型断言点：`frame.data` 是 `unknown`（传输层不解析
  // 载荷，这是对的 —— 否则 ws.ts 就要懂 AV 的每一种帧）。收窄的责任在
  // `callFrameTypeOf` 已经确认过帧类型之后，于是断言的范围只有「载荷形状」。
  // 🔴 故意**不写** `default: return null`：闭集穷尽性检查比运行期兜底更早
  // 发现问题 —— 往 `CallFrameType` 加一个成员却忘了加 case，`tsc` 会直接报
  // 「函数缺少返回语句」，而 `default` 会让它安静地返回 null。
  switch (kind) {
    case 'call.invite':
      return { type: 'frame/invite', data: frame.data as CallInviteData };
    case 'call.ringing':
      return { type: 'frame/ringing', data: frame.data as CallControlData };
    case 'call.accept':
      return { type: 'frame/accept', data: frame.data as CallControlData };
    // 🔴 offer 与 answer 都是 SDP，都进 frame/sdp。reducer 按「我是主叫还是被叫」
    // 决定这份 SDP 是「必须回的」还是「用来 setRemote 的」—— 不看是哪一个帧名。
    // 反过来写（在适配层就分叉成两个动作）会让「谁该 setRemote」的知识散到两处。
    case 'call.offer':
    case 'call.answer':
      return { type: 'frame/sdp', data: frame.data as CallSDPData };
    case 'call.ice':
      return { type: 'frame/ice', data: frame.data as CallICEData };
    case 'call.state':
      return { type: 'frame/state', data: frame.data as CallStateData };
  }
}
