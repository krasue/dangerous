/**
 * 通话下行帧的**语法**：7 种帧的闭集 + 把 `type: string` 收窄成闭集成员的函数。
 *
 * 为什么单独一个文件（而不是留在 `signal.ts` 里）：
 *
 * `signal.ts` 是**上行 / REST 客户端**（顶部 `import { api }`），而「哪些帧算
 * call 帧」是**语法**，跟 REST 客户端没有关系。混在一起的实际后果是：任何想
 * 用 `callFrameTypeOf` 的地方（包括纯逻辑自测）都要顺带把整个 REST 客户端
 * 拉进依赖图 —— 于是这块逻辑永远只能靠端到端验证。
 *
 * 这个文件**零运行时依赖**（只有类型），所以它能被 `av-callMachine.selftest.ts`
 * 直接 stage 进临时目录跑。判据是「依赖当模块放，别当环境要」。
 */

/**
 * 只有 7 种帧**真的会被发出来**（ARCH §5.2「生产者」表）。
 *
 * 🔴 `call.busy` / `call.reject` / `call.cancel` / `call.hangup` 有常量声明但
 * **全仓库没有生产者**：拒接 / 取消 / 挂断 / 忙 一律表现为
 * `call.state{state:'ended', result:...}`。所以刻意**不**把它们放进这个联合类型
 * —— 放进来了就一定有人写 handler，而那个 handler 永远不会被调用，
 * 真正决定终态的 `call.state` 反倒被当成「其中一条路径」。
 */
export type CallFrameType =
  | 'call.invite'
  | 'call.ringing'
  | 'call.accept'
  | 'call.offer'
  | 'call.answer'
  | 'call.ice'
  | 'call.state';

/** 把 WS 外层帧的 `type` 收窄成我们认的那 7 个（其余一律 null）。 */
export function callFrameTypeOf(type: string): CallFrameType | null {
  switch (type) {
    case 'call.invite':
    case 'call.ringing':
    case 'call.accept':
    case 'call.offer':
    case 'call.answer':
    case 'call.ice':
    case 'call.state':
      return type;
    default:
      return null;
  }
}
