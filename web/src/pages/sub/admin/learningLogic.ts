// 知识与记忆前端的**纯判据与展示映射**（零依赖、零副作用、不 import react）。
//
// 为什么单独一个文件 —— 与 personaLogic.ts 同款理由：
// botApi.ts 会 import '../../../api'（fetch / localStorage 封装），那条链在
// Node 里跑不起来（ESM 要求带扩展名）。本仓没有 React 组件测试框架，界面行为
// 只能靠人点 —— 但「没预览不许导入」「记忆没归属用户不许导入」是这套界面的
// **纪律**，不是装饰：切块结果不对时只能一条条删，跳过预览的代价由运营方承担。
// 纪律不能只靠人点页面来验证，所以判据全部挪到这里，由
// scripts/learning-logic.selftest.ts 用 `node --experimental-strip-types` 直接断言。
//
// 组件（BotLearningCard.tsx）只负责渲染与状态：凡是「要不要拦 / 显示什么字 /
// 算第几条」的判断都调这里的函数，不在 JSX 里写内联 if。
//
// 🔴 所有常量与文案都从后端源码抄的，不是从字段名猜的：
//   · MaxBodyChars = 4000 —— server/internal/bot/learn/types.go 的
//     `const MaxBodyChars = 4000`（与迁移 0041 的 body_chars CHECK 一致）；
//   · 切块是**三级**规则 —— server/internal/bot/learn/split.go 文件头：
//     ① 有 `## ` / `# ` 行首标题 → 按标题切，标题文本成为该条 title；
//     ② 无标题但有空行分段 → 按段切，title 留空；
//     ③ 单块仍超 4000 字 → 按 rune 硬切（不切坏 UTF-8）。
//     所以界面不能只说「按 ## 小标题切」—— 没有标题的文档也会被按段切开。
//   · import 响应里的 `too_long` 是 **int**（SplitWithStats 的第二个返回值：
//     「有几块长到必须硬切」），不是 bool。写成 bool 就永远只能得到「有没有」，
//     拿不到「几块」，而管理员正需要知道要去改几处。

/** 单条正文字数上限（与后端 learn.MaxBodyChars 逐字一致）。 */
export const MAX_BODY_CHARS = 4000;

/** 切块规则的一句话说明（界面复用，避免文案与上面的注释分叉）。 */
export const SPLIT_RULE_HINT =
  `按 “## ” / “# ” 小标题切块；没有标题就按空行分段；单块超过 ${MAX_BODY_CHARS} 字会被硬切。`;

/**
 * 来源的中文名。
 *
 * 🔴 `extract` 的语义在 v0.52.0 之后是**单一**的：「机器代为抽取」——
 * 对话抽取管线（server/internal/bot/extract_run.go）从对话里沉淀出来的条目。
 * 管理端的批量导入**不再**写 extract：`bot_learning.go` 的 import 分支改成
 * 走 `learningSource()` 解析请求体的可选 `source`，缺省 `admin`
 * （与单条创建同一个解析器）。
 *
 * 所以现在可以放心把 extract 标成「它自己学的」—— 这正是运营方需要区分的：
 * 哪些是我喂的，哪些是机器人自己拣的。值来自 learn/types.go 的 Source 常量。
 *
 * `admin` 用「后台录入」而不是「后台导入」：它同时覆盖**单条录入**
 * （POST /learning）与**切块导入**（POST /learning/import），叫「导入」会把
 * 手工录入的那条说错。
 *
 * 未知值原样返回：服务端将来加新枚举时，界面该显示那个值，而不是抛错或空白。
 */
export function sourceLabel(source: string): string {
  if (source === 'admin') return '后台录入';
  if (source === 'cli') return '命令行';
  if (source === 'extract') return '它自己学的';
  if (source === 'chat') return '对话沉淀';
  return source;
}

/**
 * 是否是「机器代为写入」的条目（不是人喂的）—— 界面据此给醒目标签。
 *
 * 只有 extract 为真，且这个判断现在**真的成立**：管理端导入落 admin，
 * extract 只剩对话抽取管线。仍要保留一个独立函数而不是内联比较，
 * 是因为服务端若将来再拆出新的机器来源（如 chat），改这一处即可。
 */
export function isSelfLearned(source: string): boolean {
  return source === 'extract';
}

/**
 * 来源标签的附加 class：extract 用 warn 色（视觉上明显不同）。
 * 复用现有的 .bot-persona-tag--warn，不新增颜色变量。
 */
export function sourceTagClass(source: string): string {
  return isSelfLearned(source) ? 'bot-persona-tag--warn' : '';
}

/** kind 的中文名（后端 learn.Kind 四个取值；未知原样返回）。 */
export function kindLabel(kind: string): string {
  if (kind === 'knowledge') return '知识';
  if (kind === 'fact') return '事实';
  if (kind === 'episode') return '经历';
  if (kind === 'relation') return '关系';
  return kind;
}

