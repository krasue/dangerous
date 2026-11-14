// 加好友接口结局的归类（**零依赖**纯函数）。
//
// 为什么需要它：POST /friend-requests 现在有两种结局 ——
//   - pending ：普通用户，落一条待审申请，等对方同意；
//   - accepted：对端是机器人（自动通过），或对方此前已向我发过申请（互相申请即互为好友）。
// 前端原来不管返回什么都 `nav.pop()`，用户点完「发送申请」页面直接弹走，
// 既看不到「已加上」也看不到「等对方同意」—— 于是就有了「加完好友不知道有没有
// 通过」这个反馈。
//
// 单独一个文件而不是塞进 UserProfilePage.tsx：页面组件链着 React / fetch，
// 而 scripts/bot-ui-logic.selftest.ts 要在 Node 里直接跑断言。

/** 加好友的结局：已互为好友 / 已发送待对方同意。 */
export type FriendApplyOutcome = 'accepted' | 'pending';

/** POST /friend-requests 的响应体里前端用到的字段（其余字段忽略）。 */
export interface FriendApplyResponse {
  request_id?: number;
  status?: string;
}

/**
 * 归类响应体。
 *
 * 只有后端**明确**回 `status:"accepted"` 才算已经加上好友；其余（缺字段、
 * 老后端不回 status、`pending`）一律按「已发送、等对方同意」处理 ——
 * 误判成 accepted 会谎报好友关系，比多重发一次申请严重得多。
 *
 * TODO(status 扩集)：`friend_requests.status` 的 CHECK 是**五值**
 * （0004_im.sql:113）—— pending / accepted / rejected / cancelled / expired。
 * 现在 `POST /friend-requests` 只会回 accepted 与 pending 两个（后端已核），
 * 所以这里的退化是安全的。但一旦这个接口开始回 `rejected` / `cancelled` /
 * `expired`，按 pending 处理就变成**主动错误**：用户会以为「等对方同意」，
 * 实际是被拒了 / 申请已过期。
 * 后端承诺：若 POST 的返回集合从 2 值扩到 3 值，会先通知前端再改。
 * 真扩集时**第一件事**是把这里的返回值改成三态联合，别只加 if。
 */
export function friendApplyOutcome(
  res: FriendApplyResponse | null | undefined,
): FriendApplyOutcome {
  return res != null && res.status === 'accepted' ? 'accepted' : 'pending';
}
