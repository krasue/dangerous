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

/**
 * 后端对头像接口的稳定错误码 → 一句「用户能照做」的中文。
 *
 * 为什么要自己映射而不直接显示 message：这几个码的 message 是给开发者看的
 * 短句（「图片服务未启用」），管理员看不出该干什么（换图？换节点？找运维？）。
 * 认不出来的码一律原样退回后端 message —— 宁可显示得糙，也不能把信息吞掉。
 */
const AVATAR_ERROR_TEXT: Record<string, string> = {
  not_found: '该机器人已不存在，请返回列表刷新后重试',
  forbidden: '当前账号没有管理员权限，无法修改机器人头像',
  unsupported_image_format: '这张图的格式不支持，请换 JPG / PNG / GIF / WebP',
  invalid_image: '图片已损坏或不是图片，请重新选一张',
  payload_too_large: '图片太大了（上限 10MB），请换一张小一点的',
  internal: '服务器内部错误：该节点的图片服务可能没启用，请稍后重试或联系管理员',
  // upload.ts 的本地归一化失败（CompressError.code），文案已足够清楚，这里只兜空值。
  empty_file: '没有选中任何图片（或文件是不是 0 字节），请重新选择',
};

/**
 * 头像上传 / 移除的错误文案。
 *
 * 入参刻意收 `unknown`：调用点同时会收到 ApiError（HTTP 错误码）与
 * CompressError（本地解码 / 压缩失败），两者都有 code + message，
 * 但类型不同，统一在这里做一次鸭子类型取值，免得每个 catch 里各写一遍。
 */
export function avatarErrorText(err: unknown): string {
  let code = '';
  let message = '';
  if (typeof err === 'string') {
    message = err;
  } else if (err != null && typeof err === 'object') {
    const looked = err as { code?: unknown; message?: unknown };
    if (typeof looked.code === 'string') code = looked.code;
    if (typeof looked.message === 'string') message = looked.message;
  }
  const known = AVATAR_ERROR_TEXT[code];
  if (known) return known;
  if (message.trim() !== '') return message.trim();
  return '头像操作失败，请重试';
}

/** 性别分段选项。v 是提交值（空串 = 未设置），l 是展示名。 */
export interface GenderOption {
  v: string;
  l: string;
}

/**
 * 性别选项。
 *
 * 编辑页（isNew === false）**不给**「未设置」这一项，理由是同一条 PATCH 语义：
 * 后端 `BotPatch.Gender` 是 `*int16`，JSON `null` 解出来是 nil，与「请求里没有
 * 这个字段」无法区分，而更新语句只在非 nil 时才写那一列 —— 也就是说
 * 「把性别改回未设置」在 PATCH 上**永远做不到**。留一个按钮就是让管理员点一个
 * 承诺不了的操作（和头像「PATCH 清不掉、只能走 DELETE」是同一个坑的两面）。
 * 本版不提供清空接口，所以也不给清空按钮。
 */
export function genderOptions(isNew: boolean): GenderOption[] {
  const all: GenderOption[] = [
    { v: '', l: '未设置' },
    { v: '0', l: '未知' },
    { v: '1', l: '男' },
    { v: '2', l: '女' },
  ];
  if (isNew) return all;
  return all.filter((o) => o.v !== '');
}

/**
 * 分段选择器里的字符串 → 提交给后端的 `number | null`。
 *
 * 之所以不直接写 `gender === '' ? null : Number(gender)`：`Number('abc')` 是 NaN，
 * 而 `JSON.stringify({gender: NaN})` 会序列化成 `null` —— 于是「非法值」会静默
 * 变成「不修改」，与性别这一栏的 bug 症状一模一样。这里显式把非法值也归到 null。
 * （正常情况下 UI 只可能给出 ''/0/1/2，这条是防将来有人接了个自由输入框。）
 */
export function genderPatchValue(raw: string): number | null {
  const text = (raw ?? '').trim();
  if (text === '') return null;
  const n = Number(text);
  return Number.isFinite(n) ? n : null;
}

/** 性别一栏下面的小字。文案随「新建 / 编辑 / 当前是否未设置」变化。 */
export function genderHint(isNew: boolean, current: string): string {
  if (isNew) return '可先选「未设置」；保存后无法再改回未设置。';
  if ((current ?? '').trim() === '') return '性别仅展示；当前未设置，选定后无法再改回未设置。';
  return '性别仅展示；设置后无法再改回未设置。';
}