/** 一条记忆的类别选项（知识 tab 恒为 knowledge，不摆选项）。 */
export interface LearningKindOption {
  value: string;
  label: string;
}

export const MEMORY_KIND_OPTIONS: LearningKindOption[] = [
  { value: 'fact', label: '事实' },
  { value: 'episode', label: '经历' },
  { value: 'relation', label: '关系' },
];

/** 预览闸门的输入：刻意用结构类型，不 import botApi（那会拖进 fetch 依赖链）。 */
export interface LearningPreviewGate {
  /** 'bot' | 'user'；其它值（状态异常）也会被拦下。 */
  scope: string;
  /** 记忆的归属用户名；知识 tab 传空串。 */
  ownerUsername: string;
  /** 待导入的文档原文。 */
  text: string;
}

/** 导入闸门的输入 = 预览闸门 + 「本次输入是否已成功预览过」+ 预览出来的块数。 */
export interface LearningImportGate extends LearningPreviewGate {
  /** 是否已经有**本次输入**的成功预览。 */
  previewed: boolean;
  /** 预览回来要导入的块数（dry_run 响应里的 chunks）。 */
  chunks: number;
}

export interface GateResult {
  ok: boolean;
  /** 不通过时**必定**给出可直接展示的中文原因（不是「非法操作」这种废话）。 */
  reason?: string;
}

/**
 * 列表能不能拉：记忆 tab 必须有归属用户 —— 否则服务端必然回 400
 * owner_required，发这一次请求只是把「注定失败」变成「失败」。
 *
 * 这道闸也供「刷新 / 加载记忆 / 导入区」复用，所以单独一个函数：
 * 三处如果各写一遍 `scope === 'user' && !owner`，早晚会有一处漏掉。
 */
export function canLoadList(input: { scope: string; ownerUsername: string }): GateResult {
  if (input.scope !== 'bot' && input.scope !== 'user') {
    return { ok: false, reason: '条目范围异常（只能是知识或记忆），刷新页面再试' };
  }
  if (input.scope === 'user' && input.ownerUsername.trim() === '') {
    return { ok: false, reason: '记忆必须绑定归属用户：先填「归属用户」用户名' };
  }
  return { ok: true };
}

/**
 * 能不能点「预览切块」。
 *
 * 两种拦法，对应两类不同的代价：
 *   · 记忆 tab 没填归属用户 → 见 canLoadList；
 *   · 正文为空 → 发出去也是白做一次请求，还多一条看不懂的错误。
 */
export function canPreview(input: LearningPreviewGate): GateResult {
  const gate = canLoadList(input);
  if (!gate.ok) return gate;
  if (input.text.trim() === '') {
    return { ok: false, reason: '正文为空：先把文档贴进文本框，或选一个 .md / .txt 文件' };
  }
  return { ok: true };
}

/**
 * 能不能点「确认导入」—— 这是本文件存在的核心理由。
 *
 * 「必须先预览」不是洁癖：import 是按切块规则把一份文档切成 N 条独立条目，
 * 切错了**没有批量撤销**，只能一条条删（删除是软删归档，界面再也取不到正文）。
 * 所以宁可多点一次按钮，也不让运营方在没看过切块结果的情况下把一份 20 KB
 * 的文档倒进库里。
 *
 * 三条闸，缺一不可：
 *   1. 输入本身合格（canPreview：有正文、记忆有归属用户、scope 合法）；
 *   2. 本次输入已成功预览过（previewed）—— 组件里任何改动文本 / 归属 / 类别 /
 *      tab 的动作都会把预览作废，否则「改了正文但还用旧预览导入」会绕过这道闸；
 *   3. 预览切出来的块数 > 0（chunks）—— 全空白文档切片是 0 块
 *      （split.go 的 `strings.TrimSpace(...) == ""` 直接返回 nil），
 *      点下去等于白打一次请求、回来一句「新增 0 条」。
 */
export function canImport(input: LearningImportGate): GateResult {
  const gate = canPreview(input);
  if (!gate.ok) return gate;
  if (!input.previewed) {
    return { ok: false, reason: '必须先预览切块再导入：切块不对时只能一条条删' };
  }
  if (input.chunks <= 0) {
    return {
      ok: false,
      reason: '切不出任何分块（文档是空的或只有空白字符），导入只会白跑一次请求',
    };
  }
  return { ok: true };
}

/**
 * 预览结果的文案。
 *
 * `tooLong` 是**被硬切过的块数**（后端 SplitWithStats 的第二个返回值），所以
 * 文案要能报数字 —— 管理员据此知道要回头改几处，而不是只知道「有块太大」。
 * 不编造块数：只有 tooLong 一个数，没有「哪几块」的信息（预览里没有正文）。
 */
