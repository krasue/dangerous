/**
 * WS 外层帧 → 状态机动作。**只有一个职责**：把 `call.*` 帧翻译成 `CallAction`。
 *
 * 为什么要单独一个文件，而不是写在 `CallProvider.tsx` 里：
 *
 * 1. 它是**纯函数**（不读 DOM、不读时间、不发请求），所以能在 `test:av` 里
 *    直接断言 —— 而 Provider 里有 React 与订阅生命周期，测不动；
 * 2. 这张映射表的错法是「看起来对」：**`call.ringing` 与 `call.accept` 的载荷
 *    类型完全相同**（都是 `CallControlData`），两个目标 action 的 type 也都是
 *    合法字面量 —— **互换它们：零类型错误、零 lint、零 tsc**。
 *    现象不是「报错」，是「两端对同一件事有不同理解」：被叫收到 `call.accept`
 *    就以为自己已经接了（来电界面直接跳通话中），主叫收到 `call.ringing`
 *    就以为还在响铃（永远不停）。**能被编译器抓到的错不用专门断言它；
 *    抓不到的错，只有专门为它写的断言能抓。**
 *
 * 3. `call.offer` / `call.answer` 的历史要交代清楚，因为**现在与过去相反**：
 *
 *    它们曾经合并成一格（`case 'call.offer': case 'call.answer':`）。那时
 *    「接反」在结构上**不可观测** —— 对调两个标签字节码都一样（QA 实测：全绿）。
 *    现在拆开、各自带上 `kind`，方向是**构造出来的**，不是从 role 推断的。
 *
 *    所以：**现在「kind 分别是 offer / answer」那两条断言是它们唯一的真哨兵**
 *    （互换 kind 或删掉 kind，只红对应的那一条）。别照着「历史版本不值得断言」
 *    的印象跳过它们 —— 那正是拆开之后唯一能抓住方向写错的东西。
 *
 *    为什么 `kind` 加在 action 上、不加在 `CallSDPData` 上：`CallSDPData` 是
 *    wire 形状的镜像，服务端**从不发** `kind`；加进去就等于让 DTO 描述一个
 *    服务端不存在的东西。`CallAction` 是客户端内部类型，加字段不改变 wire。
 *
 * 参数用结构类型 `{ type: string; data: unknown }` 而不是 `ws.WsFrame`：
 * `av/` 这一层不依赖传输层的类型，`WsFrame` 天然满足这个形状。
 *
 * 🔴 关于 `switch` 里**该不该写 `default`** —— 判据不是风格，是「你这个
 * switch 的默认行为是『什么都不做』还是『出错了』」。同一个项目里两处相反：
 *
 *   - `realtime.tsx` 的 `onFrame`：**必须有 `default: break;`**。它是**副作用**
 *     分发器，未知帧什么都不做就是正确行为；有了 default，将来新增帧类型不会
 *     让它掉进别的分支。
 *   - 本文件：**不许有 `default`**。它是**返回值**映射，未知帧意味着映射表跟
 *     不上闭集 —— 必须让编译器报错（往 `CallFrameType` 加成员却不加 case 时，
 *     函数末尾可达、隐式返回 undefined、TS2366 编译失败），而不是静默返回 null。
 *
 *     ⚠️ 这条保证**只在 `tsc` 路径上成立**。`test:av` 是
 *     `node --experimental-strip-types`，它只剥类型标注、**不做类型检查** ——
 *     所以「编译不过」在自测里表现为「运行到 undefined」，而断言只会告诉你
 *     「期望 null，实际 undefined」。看到那种信息时的正确读法是：这道变异
 *     同时被类型系统和断言抓住，**断言那道不是你证明的**。
 *     判据：变异红了之后还要问「这个变异能编译过吗？」
 *       - 编译**过** + 断言红 → 断言有牙
 *       - 编译**不过** + 断言红 → 你证明的是类型系统，不是断言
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
  switch (kind) {
    case 'call.invite':
      return { type: 'frame/invite', data: frame.data as CallInviteData };
    // 🔴 这两格长得一样，但**不能合并**：它们的 action type 不同，互换是一个
    // 编译器抓不到的错误（见文件头）。两格分开写，才能让其中一格单独变红。
    case 'call.ringing':
      return { type: 'frame/ringing', data: frame.data as CallControlData };
    case 'call.accept':
      return { type: 'frame/accept', data: frame.data as CallControlData };
    // 方向（offer / answer）必须**带在 action 上**，不能靠下游从 role 推断。
    //
    // 曾经这里是两个标签合并进同一格、`kind` 直接丢掉，理由是「谁该 setRemote
    // 的知识不该散到两处」。那个理由只对了一半：合并确实让 `frame/sdp` 只有
    // 一个 action（知识不散），但**它也把方向信息丢了** —— `CallSDPData` 里
    // 没有 kind（服务端也不发），于是下游 `webrtc.ts` 只能靠「我是主叫还是
    // 被叫」猜这份 SDP 是 offer 还是 answer。
    //
    // 那个猜测在「1v1、无重协商」下成立，但它是一个**赌注**：多设备接听
    // （双设备竞态）与重协商都会让方向不再由 role 唯一确定，猜错的代价是
    // SDP 方向反了 —— 现象是接不通或串音。这和「凡是依赖 home_node 做路由
    // 的判断，异地登录后必然失效」是同一个家族：**用别处的状态推断一件本来
    // 就知道的事**。
    //
    // 所以：`frame/sdp` 仍然只有一个 action（知识不散），但 `kind` 作为动作
    // 的兄弟字段一起带下去（信息不丢）。载荷本身**原样透传**，不重建对象。
    case 'call.offer':
      return { type: 'frame/sdp', kind: 'offer', data: frame.data as CallSDPData };
    case 'call.answer':
      return { type: 'frame/sdp', kind: 'answer', data: frame.data as CallSDPData };
    case 'call.ice':
      return { type: 'frame/ice', data: frame.data as CallICEData };
    case 'call.state':
      return { type: 'frame/state', data: frame.data as CallStateData };
  }
}
