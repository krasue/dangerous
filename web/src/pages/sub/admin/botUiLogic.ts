// 机器人编辑页的**零依赖**纯判据。抽出来只为一件事：让
// `web/scripts/bot-ui-logic.selftest.ts` 能脱离浏览器跑断言。
//
// 本仓没有 React 组件测试框架（见 scripts/persona-logic.selftest.ts 的说明），
// 而下面这两项一旦写错，用户会直接踩到：
//   1. 哪张模型卡默认展开 —— 写错了备用槽全展开，手机上要滚 3 屏多；
//   2. 收起态的摘要行 —— 写错了收起后看不出这个槽填的是什么模型。
//
// 加好友结局的判据在 ../friendApplyLogic.ts（同一个 selftest 一起断言）。
//
// 🔴 这里不许 import 任何东西：selftest 用 `node --experimental-strip-types`
// 直接跑 .ts，任何链到 React / fetch / localStorage 的 import 都会让 Node 崩。

/** 三张模型卡的槽位编号（主 / 备 1 / 备 2）。 */
export const BOT_SLOTS: readonly number[] = [1, 2, 3];

/** 摘要行需要的最小字段集（比 SlotInput 窄，方便 selftest 造夹具）。 */
export interface SlotSummarySource {
  base_url: string;
  model: string;
}

/**
 * 默认展开表：编辑页只展开主模型那张，新建页三张全展开。
 *
 * 新建页为什么必须全展开：此时一列槽位都还没配，收起状态下用户
 * 只看得到「未配置」三个字，根本不知道该往里填什么。
 */
export function defaultSlotOpenMap(
  slots: readonly number[],
  primarySlot: number,
  isNew: boolean,
): Record<number, boolean> {
  const map: Record<number, boolean> = {};
  for (const slot of slots) {
    map[slot] = isNew || slot === primarySlot;
  }
  return map;
}

/**
 * 去掉 URL 的协议前缀（`https://api.x.com/v1` → `api.x.com/v1`）。
 * 摘要行只有一行宽度，协议头信息量最低，先砍它。
 */
export function stripScheme(url: string): string {
  const raw = (url ?? '').trim();
  const lower = raw.toLowerCase();
  if (lower.indexOf('http://') === 0) return raw.slice('http://'.length);
  if (lower.indexOf('https://') === 0) return raw.slice('https://'.length);
  return raw;
}

/**
 * 收起态的一行摘要：`模型名 · 主机`。
 *
 * 两边都空的槽位返回「未配置」（而不是一个只有分隔符的怪字符串）；
 * 只填了一边的槽位如实说缺哪边，管理员一眼能看出还没填完。
 */
export function slotSummaryLine(value: SlotSummarySource | null | undefined): string {
  const model = (value?.model ?? '').trim();
  const host = stripScheme(value?.base_url ?? '');
  if (!model && !host) return '未配置';
  if (!model) return `未填模型名 · ${host}`;
  if (!host) return `${model} · 未填 Base URL`;
  return `${model} · ${host}`;
}