export function splitPreviewSummary(r: { chunks: number; tooLong: number }): string {
  if (r.chunks <= 0) {
    return '切不出任何分块：文档是空的，或者只有空白字符';
  }
  if (r.tooLong <= 0) {
    return `切成 ${r.chunks} 块，没有超过 ${MAX_BODY_CHARS} 字的块`;
  }
  return `切成 ${r.chunks} 块，其中 ${r.tooLong} 块超过 ${MAX_BODY_CHARS} 字被硬切`
    + '（硬切会产生半句话，检索与回答质量都会下降，建议把这几节拆细后重新导入）';
}

/**
 * 分页文案：「第 51–100 条 / 共 237 条」。
 *
 * 三种边界都要算对（都有断言）：0 条、恰好一整页、最后一页不满。
 * offset 越过末尾（删除后 total 变小、offset 还没跟着动的那一瞬间）时不再
 * 编出一个空区间，直接回「共 M 条」。
 */
export function pageLabel(total: number, offset: number, limit: number): string {
  if (total <= 0) return '共 0 条';
  if (!(limit > 0)) return `共 ${total} 条`;
  if (offset >= total) return `共 ${total} 条`;
  const start = Math.max(1, offset + 1);
  const end = Math.min(offset + limit, total);
  return `第 ${start}–${end} 条 / 共 ${total} 条`;
}

/**
 * 硬切警告文案；没有硬切时返回**空串**（界面据空串决定不渲染那个红框）。
 *
 * 报数字是刻意的：管理员要知道回头去改几处，而不是只知道「有块太大」。
 */
export function hardSplitWarning(r: { tooLong: number }): string {
  if (r.tooLong <= 0) return '';
  return `有 ${r.tooLong} 块超过 ${MAX_BODY_CHARS} 字被硬切：硬切会产生半句话，`
    + '检索与回答质量都会下降 —— 先自行把这几节拆细，否则线上召回拿到的内容是残缺的。';
}

/** 导入结果的提示（文案 + 是否需要醒目）。 */
export interface ImportOutcome {
  text: string;
  warn: boolean;
}

/**
 * 「确认导入」之后的提示。
 *
 * too_long 是**块数**，所以能报「其中 2 块」；warn=true 时组件把这条反馈染成
 * 错误色 —— 硬切不报错但会伤检索质量，静默通过是不负责任的。
 */
export function importOutcomeSummary(r: {
  added: number;
  duplicates: number;
  tooLong: number;
}): ImportOutcome {
  const base = `导入完成：新增 ${r.added} 条，重复跳过 ${r.duplicates} 条`;
  const warning = hardSplitWarning(r);
  if (warning === '') return { text: base, warn: false };
  return { text: `${base}；${warning}`, warn: true };
}

/** 统计格里的数字；未加载 / 加载失败一律「—」（不挡住下面的功能）。 */
export interface LearningStatsLike {
  bot_items: number;
  user_items: number;
  users: number;
  last_24h: number;
}

export function statValue(stats: LearningStatsLike | null, key: keyof LearningStatsLike): string {
  if (stats == null) return '—';
  return String(stats[key]);
}

/** 近 24h 那格带正号，暗示「新增」。 */
export function deltaValue(stats: LearningStatsLike | null): string {
  if (stats == null) return '—';
  return `+${stats.last_24h}`;
}

/** 长正文截断（召回命中只显示片段）。 */
export function clipText(text: string, max: number): string {
  if (max <= 0) return '';
  return text.length > max ? `${text.slice(0, max)}…` : text;
}

/**
 * 错误码 → 可直接展示的中文。
 *
 * 码的取值逐字对齐 server/internal/httpapi/bot_learning.go 的常量
 * （learning_invalid / owner_required / owner_not_found / not_found /
 * internal / db_unavailable），另加 api.ts 的两条（forbidden /
 * node_unreachable）。分类的意义是让管理员知道**下一步改什么**，
 * 而不是只看到一句「失败」。
 *
 * 刻意只接 (code, message) 两个字符串：ApiError 在 '../../../api' 里，
 * 引进来会让本文件在 Node 下跑不起来，自测就没了。
 */
export function learningErrorText(code: string, message: string): string {
  if (code === 'owner_required') {
    return '记忆必须绑定归属用户：先填「归属用户」用户名';
  }
  if (code === 'owner_not_found') {
    return '归属用户不存在或不可用（已注销 / 停用的账号不能写记忆）';
  }
  if (code === 'learning_invalid') return `提交内容不符合要求：${message}`;
  if (code === 'not_found') return '条目或机器人不存在（条目可能已被删除）';
  if (code === 'db_unavailable') return '学习条目未启用或数据库不可用（服务端未装配学习存储）';
  if (code === 'forbidden') return '当前账号没有权限操作该机器人';
  if (code === 'node_unreachable') return '无法连接服务器';
  if (code === 'internal') return '服务端错误（已记录服务端日志）';
  return message !== '' ? message : `请求失败（${code}）`;
}
