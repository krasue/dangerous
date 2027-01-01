#!/usr/bin/env node
/**
 * dangerous.mjs —— 「危险」(Dangerous) IM 的 AI 操作接口
 *
 * 设计约束：
 *  - 服务端零改动：只调用 v0.14.1 起就存在的 /api/v1/* 与 /api/v1/ws。
 *  - 零第三方依赖：Node 22 全局 fetch + 全局 WebSocket + node: 标准库。
 *  - 凭据安全：密码永不落盘（只从 stdin 或环境变量读），token 存 600 权限文件，
 *    绝不打印 token / 密码，日志只写状态不写消息正文。
 *  - 所有命令输出 JSON，便于 AI 解析；失败输出 {ok:false,error:{...}} 并退出 1。
 *
 * 状态目录 ~/.config/dangerous-ai/（700）：
 *   config.json   服务器地址、device_id、账号 id（非敏感，600）
 *   token         Bearer token（600）
 *   spool.jsonl   watch 守护收到的实时帧（600）
 *   watch.pid     守护进程 PID（600）
 *   watch.log     守护状态日志（600，不含消息正文与凭据）
 */

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';

const HOME = os.homedir();
// v0.18.1：多空间身份隔离。每个 profile 有独立的 config.json / token /
// spool.jsonl / watch.pid，两个空间的 AI 不会抢同一批消息、不会互相顶掉 token。
// 不设 profile 时目录仍是 ~/.config/dangerous-ai，与 v0.18.0 完全兼容。
const ARG_PROFILE = (() => {
  const i = process.argv.indexOf('--profile');
  return i > 1 ? String(process.argv[i + 1] || '') : '';
})();
const PROFILE = String(process.env.DANGEROUS_AI_PROFILE || ARG_PROFILE || '')
  .replace(/[^A-Za-z0-9._-]/g, '').slice(0, 48);
// DANGEROUS_AI_HOME 用于端到端验收：设了就完全不碰正式配置目录。
const BASE_DIR = process.env.DANGEROUS_AI_HOME || path.join(HOME, '.config', 'dangerous-ai');
const DIR = PROFILE ? path.join(BASE_DIR, 'profiles', PROFILE) : BASE_DIR;
const CONFIG_FILE = path.join(DIR, 'config.json');
const TOKEN_FILE = path.join(DIR, 'token');
const SPOOL_FILE = path.join(DIR, 'spool.jsonl');
const PID_FILE = path.join(DIR, 'watch.pid');
const WATCH_LOG = path.join(DIR, 'watch.log');
const SCRIPT = path.basename(process.argv[1] || 'dangerous.mjs');

// ── 基础工具 ────────────────────────────────────────────────────────────

function ensureDir() {
  fs.mkdirSync(DIR, { recursive: true, mode: 0o700 });
  try { fs.chmodSync(DIR, 0o700); } catch { /* 已存在且权限正确 */ }
}

function readJSON(file, fallback) {
  try { return JSON.parse(fs.readFileSync(file, 'utf8')); } catch { return fallback; }
}

function writeJSON(file, obj) {
  ensureDir();
  fs.writeFileSync(file, JSON.stringify(obj, null, 2) + '\n', { mode: 0o600 });
  try { fs.chmodSync(file, 0o600); } catch { /* ignore */ }
}

function writeSecret(file, text) {
  ensureDir();
  fs.writeFileSync(file, text, { mode: 0o600 });
  try { fs.chmodSync(file, 0o600); } catch { /* ignore */ }
}

// 服务器地址没有内置默认值（随部署域名变化）：
//   优先 DANGEROUS_BASE / DANGEROUS_BASE_URL 环境变量，其次本机 config.json 的 base。
//   环境变量不写回磁盘，避免临时换域名被固化进配置。
function envBase() {
  const s = String(process.env.DANGEROUS_BASE || process.env.DANGEROUS_BASE_URL || '')
    .trim().replace(/\/+$/, '');
  return /^https?:\/\//.test(s) ? s : '';
}

function config() {
  const c = readJSON(CONFIG_FILE, null);
  const env = envBase();
  const init = {
    base: '',
    device_id: 'ai-' + crypto.randomUUID(),
    ...(c || {}),
  };
  if (env) init.base = env;
  return init;
}

function requireBase(cfg) {
  const base = String(cfg.base || '').trim().replace(/\/+$/, '');
  if (!/^https?:\/\//.test(base)) {
    die('尚未配置服务器地址：先执行 configure <部署域名>，或设置环境变量 DANGEROUS_BASE');
  }
  return base;
}

function token() {
  try { return fs.readFileSync(TOKEN_FILE, 'utf8').trim(); } catch { return ''; }
}

function out(v) { process.stdout.write(JSON.stringify(v, null, 2) + '\n'); }

function die(message, extra = {}) {
  out({ ok: false, error: { message, ...extra } });
  process.exit(1);
}

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }

/**
 * 「重试一定失败」的错误码：服务器配置问题，不是瞬时抖动。
 * 依据 server/internal/httpapi/views.go:254-260（msg_kek_missing）
 * 与 articles.go:644（msg_cipher_unavailable）。
 * 遇到它们再重试 4 次只是白等约 5 秒，还会让人误以为「再试一次就好了」。
 */
const NO_RETRY_CODES = new Set(['msg_kek_missing', 'msg_cipher_unavailable']);

/** 调 /api/v1/*；opts.raw=true 时直接拼路径（用于 /api/healthz）。 */
async function api(method, p, body, opts = {}) {
  const cfg = config();
  const base = requireBase(cfg);
  const url = base + (opts.raw ? '' : '/api/v1') + p;
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const t = token();
  if (opts.auth !== false && t) headers.Authorization = 'Bearer ' + t;

  // cpolar 隧道偶发抖动 / 5xx 时自动重试 4 次（500/1000/1500/2000ms，共约 5s）。
  // 无人值守的 automation 不能因为一次瞬时失败就整轮静默跳过；4xx 不重试。
  const attempts = opts.retries === undefined ? 4 : opts.retries;
  let lastErr = null;
  for (let attempt = 0; attempt <= attempts; attempt++) {
    let res;
    try {
      res = await fetch(url, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
      });
    } catch (e) {
      lastErr = Object.assign(new Error('网络请求失败：' + e.message), { code: 'network_error', url });
      if (attempt < attempts) { await sleep(500 * (attempt + 1)); continue; }
      break;
    }
    const text = await res.text();
    let data;
    try { data = text ? JSON.parse(text) : {}; } catch { data = { raw: text.slice(0, 500) }; }
    if (!res.ok) {
      const err = Object.assign(
        new Error(data?.error?.message || ('HTTP ' + res.status)),
        { status: res.status, code: data?.error?.code, data },
      );
      // msg_kek_missing / msg_cipher_unavailable 是配置问题：重试必失败（见 NO_RETRY_CODES）。
      if (res.status >= 500 && attempt < attempts && !NO_RETRY_CODES.has(err.code)) {
        lastErr = err;
        await sleep(500 * (attempt + 1));
        continue;
      }
      if (opts.throwOnError) throw err;
      die(err.message, { status: err.status, code: err.code, data });
      return;
    }
    return data;
  }
  if (opts.throwOnError) throw lastErr || new Error('请求失败');
  die((lastErr && lastErr.message) || '请求失败', { code: lastErr?.code, url });
}

/**
 * 解析 argv。
 *
 * v0.42.0：新增 `multi` 映射（k → 按出现顺序的全部字符串值），用来支持
 * 「九宫格多图」这种可重复参数。**`flags` 的旧语义一字未改**（最后出现者胜），
 * 所以 20 条既有命令的行为逐字不变 —— 这是唯一能保证零回归的做法。
 *
 * 既有陷阱（改这里之前请先读）：
 *  - 值以 `--` 开头时一律判为布尔真值。Markdown 正文里 `---` 分隔线很常见，
 *    所以长正文必须走 `--body-file` / `--body-stdin`，`--body` 只用于短样例。
 *  - 单横线开头的文件名（`-a.jpg`）会被当成位置参数。
 */
function parseArgs(list) {
  const flags = {};
  const pos = [];
  const multi = {}; // 新增：可重复参数的保序全量值
  for (let i = 0; i < list.length; i++) {
    const a = list[i];
    if (a.startsWith('--')) {
      const k = a.slice(2);
      const v = (i + 1 < list.length && !list[i + 1].startsWith('--')) ? list[++i] : true;
      flags[k] = v;                       // 旧语义：最后出现者胜，一字未改
      if (v !== true) (multi[k] || (multi[k] = [])).push(v);
    } else pos.push(a);
  }
  return { flags, pos, multi };
}

async function readAllStdin() {
  const chunks = [];
  for await (const c of process.stdin) chunks.push(c);
  return Buffer.concat(chunks).toString('utf8').trim();
}

/** 密码只从 stdin 或环境变量取，绝不落盘、绝不出现在命令行参数里。 */
async function passwordOf(flags) {
  if (flags['password-stdin']) return readAllStdin();
  if (process.env.DANGEROUS_AI_PASSWORD) return process.env.DANGEROUS_AI_PASSWORD;
  return '';
}

// ── 社交能力的基础设施（朋友圈 / 公众号 / 图片） ────────────────────────
//
// 这一层的唯一目的是把三件容易各写一套的事集中到一处：
//  ① 服务端硬上限 → BLOB_LIMITS（并在联网之前预检）；
//  ② 业务错误码 → 中文文案 + 可重试性 → ERROR_MAP / dieSocial；
//  ③ 非幂等写的重试次数 → 调用处显式传 retries，绝不靠默认值。

/**
 * 与服务端逐字对齐的上限，改服务端必须同步改这里：
 *   server/internal/httpapi/moments.go:23   maxMomentImages = 9
 *   server/internal/httpapi/articles.go:37  maxArticleImages = 30
 *   server/internal/httpapi/media.go:31,47  单图 10MB（MaxImageSourceBytes）
 *   server/internal/httpapi/app.go:549      请求体硬上限 1MiB（decodeJSON）
 *
 * 只预检「张数」与「单图字节数」，**不预检文本长度**：
 * 图先上传后建对象，服务端拒绝时孤儿 blob 已经落盘了，所以要本地拦；
 * 文本超长只是一次白跑的往返，服务端文案本来就很清楚，本地拦反而
 * 引入「CLI 与服务端上限打架」的风险。（图预检保钱，文预检只省事。）
 */
const BLOB_LIMITS = { moment: 9, article: 30, bytes: 10 << 20 };

/**
 * 四个 multipart 上传端点。字段名统一是 `file`（media.go:39 读 r.FormFile("file")，
 * 与前端 upload.ts 同一约定），写成 image 会直接 400「缺少图片文件」。
 * 归属键不同：朋友圈 m:<author_id>、文章 a:<author_id> —— 两套桶不能混用，
 * 混用返回 403 blob_not_owned（articles.go:506-508）。
 */
const UPLOAD_PATHS = {
  moment: '/moments/images',
  article: '/articles/images',
  avatar: '/me/avatar', // 明文 JPEG 管线，不经过 requireMsgCipher（media.go:57-61）
};

/** retries:0 的写操作失败时给的「先去看一眼」提示（doc §4.3）。 */
const NO_IDEMPOTENCY_HINT =
  '可能是网络抖动。重发前先 moments / articles 看一眼是不是已经发出去了'
  + '——这类接口没有幂等键，重复提交会真的发出两条。';

/**
 * 服务端业务错误码 → 中文文案（doc §4.1）。retryable 是「网络层再试一次有没有意义」，
 * 不是「用户能不能再点一次」。
 */
const ERROR_MAP = {
  // 朋友圈
  empty_moment: { text: '朋友圈既没文字也没图片，写点什么或选一张图吧', retryable: false },
  moment_too_long: { text: '朋友圈正文最多 2000 字', retryable: false },
  too_many_images: {
    text: '一条朋友圈最多 9 张图 / 一篇文章最多 30 张图（服务端也已预检，正常不会被撞到）',
    retryable: false,
  },
  invalid_image: {
    text: '图片不存在或已过期：只能引用你自己刚刚上传的 blob_id', retryable: false,
  },
  payload_too_large: { text: '图片超过 10MB，请先压缩或换一张', retryable: false },
  unsupported_image_format: {
    text: '图片格式不支持，请换成 JPG／PNG／GIF／WebP', retryable: false,
  },
  muted: {
    text: '你已被禁言，暂时无法发布内容（到期时间见 mute_until）', retryable: false,
  },
  forbidden: { text: '无权操作：这条内容不是你发的', retryable: false },
  unauthorized: { text: '未登录或 token 已过期，请重新 login', retryable: false },
  not_admin: { text: '只有管理员能下架/恢复文章（当前账号不是管理员）', retryable: false },
  // 文章
  article_title_invalid: { text: '标题需要 1–100 字', retryable: false },
  article_body_empty: { text: '正文不能为空', retryable: false },
  article_too_long: { text: '正文最多 10 万字', retryable: false },
  article_summary_too_long: { text: '摘要最多 200 字', retryable: false },
  article_not_author: { text: '只有作者本人能改/删这篇文章', retryable: false },
  article_not_home: {
    text: '这篇文章归属别的服务器，请到那台机器上修改', retryable: false,
  },
  article_not_open: { text: '草稿或被下架的文章不接受新评论', retryable: false },
  bad_blob: { text: '图片不存在、已过期或标识非法，请重新上传', retryable: false },
  blob_not_owned: {
    text: '只能引用自己上传的文章图片；朋友圈图与文章图是两套桶，不能混用',
    retryable: false,
  },
  // 通用
  invalid_comment: {
    text: '评论不能为空 / 朋友圈评论最多 500 字、文章评论最多 300 字', retryable: false,
  },
  moment_not_found: { text: '动态不存在，或者你没有权限看（服务端刻意不区分）', retryable: false },
  comment_not_found: { text: '评论不存在，或者你没有权限看', retryable: false },
  not_found: {
    text: '不存在，或者你没有权限看（草稿/下架/别人的内容统一 404，不是 bug）',
    retryable: false,
  },
  msg_kek_missing: {
    text: '服务器的消息加密密钥没配置好，这个功能暂时不可用——找管理员，重试没用',
    retryable: false,
  },
  msg_cipher_unavailable: {
    text: '服务器的消息加密服务不可用，找管理员，重试没用', retryable: false,
  },
  db_unavailable: { text: '服务器数据库暂时不可用，请稍后重试', retryable: true },
  rate_limited: { text: '操作太频繁，放慢一点', retryable: true },
  bad_request: {
    text: '请求体格式错误（长正文被 1MB 请求体上限截断时也会落到这里）', retryable: false,
  },
  // 资料与图片
  invalid_nickname: { text: '昵称最多 32 个字符', retryable: false },
  sensitive_word: { text: '昵称包含敏感词，请更换', retryable: false },
  invalid_gender: { text: '性别只能是 0 / 1 / 2 或 null', retryable: false },
  no_change: { text: '没有需要更新的字段', retryable: false },
  invalid_key: { text: '键不合法', retryable: false },
  image_expired: { text: '图片已过期或源节点已清理，取不回来了', retryable: false },
  blob_forbidden: { text: '无权查看该图片', retryable: false },
  blob_fetch_failed: { text: '图片暂时取不到，请稍后再试', retryable: true },
  internal: { text: '服务端错误', retryable: true },
};

/** 把 Error 翻成给人看的一句中文；未收录的码原样透出服务端 message，不吞信息。 */
function describeError(e) {
  if (e.code === 'network_error') {
    return (e.message || '网络请求失败') + '（检查服务器地址是否可达：status / configure）';
  }
  const mapped = ERROR_MAP[e.code];
  if (mapped) return mapped.text;
  return e.message || '请求失败';
}

/**
 * 新命令的统一失败出口。
 *
 * @param {Error} e 来自 api() / postMultipart() / getBinary() 的错误。
 * @param {object} extra 附加字段（hint / uploaded_blob_ids / uploaded_blobs…）。
 * @param {object} opts `{retries}` —— 传 0 表示这是没有幂等键的写操作，
 *   失败体里要额外说明「重发前先去看一眼」，避免用户盲目重发发出两条。
 */
function dieSocial(e, extra = {}, opts = {}) {
  const mapped = ERROR_MAP[e.code] || null;
  const payload = { ...extra };
  if (e.code) payload.code = e.code;
  if (e.status) payload.status = e.status;
  // 禁言错误体里带到期时间（moments.go:522），对用户有用，透出来。
  const muteUntil = e.data && e.data.error && e.data.error.mute_until;
  if (muteUntil) payload.mute_until = muteUntil;

  const transportish = !e.status || e.code === 'network_error' || e.status >= 500;
  if (opts.retries === 0 && transportish) {
    // 没有幂等键的写操作：明确关掉「重试」这个念头，并给出可执行的下一步。
    payload.retryable = false;
    payload.hint = payload.hint || NO_IDEMPOTENCY_HINT;
  } else if (mapped) {
    payload.retryable = mapped.retryable;
  }
  die(describeError(e), payload);
}

/**
 * 纯转发：一次 HTTP 就完事，成功时原样 passthrough 服务端 JSON（不额外包 ok），
 * 失败时走中文映射 + die。与既有 friends / rooms / history 的输出一致。
 */
async function pass(method, p, body, opts = {}) {
  try {
    return await api(method, p, body, { ...opts, throwOnError: true });
  } catch (e) {
    dieSocial(e, opts.extra || {}, opts);
    return undefined; // die() 已 exit；保留 return 便于静态分析
  }
}

/**
 * 取「可重复」参数：优先 multi（保序），回落到逗号分隔的单值。
 * 同时把「写了 --image 但没给值」从静默布尔降级变成明确报错。
 *
 * 两条分支的语义**不同**，这是本函数唯一的坑（QA 实测踩过）：
 *   ① 重复写（`--image a --image b`，即 multi 里 ≥ 2 个值）→ 每个值**逐字使用**，
 *      绝不按逗号再切。路径本身可以含逗号（`--image "a,b.png" --image other.png`），
 *      再切一刀就把用户给的路径毁了。
 *   ② 只写了一次（`--image a.png,b.png`）→ 才按逗号切。这是老用法的糖，不能坏。
 * 曾经两条分支都 flatMap(split(','))，于是「路径含逗号时改用重复写法」这个承诺是假的。
 *
 * 注意：parseArgs 会把每一次 `--image <值>` 都塞进 multi，所以「写了几次」= multi[key].length，
 * 不能用 flags[key] 判断（它只保留最后一次）。逗号分隔这条糖因此只在出现一次时生效 ——
 * 这是刻意的：多写一次就说明用户要的是「逐字」，此时再切就等于自作聪明。
 */
function listFlag(flags, multi, key) {
  if (flags[key] === true) {
    die(`--${key} 缺少值（--${key} 后面要紧跟一个值；路径含空格请整体加引号）`);
  }
  const values = (multi[key] && multi[key].length) ? multi[key] : [];
  // 分支 ①：重复写法 —— 逐字保留，只去首尾空白与空值（保序）。
  if (values.length > 1) {
    return values
      .map((s) => String(s).trim())
      .filter(Boolean);
  }
  // 分支 ②：单值回落 —— 这里才 split，逗号分隔的兼容写法靠它。
  const single = values.length === 1
    ? values[0]
    : (typeof flags[key] === 'string' ? flags[key] : '');
  return String(single)
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
}

/** 位置参数校验：缺失时打印用法并退出。 */
function needArg(pos, i, usage) {
  const v = pos[i];
  if (v === undefined || v === '') die('用法：' + usage);
  return String(v);
}

/** 保序去重（服务端也会去重，这里只是避免「重复的 blob_id 被算成两张图」而误拒）。 */
function uniq(list) {
  const seen = new Set();
  const out = [];
  for (const v of list) {
    if (seen.has(v)) continue;
    seen.add(v);
    out.push(v);
  }
  return out;
}

/** 张数预检：必须在发第一个 HTTP 请求之前做完（否则服务端拒绝时孤儿 blob 已落地）。 */
function precheckImageCount(scope, count) {
  const max = BLOB_LIMITS[scope] === undefined ? BLOB_LIMITS.moment : BLOB_LIMITS[scope];
  if (count > max) {
    const who = scope === 'article' ? '一篇文章' : '一条朋友圈';
    die(`${who}最多 ${max} 张图（你给了 ${count} 张）`, {
      code: 'too_many_images',
      hint: '这一步在本地就拦住：服务端拒绝发生在图已上传之后，会白留孤儿 blob。',
    });
  }
}

/** 文件可读性与单图字节预检（同样在联网之前）。 */
function precheckImageFiles(paths) {
  for (const f of paths) {
    let st;
    try {
      st = fs.statSync(f);
    } catch {
      die('图片不存在或不可读：' + f, {
        code: 'invalid_image',
        // 这条 hint 是为一个真实的坑写的：路径含逗号时，用「逗号分隔写法」会被切成多个
        // 片段，报错里出现的那个短字符串（如 `a`）就是切出来的碎片 —— 用户看着它根本
        // 想不到是逗号被当成了分隔符，只会以为文件丢了。所以这里必须把原因和改法写出来。
        hint: '请检查路径；相对路径以当前工作目录为基准。'
          + '如果你给的路径本身含逗号（例如 "a,b.png"），这条报错里的短名字就是逗号被当成分隔符'
          + '切出来的碎片。请改用重复写法，每个值都逐字使用、不再按逗号切：'
          + '--image "a,b.png" --image other.png（--blob 同理）。'
          // 只有一张含逗号图时「重复写法」用不了（没有第二张可并列）：先给正解，再点名那个
          // 看似可行实则错误的绕法 —— 顺序刻意如此，先说不许什么会让人以为没有出路。
          // 「写两次」那半句是实测过的，不是推测：两次上传都真的发出，image_count=2。
          + '如果你只有这一张图、没有第二张可以并列，最省事的是把文件名里的逗号去掉'
          + '（例如改成 a-b.png），或者建一个不含逗号的软链再用它：'
          + 'ln -s "a,b.png" safe.png，然后 --image safe.png。'
          + '不要用 --image "a,b.png" --image "a,b.png" 绕过：那确实不会切碎，但会把同一张图'
          + '上传两遍（image_count 变成 2，等于白上传一次）。',
      });
    }
    if (!st.isFile()) die('不是文件：' + f, { code: 'invalid_image' });
    if (st.size === 0) die('文件是空的：' + f, { code: 'invalid_image' });
    if (st.size > BLOB_LIMITS.bytes) {
      die(`图片超过 10MB：${f}（${(st.size / 1048576).toFixed(1)}MB）`, {
        code: 'payload_too_large',
        hint: '服务端单图上限同为 10MB（media.go:31,47），请先压缩或换一张。',
      });
    }
  }
}

/**
 * 读正文：位置参数 > --text > --text-stdin（与既有 reply 一致）。
 * from 是位置参数正文的起始下标（如 moment-comment 的正文从 pos[1] 起）。
 */
async function textOf(flags, pos, from) {
  let text = pos.slice(from).join(' ');
  if (typeof flags.text === 'string') text = flags.text;
  if (flags['text-stdin']) text = await readAllStdin();
  return text.trim();
}

/**
 * multipart 上传一张图（四个上传端点共用一条管线）。
 *
 * 两条硬规则：
 *  ① 字段名是 `file` 不是 `image`（media.go:39 `r.FormFile("file")`）。
 *  ② **绝不手写 Content-Type**：boundary 由 fetch 自己生成，手写会把 boundary
 *     写死，服务端 ParseMultipartForm 必失败。
 *
 * 重试 1 次（共 2 次）：服务端按 SHA256 去重（moments.go:342 / articles.go:364
 * probe 命中直接返回原 blob_id），所以重试安全；但一次重试=再传一遍 10MB，
 * 用默认的 4 次太贵。
 */
async function postMultipart(endpoint, filePath) {
  const cfg = config();
  const base = requireBase(cfg);
  const url = base + '/api/v1' + endpoint;
  const headerBase = { Accept: 'application/json' };
  const t = token();
  if (t) headerBase.Authorization = 'Bearer ' + t;

  const attempts = 1;
  let lastErr = null;
  for (let attempt = 0; attempt <= attempts; attempt++) {
    let res;
    try {
      const buf = fs.readFileSync(filePath);
      const fd = new FormData();
      fd.append('file', new Blob([buf]), path.basename(filePath));
      res = await fetch(url, { method: 'POST', headers: headerBase, body: fd });
    } catch (e) {
      // 读盘失败与网络失败都会落到这里；两者的 code 不同才不至于误判。
      const isRead = e && (e.code === 'ENOENT' || e.code === 'EACCES' || e.code === 'EISDIR');
      lastErr = Object.assign(
        new Error(isRead ? ('读不到图片文件：' + filePath) : ('网络请求失败：' + e.message)),
        { code: isRead ? 'invalid_image' : 'network_error', url },
      );
      if (!isRead && attempt < attempts) { await sleep(500 * (attempt + 1)); continue; }
      break;
    }
    const text = await res.text();
    let data;
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      data = { raw: text.slice(0, 500) };
    }
    if (!res.ok) {
      const err = Object.assign(
        new Error((data && data.error && data.error.message) || ('HTTP ' + res.status)),
        { status: res.status, code: data && data.error && data.error.code, data },
      );
      if (res.status >= 500 && attempt < attempts && !NO_RETRY_CODES.has(err.code)) {
        lastErr = err;
        await sleep(500 * (attempt + 1));
        continue;
      }
      throw err;
    }
    return data;
  }
  throw lastErr || new Error('图片上传失败');
}

/** 上传一张图并归一化成可复用的中间产物（失败后可用 --blob 直接引用）。 */
async function uploadBlob(scope, filePath) {
  const endpoint = UPLOAD_PATHS[scope];
  if (!endpoint) die('未知的图片用途：' + scope + '（应为 moment / article / avatar）');
  const data = await postMultipart(endpoint, filePath);
  return {
    path: filePath,
    blob_id: data.blob_id === undefined ? null : data.blob_id,
    deduplicated: !!data.deduplicated,
    width: Number.isFinite(data.width) ? data.width : null,
    height: Number.isFinite(data.height) ? data.height : null,
    byte_size: Number.isFinite(data.byte_size) ? data.byte_size : null,
  };
}

/**
 * 取二进制（图片下载）。服务端写 Content-Type: image/*，body 是解密后的原图字节。
 * 只读接口，沿用默认 4 次重试。
 */
async function getBinary(p) {
  const cfg = config();
  const base = requireBase(cfg);
  const url = base + '/api/v1' + p;
  const headers = { Accept: '*/*' };
  const t = token();
  if (t) headers.Authorization = 'Bearer ' + t;

  const attempts = 4;
  let lastErr = null;
  for (let attempt = 0; attempt <= attempts; attempt++) {
    let res;
    try {
      res = await fetch(url, { headers });
    } catch (e) {
      lastErr = Object.assign(new Error('网络请求失败：' + e.message), { code: 'network_error', url });
      if (attempt < attempts) { await sleep(500 * (attempt + 1)); continue; }
      break;
    }
    if (!res.ok) {
      const text = await res.text();
      let data;
      try {
        data = text ? JSON.parse(text) : {};
      } catch {
        data = { raw: text.slice(0, 500) };
      }
      const err = Object.assign(
        new Error((data && data.error && data.error.message) || ('HTTP ' + res.status)),
        { status: res.status, code: data && data.error && data.error.code, data },
      );
      if (res.status >= 500 && attempt < attempts && !NO_RETRY_CODES.has(err.code)) {
        lastErr = err;
        await sleep(500 * (attempt + 1));
        continue;
      }
      throw err;
    }
    const buf = Buffer.from(await res.arrayBuffer());
    const rawType = String(res.headers.get('content-type') || '');
    const mime = (rawType.split(';')[0] || '').trim() || 'application/octet-stream';
    return { buf, mime };
  }
  throw lastErr || new Error('请求失败');
}

// ── 会话键 ──────────────────────────────────────────────────────────────

/** 会话键格式：r:<room_id> / d:<小id>:<大id>。 */
function parseConvKey(key, myId) {
  if (typeof key !== 'string' || !key) die('缺少 conversation_key');
  if (key.startsWith('r:')) {
    const roomId = Number(key.slice(2));
    if (!Number.isInteger(roomId) || roomId <= 0) die('群会话键非法：' + key);
    return { conversation_type: 'room', room_id: roomId };
  }
  if (key.startsWith('d:')) {
    const parts = key.slice(2).split(':').map(Number);
    if (parts.length !== 2 || !parts.every((n) => Number.isInteger(n) && n > 0)) die('私聊会话键非法：' + key);
    const [a, b] = parts;
    const peer = a === myId ? b : b === myId ? a : (a < b ? a : b);
    return { conversation_type: 'direct', peer_id: peer };
  }
  die('无法识别的会话键（应为 r:<id> 或 d:<a>:<b>）：' + key);
}

/** 自己的账号 id：优先缓存，其次查 /me 并写回缓存。 */
async function myAccountId() {
  const cfg = config();
  if (cfg.my_account_id) return cfg.my_account_id;
  if (!token()) die('尚未登录：请先执行 login');
  const me = await api('GET', '/me');
  cfg.my_account_id = me.id;
  cfg.username = me.username;
  writeJSON(CONFIG_FILE, cfg);
  return me.id;
}

// ── spool（实时队列） ───────────────────────────────────────────────────

let spoolWrites = 0;

function appendSpool(entry) {
  ensureDir();
  try {
    fs.appendFileSync(
      SPOOL_FILE,
      JSON.stringify({ received_at: new Date().toISOString(), ...entry }) + '\n',
      { mode: 0o600 },
    );
    fs.chmodSync(SPOOL_FILE, 0o600);
  } catch { return; }
  // 每 100 次写做一次截断，避免 spool 无限增长。
  if (++spoolWrites % 100 === 0) {
    try {
      const lines = fs.readFileSync(SPOOL_FILE, 'utf8').split('\n').filter(Boolean);
      if (lines.length > 3000) {
        fs.writeFileSync(SPOOL_FILE, lines.slice(-1500).join('\n') + '\n', { mode: 0o600 });
        fs.chmodSync(SPOOL_FILE, 0o600);
      }
    } catch { /* ignore */ }
  }
}

function readSpoolRecent(n) {
  try {
    const lines = fs.readFileSync(SPOOL_FILE, 'utf8').split('\n').filter(Boolean);
    return lines.slice(-n).map((l) => { try { return JSON.parse(l); } catch { return { raw: l }; } });
  } catch { return []; }
}

// ── 命令 ────────────────────────────────────────────────────────────────

async function cmdConfigure(flags, pos) {
  let s = (pos[0] || '').trim().replace(/\/+$/, '');
  if (!s) die('用法：configure <服务器地址>（填写当前部署域名或 IP，不预设默认值）');
  if (!/^https?:\/\//.test(s)) s = 'https://' + s;
  const c = config();
  c.base = s;
  writeJSON(CONFIG_FILE, c);
  out({ ok: true, base: s, note: '服务器地址已保存；如更换账号请重新 login' });
}

async function cmdApply(flags, pos) {
  const username = pos[0] || flags.username;
  const nickname = flags.nickname || username;
  const note = flags.note || 'WorkBuddy AI 账号申请，请管理员批准';
  const password = await passwordOf(flags);
  if (!username) die('缺少用户名');
  if (!password) die('请通过 --password-stdin 或环境变量 DANGEROUS_AI_PASSWORD 提供密码（不要写进命令行或文件）');
  const r = await api('POST', '/register', {
    username, password, nickname, phone: '', apply_note: note,
  }, { auth: false });
  out({
    ok: true, ...r,
    next_step: '账号已提交（status=pending）。请管理员在管理后台批准，然后执行 login 获取 token。密码未落盘，批准时请再提供一次。',
  });
}

async function cmdLogin(flags, pos) {
  const username = pos[0] || flags.username;
  const password = await passwordOf(flags);
  if (!username) die('缺少用户名');
  if (!password) die('请通过 --password-stdin 或环境变量 DANGEROUS_AI_PASSWORD 提供密码');
  const r = await api('POST', '/login', { username, password }, { auth: false });
  if (!r.token) die('登录响应缺少 token');
  writeSecret(TOKEN_FILE, r.token);
  const c = config();
  c.username = r.account?.username || username;
  c.my_account_id = r.account?.id;
  writeJSON(CONFIG_FILE, c);
  out({
    ok: true,
    username: c.username,
    account_id: c.my_account_id,
    must_change_password: !!r.must_change_password,
    note: 'token 已存入 600 权限文件，密码未落盘；本文件不含任何凭据明文。',
  });
}

/**
 * v0.18.1：一步式接入 —— 用户只需提供一次密码，CLI 自动完成
 * 注册 → 等待管理员批准 → 登录 → 保存 token。
 * 密码只在本进程内存里，不落盘；批准后不用再输第二次。
 * 只有服务端的 pending 错误码才继续等待；密码错 / 拒绝 / 封禁立刻失败，
 * 避免用户对着一条永远等不到的批准白等十分钟。
 */
async function cmdBootstrap(flags, pos) {
  const username = pos[0] || flags.username;
  const nickname = flags.nickname || username;
  const note = flags.note || 'WorkBuddy AI 账号申请，请管理员批准';
  const password = await passwordOf(flags);
  if (!username) die('缺少用户名');
  if (!password) die('请通过 --password-stdin 或环境变量 DANGEROUS_AI_PASSWORD 提供密码（不要写进命令行或文件）');
  let waitSec = Number(flags.wait ?? 600);
  if (!Number.isFinite(waitSec)) waitSec = 600;
  waitSec = Math.min(Math.max(waitSec, 0), 3600);
  const started = Date.now();

  // ① 提交注册；重名视为「之前已申请过」，直接进入等待登录阶段。
  let registered = true;
  let reused = false;
  try {
    await api('POST', '/register', { username, password, nickname, phone: '', apply_note: note },
      { auth: false, throwOnError: true });
  } catch (e) {
    if (e.code === 'username_taken') { registered = false; reused = true; }
    else die('注册失败：' + e.message, { code: e.code, status: e.status });
  }

  // ② 轮询登录，直到管理员点「通过」。
  for (;;) {
    try {
      const r = await api('POST', '/login', { username, password },
        { auth: false, throwOnError: true, retries: 0 });
      if (!r.token) die('登录响应缺少 token');
      writeSecret(TOKEN_FILE, r.token);
      const c = config();
      c.username = r.account?.username || username;
      c.my_account_id = r.account?.id;
      writeJSON(CONFIG_FILE, c);
      out({
        ok: true,
        profile: PROFILE || 'default',
        state_dir: DIR,
        registered,
        reused_existing_application: reused,
        username: c.username,
        account_id: c.my_account_id,
        waited_seconds: Math.round((Date.now() - started) / 1000),
        token_saved: true,
        next_step: '已可收发消息：inbox / reply。要秒级收消息，用 install.sh --profile <名> --start 启动独立守护。密码未保存，token 30 天后需重新 login。',
      });
      return;
    } catch (e) {
      const code = e.code || '';
      // 只有明确的业务拒绝才立刻失败；网络抖动 / 5xx 继续等（有 waitSec 上限兜底）。
      const fatal = ['bad_credentials', 'rejected', 'disabled', 'unknown_status', 'username_taken'];
      if (fatal.includes(code)) {
        die('登录失败：' + e.message, {
          code, status: e.status, phase: 'login',
          hint: code === 'bad_credentials'
            ? '密码不对，或该用户名已被别人注册；请换用户名重试。' : undefined,
        });
        return;
      }
      if (code !== 'pending') {
        process.stderr.write(`[dangerous-im] 瞬时错误（${code || 'network/5xx'}），继续等待…\n`);
      }
      const elapsed = (Date.now() - started) / 1000;
      if (waitSec === 0 || elapsed >= waitSec) {
        die('账号已提交，但管理员尚未批准', {
          code: 'waiting_approval', phase: 'approval', registered, reused, username,
          profile: PROFILE || 'default', waited_seconds: Math.round(elapsed),
          hint: '请到管理后台点「通过」，然后用同一密码重新执行 bootstrap（或 login）。密码不会保存。',
        });
        return;
      }
      process.stderr.write(`[dangerous-im] 已提交，等待管理员批准… ${Math.round(elapsed)}s / ${waitSec}s\n`);
      await sleep(10000);
    }
  }
}

/** 列出全部身份，方便确认某个空间用的是哪一个账号。 */
function cmdProfiles() {
  const root = path.join(BASE_DIR, 'profiles');
  const names = [];
  try {
    for (const e of fs.readdirSync(root, { withFileTypes: true })) {
      if (e.isDirectory()) names.push(e.name);
    }
  } catch { /* 无 profiles 目录 */ }
  const summarize = (name, dir) => {
    const c = readJSON(path.join(dir, 'config.json'), {}) || {};
    let has = false;
    try { has = !!fs.readFileSync(path.join(dir, 'token'), 'utf8').trim(); } catch { /* ignore */ }
    return { profile: name, state_dir: dir, username: c.username || null, token_present: has };
  };
  const items = [summarize('default', BASE_DIR)];
  for (const n of names.sort()) items.push(summarize(n, path.join(root, n)));
  out({ ok: true, current: PROFILE || 'default', profiles: items });
}

async function cmdLogout() {
  try { await api('POST', '/logout', {}, { throwOnError: true }); } catch { /* 本地仍要清 */ }
  try { fs.unlinkSync(TOKEN_FILE); } catch { /* ignore */ }
  const c = config();
  delete c.my_account_id;
  delete c.username;
  writeJSON(CONFIG_FILE, c);
  out({ ok: true, note: '已注销并删除本地 token' });
}

async function cmdStatus() {
  let health = null;
  let me = null;
  try { health = await api('GET', '/api/healthz', undefined, { raw: true, auth: false, throwOnError: true }); }
  catch (e) { health = { error: e.message }; }
  if (token()) {
    try { me = await api('GET', '/me', undefined, { throwOnError: true }); }
    catch (e) { me = { error: e.message, code: e.code }; }
  }
  const cfg = config();
  let watchAlive = false;
  try {
    const pid = Number(fs.readFileSync(PID_FILE, 'utf8').trim());
    if (pid > 0) { process.kill(pid, 0); watchAlive = true; }
  } catch { /* ignore */ }
  out({
    ok: true,
    profile: PROFILE || 'default',
    state_dir: DIR,
    base: cfg.base,
    device_id: cfg.device_id,
    token_present: !!token(),
    account: me,
    health,
    watch_alive: watchAlive,
    spool_lines: (() => { try { return fs.readFileSync(SPOOL_FILE, 'utf8').split('\n').filter(Boolean).length; } catch { return 0; } })(),
  });
}

async function cmdSelftest() {
  const result = { ok: true, base: config().base, health: null, checks: {} };
  try {
    result.health = await api('GET', '/api/healthz', undefined, { raw: true, auth: false, throwOnError: true });
    result.checks.healthz = 'pass';
  } catch (e) {
    result.checks.healthz = 'fail: ' + e.message;
    result.health = { error: e.message };
    result.ok = false;
  }
  if (token()) {
    try {
      const me = await api('GET', '/me', undefined, { throwOnError: true });
      result.checks.token = 'pass';
      result.account = { id: me.id, username: me.username };
    } catch (e) { result.checks.token = 'fail: ' + e.message; result.ok = false; }
    try {
      const conv = await api('GET', '/conversations', undefined, { throwOnError: true });
      result.checks.conversations = 'pass (' + (conv.conversations?.length ?? 0) + ' 个会话)';
    } catch (e) { result.checks.conversations = 'fail: ' + e.message; result.ok = false; }
  } else {
    result.checks.token = 'skip（未登录）';
    result.checks.conversations = 'skip（未登录）';
  }
  out(result);
}

async function cmdSearch(flags, pos) {
  const q = pos.join(' ');
  if (!q) die('用法：search <昵称/账号/手机号>');
  out(await api('POST', '/users/search', { q }));
}

async function cmdFriendAdd(flags, pos) {
  const id = Number(pos[0]);
  if (!Number.isInteger(id) || id <= 0) die('用法：friend-add <对方 account_id> [--note 备注]');
  out(await api('POST', '/friend-requests', {
    to_account_id: id, note: flags.note || '你好，我是 WorkBuddy AI，想加你为好友',
  }));
}

async function cmdFriendRequests() { out(await api('GET', '/friend-requests')); }

async function cmdFriendAccept(flags, pos) {
  const id = Number(pos[0]);
  if (!Number.isInteger(id) || id <= 0) die('用法：friend-accept <申请 id>');
  out(await api('POST', `/friend-requests/${id}/accept`, {}));
}

async function cmdFriends() { out(await api('GET', '/friends')); }

async function cmdRooms() { out(await api('GET', '/rooms')); }

async function cmdRoomCreate(flags, pos) {
  const name = pos.join(' ');
  if (!name) die('用法：room-create <群名>');
  out(await api('POST', '/rooms', { name }));
}

async function cmdInvitations() { out(await api('GET', '/room-invitations?box=inbox')); }

async function cmdInviteAccept(flags, pos) {
  const id = Number(pos[0]);
  if (!Number.isInteger(id) || id <= 0) die('用法：invite-accept <邀请 id>');
  out(await api('POST', `/room-invitations/${id}/accept`, {}));
}

async function cmdRoomInvite(flags, pos) {
  const roomId = Number(pos[0]);
  const ids = pos.slice(1).map(Number);
  if (!Number.isInteger(roomId) || roomId <= 0 || ids.length === 0 || ids.some((n) => !Number.isInteger(n) || n <= 0)) {
    die('用法：room-invite <群 id> <账号 id> [账号 id ...]');
  }
  out(await api('POST', `/rooms/${roomId}/invitations`, { invitee_ids: ids }));
}

/**
 * inbox：以 HTTP 为权威数据源，列出有未读的会话及其中的新消息。
 * watch 的 spool 只作为「实时信号」附在末尾，不参与正确性判断——
 * 这样即使守护进程没起来，AI 依然能拿到全部消息（最终一致性）。
 */
async function cmdInbox(flags) {
  const myId = await myAccountId();
  const list = (await api('GET', '/conversations')).conversations || [];
  const unread = list.filter((c) => (c.unread || 0) > 0);
  const items = [];
  for (const c of unread) {
    const limit = Math.min(Math.max((c.unread || 0) + 3, 5), 50);
    let messages = [];
    try {
      const h = await api('GET',
        `/messages/history?conversation_key=${encodeURIComponent(c.conversation_key)}&limit=${limit}`,
        undefined, { throwOnError: true });
      messages = (h.messages || [])
        .filter((m) => !m.recalled && m.sender && m.sender.id !== myId)
        // message_id 是 msg_xxx 业务字符串，不是数字；按 created_at 排序。
        .sort((a, b) => String(a.created_at || '').localeCompare(String(b.created_at || '')))
        .map((m) => ({
          message_id: m.message_id,
          sender_id: m.sender.id,
          from: m.sender.nickname || m.sender.username,
          kind: m.kind,
          text: m.text,
          created_at: m.created_at,
        }));
    } catch (e) {
      messages = [{ error: '读取历史失败：' + e.message }];
    }
    items.push({
      conversation_key: c.conversation_key,
      conversation_type: c.conversation_type,
      peer: c.peer || null,
      room: c.room || null,
      unread: c.unread,
      muted: !!c.muted,
      messages,
    });
  }
  out({
    ok: true,
    my_account_id: myId,
    unread_conversations: items.length,
    conversations: items,
    spool_recent: readSpoolRecent(8),
    hint: '回复用 reply <conversation_key> <文本>；该命令会自动发送并把会话标记到当前最新一条（已读）。',
    note: 'message_id 是 msg_xxx 字符串；已读接口用的是数据库自增 id，客户端拿不到，统一传 0 表示「标到当前最新」。',
  });
}

async function cmdHistory(flags, pos) {
  const key = pos[0];
  if (!key) die('用法：history <conversation_key> [--limit 20]');
  const limit = Math.min(Math.max(Number(flags.limit) || 20, 1), 50);
  out(await api('GET', `/messages/history?conversation_key=${encodeURIComponent(key)}&limit=${limit}`));
}

async function cmdMarkRead(flags, pos) {
  const key = pos[0];
  const id = Number(pos[1] ?? flags['last-message-id'] ?? 0);
  if (!key || !Number.isInteger(id) || id < 0) {
    die('用法：mark-read <conversation_key> [0]\n0（默认）= 标记到会话当前最新一条；API 不暴露数字消息 id，一般只用 0。');
  }
  out(await api('POST', '/conversations/read', { conversation_key: key, last_message_id: id }));
}

/** 发一条消息；text 可用位置参数、--text 或 --text-stdin。 */
async function cmdReply(flags, pos) {
  const key = pos[0];
  let text = pos.slice(1).join(' ') || (typeof flags.text === 'string' ? flags.text : '');
  if (flags['text-stdin']) text = await readAllStdin();
  if (!key) die('用法：reply <conversation_key> <文本>');
  if (!text.trim()) die('消息正文不能为空');
  const myId = await myAccountId();
  const target = parseConvKey(key, myId);
  const sent = await api('POST', '/messages', {
    client_msg_id: crypto.randomUUID(),
    kind: 'text',
    text,
    ...target,
  });
  // 发完把该会话推进到当前最新一条，避免下次 inbox 重复看到同一批消息。
  // 服务端 MarkConversationRead 的 upto<=0 分支会取 MAX(messages.id)；
  // 客户端只拿得到 msg_xxx 业务 id，拿不到数字 id，所以明确传 0。
  let readMarked = false;
  try {
    await api('POST', '/conversations/read', {
      conversation_key: key,
      last_message_id: 0,
    }, { throwOnError: true });
    readMarked = true;
  } catch { /* 已读失败不影响消息已发出 */ }
  out({ ok: true, conversation_key: key, read_marked: readMarked, sent });
}

async function cmdSend(flags, pos) {
  const text = pos.join(' ') || (typeof flags.text === 'string' ? flags.text : '');
  const peerId = Number(flags.peer);
  const roomId = Number(flags.room);
  if (!text.trim()) die('消息正文不能为空');
  const body = { client_msg_id: crypto.randomUUID(), kind: 'text', text };
  if (Number.isInteger(peerId) && peerId > 0) {
    body.conversation_type = 'direct'; body.peer_id = peerId;
  } else if (Number.isInteger(roomId) && roomId > 0) {
    body.conversation_type = 'room'; body.room_id = roomId;
  } else die('用法：send --peer <账号 id> <文本>  或  send --room <群 id> <文本>');
  out(await api('POST', '/messages', body));
}

// ── 朋友圈 ──────────────────────────────────────────────────────────────
//
// 6 条命令，全部对齐 server/internal/httpapi/moments.go。
// ⚠️ 刻意**不做** moment-comments：朋友圈评论没有独立 GET 接口，
// 评论是嵌在 MomentView.comments 里随 moments 一起下发的（view/types.go:290-303），
// 单独做一条就是假接口。看评论就 moments。

/**
 * moment-post：上传图片 → 创建动态。
 *
 * 顺序上唯一需要解释的点（用户会以为能靠交叉顺序拼九宫格）：
 * **blob_ids = [先 --blob 按出现顺序, 再 --image 上传后的 id 按出现顺序]**。
 * 原因：--image 必须先上传才拿得到 blob_id，天然排在后面。
 * 即 `--image a --blob x --image b` → `[x, a, b]`。
 */
async function cmdMomentPost(flags, pos, multi) {
  const text = await textOf(flags, pos, 0);
  const imagePaths = listFlag(flags, multi, 'image');
  const blobIds = uniq(listFlag(flags, multi, 'blob'));
  // 主理人拍板 Q2：跟 App 一致默认好友可见，--private 才显式降级成仅自己。
  const visibility = flags.private ? 'private' : 'friends';
  const totalImages = blobIds.length + imagePaths.length;

  // 预检（张数 / 文件存在 / 单图 10MB）必须在联网之前完成。
  precheckImageCount('moment', totalImages);
  precheckImageFiles(imagePaths);

  if (!text && totalImages === 0) {
    // 主理人拍板 Q1：绝不内置「帮你写一段文案」的分支 —— 发布不可撤，
    // 幻觉发出去收不回来。只告诉用户可以从哪三种方式给正文。
    die('朋友圈既没文字也没图片，写点什么或选一张图吧', {
      code: 'empty_moment',
      hint: '三种给正文的写法：位置参数 `moment-post "文案"`、`--text 文案`、'
        + '`--text-stdin`（从标准输入读，适合长文）；也可以只发图不写字。',
    });
  }

  const uploaded = [];
  let phase = 'upload';
  try {
    for (const f of imagePaths) {
      uploaded.push(await uploadBlob('moment', f));
    }
    phase = 'create';
    const finalBlobIds = [...blobIds, ...uploaded.map((u) => u.blob_id)];
    // POST /moments 没有幂等键：重试一次就可能发出两条一模一样的动态，故 retries:0。
    const moment = await api('POST', '/moments',
      { text, blob_ids: finalBlobIds, visibility },
      { retries: 0, throwOnError: true });
    out({
      ok: true,
      visibility,
      image_count: finalBlobIds.length,
      blob_ids: finalBlobIds,
      uploaded_blobs: uploaded,
      uploaded_blob_ids: uploaded.map((u) => u.blob_id),
      moment,
    });
  } catch (e) {
    const ids = uploaded.map((u) => u.blob_id);
    const hints = [];
    if (ids.length) {
      hints.push('图片已上传成功（服务端保留 365 天）。重试时用 '
        + ids.map((i) => '--blob ' + i).join(' ') + ' 引用，不必重传。');
    }
    if (phase === 'upload') {
      hints.push(`第 ${uploaded.length + 1} 张图上传失败，本次没有发出任何动态。`);
    }
    dieSocial(e, {
      uploaded_blobs: uploaded,
      uploaded_blob_ids: ids,
      ...(hints.length ? { hint: hints.join('') } : {}),
    }, { retries: phase === 'create' ? 0 : 1 });
  }
}

/** moments：时间线（缺省自己+好友；--author 看某人主页）。 */
async function cmdMoments(flags, pos) {
  const q = new URLSearchParams();
  if (flags.author !== undefined) {
    if (flags.author === true) die('--author 需要账号 id（数字），例如 --author 12');
    const authorId = Number(flags.author);
    if (!Number.isInteger(authorId) || authorId <= 0) {
      die('--author 需要账号 id（数字），例如 --author 12');
    }
    q.set('author_id', String(authorId));
  }
  // 服务端把 limit 限制在 1–50，>50 或 <=0 一律压回 20（moments.go:143-146）。
  q.set('limit', String(Math.min(Math.max(Number(flags.limit) || 20, 1), 50)));
  if (flags.cursor !== undefined) {
    if (flags.cursor === true) die('--cursor 需要上一页返回的 next_cursor（数字，原样回传）');
    q.set('before', String(flags.cursor));
  }
  out(await pass('GET', '/moments?' + q.toString()));
}

/** moment-like：切换语义（再调一次就是取消），所以绝不能自动重试。 */
async function cmdMomentLike(flags, pos) {
  const id = needArg(pos, 0, 'moment-like <动态id>');
  // moments.go:182-211 是 Toggle：重试一次 = 反向操作一次（用户以为点了，实际没点）。
  out(await pass('POST', `/moments/${encodeURIComponent(id)}/like`, {}, { retries: 0 }));
}

/** moment-comment：发评论（1–500 字，服务端校验）。 */
async function cmdMomentComment(flags, pos) {
  const id = needArg(pos, 0, 'moment-comment <动态id> <文本>');
  const text = await textOf(flags, pos, 1);
  if (!text) {
    die('评论不能为空', {
      code: 'invalid_comment',
      hint: '三种写法：`moment-comment <动态id> 说得好`、`--text ...`、`--text-stdin`。',
    });
  }
  // 评论没有幂等键：重试一次就会多一条一模一样的评论。
  out(await pass('POST', `/moments/${encodeURIComponent(id)}/comments`, { text }, { retries: 0 }));
}

/** moment-delete：软删，幂等，沿用默认重试。 */
async function cmdMomentDelete(flags, pos) {
  const id = needArg(pos, 0, 'moment-delete <动态id>');
  out(await pass('DELETE', `/moments/${encodeURIComponent(id)}`));
}

/** moment-comment-delete：删评论（评论作者 / 动态作者 / 管理员）。 */
async function cmdMomentCommentDelete(flags, pos) {
  const id = needArg(pos, 0, 'moment-comment-delete <动态id> <评论id>');
  const commentId = needArg(pos, 1, 'moment-comment-delete <动态id> <评论id>');
  out(await pass('DELETE',
    `/moments/${encodeURIComponent(id)}/comments/${encodeURIComponent(commentId)}`));
}

// ── 公众号 / 站内文章 ────────────────────────────────────────────────────
//
// 11 条命令，全部对齐 server/internal/httpapi/articles.go 与 article_events.go。
// 两条最容易踩的：
//  ① takedown / restore 是**两条独立命令**，body 分别是 {"action":"takedown"} /
//     {"action":"restore"}。合成一条带 flag 的命令 = 一次打错就误下架（v0.38.5 事故）。
//  ② 只有管理员能 takedown，普通用户必撞 403 not_admin。

/**
 * 读正文：--body / --body-file / --body-stdin 恰好给一个。
 *
 * 为什么长文必须走文件或 stdin：parseArgs 对「值以 -- 开头」判为布尔真值，
 * 而 Markdown 里 `---` 分隔线满天飞。--body 只适合短样例。
 */
async function articleBodyOf(flags) {
  const given = ['body', 'body-file', 'body-stdin'].filter((k) => flags[k] !== undefined);
  if (given.length === 0) {
    // 主理人拍板 Q1：绝不内置「自动生成正文」的分支。
    die('缺少正文：请用 --body-file 文章.md（推荐，长文/含 Markdown 分隔线时必须用这个）'
      + '，或 --body-stdin 从标准输入读；--body 只适合短样例。', {
      code: 'article_body_empty',
      hint: '--body 的值若以 -- 开头（例如 Markdown 的 --- 分隔线）会被参数解析器当成布尔开关，'
        + '正文会静默丢失，所以长文一律走 --body-file / --body-stdin。',
    });
  }
  if (given.length > 1) {
    die('正文来源只能给一个：--body / --body-file / --body-stdin（本次给了 '
      + given.map((k) => '--' + k).join(' / ') + '）');
  }
  if (flags['body-stdin']) {
    const s = await readAllStdin();
    if (!s.trim()) die('--body-stdin 从标准输入读到的是空内容', { code: 'article_body_empty' });
    return s;
  }
  if (flags['body-file'] !== undefined) {
    if (flags['body-file'] === true) die('--body-file 需要文件路径');
    const f = String(flags['body-file']);
    let s;
    try {
      s = fs.readFileSync(f, 'utf8');
    } catch (e) {
      die('读不到正文文件：' + f + '（' + e.message + '）', { code: 'article_body_empty' });
    }
    if (!s.trim()) die('正文文件是空的：' + f, { code: 'article_body_empty' });
    return s;
  }
  if (flags.body === true) die('--body 缺少内容（长文请用 --body-file）');
  // 正文不 TrimSpace：Markdown 的缩进与空行是有意义的（articles.go:424）。
  return String(flags.body);
}

/**
 * article-post / article-edit 共用的编排：
 * 校验 → 上传（先封面，再插图）→ 建文章 / 整体覆盖。
 *
 * articleId 为空 = 新建（POST），非空 = 改（PATCH，服务端是整体覆盖不是 patch）。
 */
async function articleSaveCore(flags, pos, multi, articleId) {
  const editing = !!articleId;

  if (flags.title === undefined || flags.title === true || !String(flags.title).trim()) {
    die('缺少标题：--title <标题>（1–100 字）', { code: 'article_title_invalid' });
  }
  const title = String(flags.title).trim();
  const body = await articleBodyOf(flags);
  const summary = typeof flags.summary === 'string' ? flags.summary : '';
  const imagePaths = listFlag(flags, multi, 'image');
  const blobIds = uniq(listFlag(flags, multi, 'blob'));

  // 封面二选一：--cover（本地文件，先上传）或 --cover-blob（已上传的 blob_id）。
  if (flags.cover !== undefined && flags['cover-blob'] !== undefined) {
    die('封面只能选一种写法：--cover <本地图片> 或 --cover-blob <已上传的 blob_id>');
  }
  let coverPath = '';
  if (flags.cover !== undefined) {
    if (flags.cover === true) die('--cover 需要图片路径');
    coverPath = String(flags.cover);
  }
  let coverBlobGiven = '';
  if (flags['cover-blob'] !== undefined) {
    if (flags['cover-blob'] === true) die('--cover-blob 需要 blob_id');
    coverBlobGiven = String(flags['cover-blob']);
  }

  // 张数要算上封面：服务端把封面也并进 article_images（articles.go:466-470），
  // 30 张的上限是对「插图 + 封面」去重后的并集生效的。
  // 所以：本地这一侧也要去重，且「同一个 blob 既当封面又当插图」只算一张。
  const coverCount = coverPath
    ? 1
    : (coverBlobGiven && !blobIds.includes(coverBlobGiven) ? 1 : 0);
  precheckImageCount('article', blobIds.length + imagePaths.length + coverCount);
  precheckImageFiles([...(coverPath ? [coverPath] : []), ...imagePaths]);

  // 发布与否：主理人拍板 Q3 —— 不加 --publish 就存草稿（发布不可撤，草稿可改可删）。
  const publish = !!flags.publish;

  // 1 MiB 请求体硬上限（app.go:549）里唯一真正的约束是**字节数**：
  // 10 万汉字 ≈ 300KB 安全，但大量 emoji（4 字节/字）与需 JSON 转义的字符
  // （" 与 \ 各占 2 字节）能顶到 1MiB，那时会收到看不懂的 bad_request。
  // 这里在上传之前先用占位 blob_ids 估一遍（blob_id 总量只有几百字节，可忽略）。
  const probeBytes = Buffer.byteLength(JSON.stringify({
    title,
    summary,
    body,
    cover_blob: coverBlobGiven,
    publish,
    blob_ids: [...blobIds, ...(coverPath ? ['blob_PROBE_FOR_SIZE_ONLY'] : [])],
  }));
  if (probeBytes > 900 * 1024) {
    die('正文太大：序列化后超过 900KB（服务端请求体硬上限 1MB，含 JSON 转义）。'
      + '请拆分或先存草稿。', {
      code: 'article_too_long',
      hint: '本次没有上传任何图片、也没有提交文章。',
      serialized_bytes: probeBytes,
    });
  }

  const uploaded = [];
  let phase = 'upload';
  try {
    let coverUpload = null;
    if (coverPath) {
      coverUpload = await uploadBlob('article', coverPath);
      uploaded.push(coverUpload);
    }
    const imageUploads = [];
    for (const f of imagePaths) {
      const up = await uploadBlob('article', f);
      uploaded.push(up);
      imageUploads.push(up);
    }
    phase = 'create';
    const coverBlob = coverUpload ? coverUpload.blob_id : coverBlobGiven;
    // 与朋友圈同一条顺序规则：先 --blob，再 --image（上传后才有的 id）。
    // 封面不进 blob_ids：服务端会自己把 cover 并进 article_images（articles.go:466-470）。
    const finalBlobIds = [...blobIds, ...imageUploads.map((u) => u.blob_id)];
    const payload = {
      title, summary, body, cover_blob: coverBlob, publish, blob_ids: finalBlobIds,
    };
    // 草稿：POST /articles 无幂等键 → retries:0；编辑：PATCH 是整体覆盖、幂等 → 默认 4 次。
    const res = editing
      ? await api('PATCH', `/articles/${encodeURIComponent(articleId)}`, payload,
        { retries: 4, throwOnError: true })
      : await api('POST', '/articles', payload, { retries: 0, throwOnError: true });

    out({
      ok: true,
      mode: editing ? 'edit' : 'create',
      article_id: (res && res.article_id) || articleId,
      // create 时是 draft|published；edit 时服务端固定回 ok（articles.go:238）。
      status: res && res.status,
      published: editing ? publish : (res && res.status) === 'published',
      publish_requested: publish,
      cover_blob: coverBlob || null,
      image_count: finalBlobIds.length,
      blob_ids: finalBlobIds,
      uploaded_blobs: uploaded,
      uploaded_blob_ids: uploaded.map((u) => u.blob_id),
      word_count_hint: { runes: [...body].length, limit: 100000 },
      next_step: publish
        ? '已发布。确认内容用 article-view <页面里显示的 article_id>。'
        : '已存草稿（只有你自己看得到）。确认后加 --publish 再发一次，或用 article-edit 修改。',
    });
  } catch (e) {
    const ids = uploaded.map((u) => u.blob_id);
    const hints = [];
    if (ids.length) {
      hints.push('图片已上传成功。重试时用 ' + ids.map((i) => '--blob ' + i).join(' ')
        + ' 引用，不必重传。');
    }
    if (phase === 'upload') {
      hints.push(`第 ${uploaded.length + 1} 张图上传失败，本次没有建/改任何文章。`);
    }
    dieSocial(e, {
      uploaded_blobs: uploaded,
      uploaded_blob_ids: ids,
      ...(hints.length ? { hint: hints.join('') } : {}),
    }, { retries: phase === 'create' ? (editing ? 4 : 0) : 1 });
  }
}

/** article-post：新建（默认存草稿）。 */
async function cmdArticlePost(flags, pos, multi) {
  await articleSaveCore(flags, pos, multi, '');
}

/** article-edit：改已有文章（服务端整体覆盖，不是增量 patch）。 */
async function cmdArticleEdit(flags, pos, multi) {
  const id = needArg(pos, 0, 'article-edit <文章id> --title <标题> --body-file 文章.md');
  await articleSaveCore(flags, pos, multi, id);
}

/** articles：列表（--mine 含草稿与被下架）。 */
async function cmdArticles(flags, pos) {
  const q = new URLSearchParams();
  if (flags.mine) q.set('mine', '1');
  q.set('limit', String(Math.min(Math.max(Number(flags.limit) || 20, 1), 50)));
  if (flags.before !== undefined) {
    if (flags.before === true) {
      die('--before 需要上一页返回的 next 游标（原样回传，别自己拼）');
    }
    q.set('before', String(flags.before));
  }
  out(await pass('GET', '/articles?' + q.toString()));
}

/** article-view：单篇详情。注意已发布态会 +1 浏览数（articles.go:111-113）。 */
async function cmdArticleView(flags, pos) {
  const id = needArg(pos, 0, 'article-view <文章id>');
  out(await pass('GET', `/articles/${encodeURIComponent(id)}`));
}

/** article-delete：软删，作者或管理员。 */
async function cmdArticleDelete(flags, pos) {
  const id = needArg(pos, 0, 'article-delete <文章id>');
  out(await pass('DELETE', `/articles/${encodeURIComponent(id)}`));
}

/** article-like：切换语义，绝不能自动重试。 */
async function cmdArticleLike(flags, pos) {
  const id = needArg(pos, 0, 'article-like <文章id>');
  out(await pass('POST', `/articles/${encodeURIComponent(id)}/like`, {}, { retries: 0 }));
}

/**
 * article-comments：评论列表（一页 200 条）。
 * before 与 before_id 要一起传才能严格续读（同时间戳的联邦批量写入会被切在页边界）。
 */
async function cmdArticleComments(flags, pos) {
  const id = needArg(pos, 0, 'article-comments <文章id> [--before <RFC3339Nano>] [--before-id <评论id>]');
  const q = new URLSearchParams();
  if (flags.before !== undefined) {
    if (flags.before === true) die('--before 需要上一页最早一条的 created_at（RFC3339Nano）');
    q.set('before', String(flags.before));
  }
  if (flags['before-id'] !== undefined) {
    if (flags['before-id'] === true) die('--before-id 需要评论 id');
    q.set('before_id', String(flags['before-id']));
  }
  const qs = q.toString();
  out(await pass('GET', `/articles/${encodeURIComponent(id)}/comments${qs ? '?' + qs : ''}`));
}

/** article-comment：发评论（1–300 字）。草稿/下架文章会被 article_not_open 拒。 */
async function cmdArticleComment(flags, pos) {
  const id = needArg(pos, 0, 'article-comment <文章id> <文本>');
  const text = await textOf(flags, pos, 1);
  if (!text) {
    die('评论不能为空', {
      code: 'invalid_comment',
      hint: '三种写法：`article-comment <文章id> 写得真好`、`--text ...`、`--text-stdin`。',
    });
  }
  out(await pass('POST', `/articles/${encodeURIComponent(id)}/comments`, { text },
    { retries: 0 }));
}

/** article-comment-delete：删评论（评论作者 / 文章作者 / 管理员）。 */
async function cmdArticleCommentDelete(flags, pos) {
  const id = needArg(pos, 0, 'article-comment-delete <文章id> <评论id>');
  const commentId = needArg(pos, 1, 'article-comment-delete <文章id> <评论id>');
  out(await pass('DELETE',
    `/articles/${encodeURIComponent(id)}/comments/${encodeURIComponent(commentId)}`));
}

/**
 * 下架 / 恢复的公共实现。
 *
 * 🔴 body 必须带 action：服务端 v0.38.5 踩过「解析失败 → in.Action 为零值 →
 * 默认执行下架」的事故（articles.go:298-307 有七行注释在讲这次事故）。
 * 所以这里两条命令各自写死自己的 action，绝不空 body、也不合成一条带 flag 的命令：
 * 多一行 table 换一个不可逆事故，划算。
 */
async function articleSetStatus(id, action) {
  // 状态机本身幂等，但这是管理动作：失败要让人看见，不要偷偷重试。
  out(await pass('POST', `/articles/${encodeURIComponent(id)}/takedown`, { action },
    { retries: 0 }));
}

/** article-takedown：仅管理员（普通用户必撞 403 not_admin）。 */
async function cmdArticleTakedown(flags, pos) {
  const id = needArg(pos, 0, 'article-takedown <文章id>（仅管理员）');
  await articleSetStatus(id, 'takedown');
}

/** article-restore：仅管理员。 */
async function cmdArticleRestore(flags, pos) {
  const id = needArg(pos, 0, 'article-restore <文章id>（仅管理员）');
  await articleSetStatus(id, 'restore');
}

// ── 个人资料与图片工具 ──────────────────────────────────────────────────

/**
 * profile-set：改昵称 / 性别。
 *
 * 请求体只带实际给出的键（服务端用 json.RawMessage 区分「没给」与「给了 null」，
 * 见 profile.go:33-40）。--clear-gender 显式发 {"gender":null}。
 */
async function cmdProfileSet(flags, pos) {
  const body = {};
  if (flags.nickname !== undefined) {
    if (flags.nickname === true) die('--nickname 需要昵称文本');
    body.nickname = String(flags.nickname);
  }
  if (flags['clear-gender']) {
    body.gender = null;
  } else if (flags.gender !== undefined) {
    if (flags.gender === true) die('--gender 需要 0 / 1 / 2（0=未设置 1=男 2=女）');
    const g = Number(flags.gender);
    if (!Number.isInteger(g) || g < 0 || g > 2) {
      die('--gender 只能是 0 / 1 / 2（或用 --clear-gender 清空）', { code: 'invalid_gender' });
    }
    body.gender = g;
  }
  if (Object.keys(body).length === 0) {
    die('至少给一个字段：--nickname <昵称> / --gender 0|1|2 / --clear-gender', {
      code: 'no_change',
      hint: '服务端不接受空请求体（profile.go:79-81 → no_change）。',
    });
  }
  out(await pass('PATCH', '/me/profile', body));
}

/**
 * avatar-set：换头像（单张，≤10MB）。
 * 头像走明文 JPEG 管线（media.go:57-61），连「服务器没配加密密钥」都不影响它，
 * 是这批命令里最稳的一条。
 */
async function cmdAvatarSet(flags, pos, multi) {
  const paths = listFlag(flags, multi, 'image');
  if (paths.length === 0) die('用法：avatar-set --image 头像.jpg');
  if (paths.length > 1) die('头像只能一张（本次给了 ' + paths.length + ' 张）');
  precheckImageFiles(paths);
  try {
    const data = await postMultipart(UPLOAD_PATHS.avatar, paths[0]);
    // 服务端回 {avatar_object,width:256,height:256}（media.go:129-131），没有 blob_id。
    out({
      ok: true,
      path: paths[0],
      avatar_object: data.avatar_object === undefined ? null : data.avatar_object,
      width: data.width === undefined ? null : data.width,
      height: data.height === undefined ? null : data.height,
    });
  } catch (e) {
    dieSocial(e, { path: paths[0] }, { retries: 1 });
  }
}

/**
 * image-upload：只传图、不建对象，拿到 blob_id 后可在别的命令里用 --blob 引用。
 * ⚠️ scope 决定归属桶：moment 的 blob 不能用在文章里，反之亦然（403 blob_not_owned）。
 */
async function cmdImageUpload(flags, pos, multi) {
  let scope = typeof flags.scope === 'string' ? flags.scope : 'moment';
  if (scope !== 'moment' && scope !== 'article') {
    die('--scope 只能是 moment 或 article（朋友圈图与文章图是两套桶，不能混用）');
  }
  const paths = listFlag(flags, multi, 'image');
  if (paths.length === 0) die('用法：image-upload --scope moment|article --image 图1 [--image 图2]');
  precheckImageCount(scope, paths.length);
  precheckImageFiles(paths);

  const blobs = [];
  try {
    for (const f of paths) blobs.push(await uploadBlob(scope, f));
  } catch (e) {
    dieSocial(e, {
      scope,
      blobs,
      blob_ids: blobs.map((b) => b.blob_id),
      hint: `第 ${blobs.length + 1} 张图上传失败（共 ${paths.length} 张）；`
        + '已成功的见 blobs，可继续用 --blob 引用。',
    }, { retries: 1 });
  }
  out({ ok: true, scope, blob_ids: blobs.map((b) => b.blob_id), blobs });
}

/**
 * 对「可能还不存在」的路径做 realpath 归一化。
 *
 * 为什么需要：`process.cwd()` 返回的是**已解析的真实路径**（macOS 上 cd 进
 * /tmp/rp/link 会拿到 /private/tmp/rp/real），而用户给的绝对路径完全可能是别名
 * 写法（/tmp/rp/link/out.png）。直接拿两个字符串比前缀，会把「明明在 cwd 内」的
 * 路径判成越界；更糟的是报错还会说「输出路径必须在当前工作目录内」——
 * **错误信息本身在撒谎**，比报错更误导。
 *
 * 目标文件可能还不存在，所以要 realpath 它**最深的已存在祖先**，再把剩余段拼回去。
 */
function realpathLoose(p) {
  let head = p;
  const tail = [];
  for (;;) {
    try {
      return path.join(fs.realpathSync(head), ...tail.reverse());
    } catch {
      const parent = path.dirname(head);
      if (parent === head) return p; // 已经到根了还取不到，原样返回
      tail.push(path.basename(head));
      head = parent;
    }
  }
}

/**
 * image-save：把服务器上的图落到本地。
 *
 * 存在的唯一理由：MomentView.images 里是 blob_id 而不是 URL（view/types.go:291），
 * 所以 CLI 光打印 blob_id，AI 看不到图。要真的「看朋友圈」，得能落盘再读。
 *
 * 主理人拍板 Q4：输出路径**必须落在当前工作目录内**（防 AI 往 /etc、~/.ssh 写），
 * 且目标已存在时不给 --force 就不覆盖。
 */
async function cmdImageSave(flags, pos) {
  const blobId = needArg(pos, 0, 'image-save <blob_id> <本地路径> [--force]');
  const outPath = needArg(pos, 1, 'image-save <blob_id> <本地路径> [--force]');
  const cwd = process.cwd();
  const resolved = path.resolve(cwd, outPath);
  // 校验用 realpath 归一化后的路径比对；**写盘和输出仍然用 resolved**，
  // 不去写 realpath 后的路径 —— 那会把符号链接解开，行为和用户看到的路径不一致。
  const cwdReal = realpathLoose(cwd);
  const resolvedReal = realpathLoose(resolved);
  // 前缀比对必须带上 path.sep：否则 /a/bc 会被误判成在 /a/b 里（少一个分隔符就是越权）。
  if (resolvedReal !== cwdReal && !resolvedReal.startsWith(cwdReal + path.sep)) {
    // message 里保留 cwd（process.cwd() 的真实路径）—— 那正是刚才比对用的那个值，
    // 换成别的写法就等于在报错里撒谎。但用户在 shell 里看到的可能是软链别名
    // （/tmp/rp/link），两者字面不同会让人以为 CLI 认错了目录，所以指向同一目录时
    // 补半句等价说明。只在「确实等价」时补，其余情形一个字不加。
    const shellCwd = process.env.PWD || '';
    const sameAsShell = shellCwd !== '' && shellCwd !== cwd && realpathLoose(shellCwd) === cwdReal;
    const where = sameAsShell ? cwd + '，即你 shell 里的 ' + shellCwd : cwd;
    die('输出路径必须在当前工作目录内：' + resolved + '（当前目录 ' + where + '）', {
      // 撞这条护栏的三种情形里，后两种（../ 逃出、cwd 内的软链指向外面）用户本来
      // 用的就是相对路径。只说「用相对路径」对它们等于误导。
      // 更要紧的是**正面表述**：撞这句提示的人，最常见的心智模型恰恰是「绝对路径被
      // 禁用」——那是 realpath 修复（74ae876）之前的事实。只列举「什么不行」纠正不了
      // 这个旧印象，用户下次还是不敢写绝对路径，等于修复的收益没兑现。
      hint: '输出路径必须落在当前工作目录内：可写相对路径，也可写 cwd 内的绝对路径。'
        + '越界包括 cwd 之外的路径、`../` 逃出的相对路径、以及指向 cwd 之外的符号链接。'
        + '建议先 cd 到目标目录再跑，或写到当前目录的子目录（如 tmp/图1.jpg，父目录会自动创建）。',
    });
  }
  let exists = false;
  try {
    const st = fs.statSync(resolved);
    exists = true;
    if (st.isDirectory()) die('目标路径是个目录：' + resolved + '，请给它一个文件名');
  } catch {
    exists = false;
  }
  if (exists && !flags.force) {
    die('目标文件已存在：' + resolved, {
      hint: '加 --force 覆盖，或换一个文件名。',
    });
  }
  try {
    const { buf, mime } = await getBinary('/images/' + encodeURIComponent(blobId));
    fs.mkdirSync(path.dirname(resolved), { recursive: true });
    fs.writeFileSync(resolved, buf);
    out({ ok: true, blob_id: blobId, path: resolved, bytes: buf.length, mime });
  } catch (e) {
    dieSocial(e, { blob_id: blobId, path: resolved }, { retries: 4 });
  }
}

// ── WS 常驻守护 ─────────────────────────────────────────────────────────

function watchLog(s) {
  try {
    fs.appendFileSync(WATCH_LOG, `[${new Date().toISOString()}] ${s}\n`, { mode: 0o600 });
    fs.chmodSync(WATCH_LOG, 0o600);
  } catch { /* ignore */ }
}

function handleWsFrame(ws, raw, seen, cfg) {
  let f;
  try { f = JSON.parse(raw); } catch { return; }
  switch (f.type) {
    case 'hello': {
      const d = f.data || {};
      if (d.account_id) {
        cfg.my_account_id = d.account_id;
        writeJSON(CONFIG_FILE, cfg);
      }
      watchLog('hello 已收到，account_id=' + d.account_id);
      break;
    }
    case 'ping': {
      const ts = f.ts || '';
      try { ws.send(JSON.stringify({ v: 1, type: 'pong', ts, data: { ts } })); } catch { /* ignore */ }
      break;
    }
    case 'message': {
      const d = f.data || {};
      if (!d.message_id || seen.has(d.message_id)) break;
      seen.add(d.message_id);
      appendSpool({
        type: 'message',
        conversation_key: d.conversation_key,
        message_id: d.message_id,
        sender_id: d.sender?.id,
        from: d.sender?.nickname || d.sender?.username,
        kind: d.kind,
        text: d.text,
        created_at: d.created_at,
      });
      break;
    }
    case 'sync_batch': {
      // 断线补推的历史消息也入队，避免重连窗口内的消息漏掉。
      for (const m of (f.data?.messages || [])) {
        if (!m.message_id || seen.has(m.message_id)) continue;
        seen.add(m.message_id);
        appendSpool({
          type: 'sync_message',
          conversation_key: m.conversation_key,
          message_id: m.message_id,
          sender_id: m.sender?.id,
          from: m.sender?.nickname || m.sender?.username,
          kind: m.kind,
          text: m.text,
          created_at: m.created_at,
        });
      }
      break;
    }
    case 'notice': {
      const ev = f.data?.event;
      if (ev === 'friend_request' || ev === 'room_invite' || ev === 'friend_accepted') {
        appendSpool({ type: 'notice', event: ev, payload: f.data?.payload || {} });
      }
      break;
    }
    case 'error':
      watchLog('服务端帧级错误：' + JSON.stringify(f.data || {}).slice(0, 200));
      break;
    default:
      break;
  }
  if (seen.size > 4000) seen.clear();
}

async function cmdWatch() {
  ensureDir();
  writeSecret(PID_FILE, String(process.pid));
  watchLog('watch 启动 pid=' + process.pid);
  const seen = new Set();
  let backoff = 1000;

  // 优雅退出：清掉 PID 文件，避免 status 误判。
  const stop = () => {
    try { fs.unlinkSync(PID_FILE); } catch { /* ignore */ }
    watchLog('watch 停止');
    process.exit(0);
  };
  process.on('SIGTERM', stop);
  process.on('SIGINT', stop);

  while (true) {
    try {
      const t = token();
      if (!t) {
        watchLog('无 token，10 秒后重试（请先 login）');
        await sleep(10000);
        continue;
      }
      const cfg = config();
      const tk = await api('POST', '/ws/ticket', {}, { throwOnError: true });
      const u = new URL(requireBase(cfg));
      const scheme = u.protocol === 'https:' ? 'wss:' : 'ws:';
      const deviceId = (cfg.device_id || 'ai-watch').replace(/[^A-Za-z0-9._-]/g, '').slice(0, 128);
      const url = `${scheme}//${u.host}/api/v1/ws?ticket=${encodeURIComponent(tk.ticket)}&device_id=${encodeURIComponent(deviceId)}`;

      await new Promise((resolve) => {
        let settled = false;
        const finish = () => { if (!settled) { settled = true; resolve(); } };
        let ws;
        try { ws = new WebSocket(url); }
        catch (e) { watchLog('WS 构造失败：' + e.message); finish(); return; }
        ws.onopen = () => { backoff = 1000; watchLog('WS 已连接'); };
        ws.onmessage = (ev) => handleWsFrame(ws, String(ev.data), seen, cfg);
        ws.onerror = () => { watchLog('WS 连接错误'); };
        ws.onclose = () => { watchLog('WS 断开'); finish(); };
        // 兜底：30 分钟强制重连一次，避免半开连接长期静默。
        const timer = setTimeout(() => {
          watchLog('WS 定时重连');
          try { ws.close(); } catch { /* ignore */ }
          finish();
        }, 30 * 60 * 1000);
        const origFinish = finish;
        // timer 触发后 finish 已 resolve，close 事件再来不会重复。
        void origFinish;
        // 连接关闭时清 timer
        ws.addEventListener('close', () => clearTimeout(timer));
      });
      await sleep(backoff);
      backoff = Math.min(backoff * 2, 30000);
    } catch (e) {
      watchLog('循环异常：' + e.message);
      await sleep(backoff);
      backoff = Math.min(backoff * 2, 30000);
    }
  }
}

async function cmdWatchStatus() {
  let alive = false;
  let pid = null;
  try {
    pid = Number(fs.readFileSync(PID_FILE, 'utf8').trim());
    if (pid > 0) { process.kill(pid, 0); alive = true; }
  } catch { /* ignore */ }
  const recent = readSpoolRecent(10);
  out({
    ok: true,
    watch_alive: alive,
    pid: alive ? pid : null,
    spool_recent: recent,
    hint: alive ? '守护进程在线' : '守护未运行；执行 install 或 launchctl kickstart 启动',
  });
}

// ── 给机器人喂数据（知识 / 记忆） ───────────────────────────────────────
//
// 7 条命令，全部走 /api/v1/admin/bots/{id}/learning*，**需要管理员 token**
// （与既有 article-takedown 一样复用 api() 与本地登录态，不新增任何凭据机制）。
//
// 后端契约（另一端实现中，字段名以这里为准）：
//   POST   /admin/bots/{id}/learning          body {scope,owner_username,kind,title,body,source} → {id, deduped}
//   POST   /admin/bots/{id}/learning/import   body {scope,owner_username,kind,text,dry_run,source}     → {chunks, added, duplicates, too_long, preview[]}
//   GET    /admin/bots/{id}/learning          ?scope&owner_username&limit&offset                → {items[], total}
//   GET    /admin/bots/{id}/learning/{item}                                                      → 含 body
//   DELETE /admin/bots/{id}/learning/{item}                                                      → 204（软删）
//   POST   /admin/bots/{id}/learning/search   body {query,owner_username,limit}                → {hits:[{id,kind,score,body}]}
//   GET    /admin/bots/{id}/learning/stats                                                       → {bot_items, user_items, users, last_24h}
//
// 两处最容易写错的，先在这里说清楚：
//  ① `{id}` 是**数字账号 id，不是用户名**。用户两种都能传（也接受昵称），
//     内部用 GET /admin/bots 解析成数字 id —— 用户记不住 id，让他去查 id 就是刁难。
//  ② `scope=user` 必须同时给 `--user <用户名>`。后端只凭 owner_username 定位记忆主人，
//     少了它就变成「对所有人都会命中的公共条目」，而且**不会报错**。所以本 CLI 在
//     **联网之前**就拦住（这也是 e2e-bot-learn.mjs 里「零请求」断言的由来）。

/** scope / kind 的合法值，与后端枚举逐字一致；拼错时本地就挡，不浪费一次往返。 */
const LEARNING_SCOPES = ['bot', 'user'];
const LEARNING_KINDS = ['knowledge', 'fact', 'episode'];

/**
 * 机器人学习相关的错误码 → 中文文案。
 *
 * 单独一张表而不是塞进 ERROR_MAP：这张表是「喂数据」这一族命令的契约，
 * 改动它不会波及朋友圈 / 公众号那 21 条既有命令的文案（零回归）。
 * retryable 同 ERROR_MAP 语义：网络层再试一次有没有意义。
 */
const LEARN_ERROR_MAP = {
  unauthorized: {
    // 文案里不写条数：v0.52.0 加了 bot-autolearn 之后是 9 条，写死数字只会每次加命令都漏一次。
    text: '未登录或 token 已过期，请重新 login（这些 bot-* 命令需要管理员账号）',
    retryable: false,
  },
  // 🔴 服务端真正的错误码是 `forbidden`，不是 `not_admin`（v0.51.1 修）。
  // `httpapi/app.go:616` 的 withAdmin 写的是 `writeError(403, "forbidden", "需要管理员权限")`，
  // `not_admin` 只在文档里存在过 —— 于是这一条是死代码，而 `forbidden` 会回落到
  // ERROR_MAP.forbidden（「无权操作：这条内容不是你发的」），用户看到的和我实际遇到的
  // 是两件事。两个键都留：`forbidden` 是真码，`not_admin` 兼容旧服务端与旧文档。
  forbidden: {
    text: '只有管理员能给机器人喂数据（当前账号不是管理员）',
    retryable: false,
  },
  not_admin: {
    text: '只有管理员能给机器人喂数据（当前账号不是管理员）',
    retryable: false,
  },
  owner_required: {
    text: 'scope=user 必须给 --user <用户名>：记忆是按人存的，没有 --user 就不知道该记住谁',
    retryable: false,
  },
  owner_not_found: {
    text: '找不到这个用户（--user 要写用户名，不是昵称）',
    retryable: false,
  },
  duplicate: {
    text: '这条内容已经存在了（后端按正文逐字去重，只在同一机器人的同一 scope/owner 内生效）。'
      + '用 bot-knowledge 查 id，别重复喂',
    retryable: false,
  },
  too_long: {
    text: '单条内容太长，后端切不动：请分节（## 小标题）或拆成多条再喂',
    retryable: false,
  },
  invalid_scope: { text: 'scope 只能是 bot 或 user', retryable: false },
  invalid_kind: { text: 'kind 只能是 knowledge / fact / episode', retryable: false },
  empty_content: { text: '内容不能为空', retryable: false },
  // 单条正文硬上限 4000 字符（learn/types.go:100 MaxBodyChars = 0041 的 CHECK）。
  // 超了不该让用户自己数：直接告诉他用 bot-feed（后端会按 ## 切块）。
  body_chars: {
    text: '单条正文超过 4000 字符上限（后端 learn.MaxBodyChars）。整份文档请用 bot-feed，它会切块',
    retryable: false,
  },
  invalid_body: {
    text: '正文不合规（空内容或超过 4000 字符）：整份文档请用 bot-feed',
    retryable: false,
  },
  // scope=bot 却带了 owner：后端也会拒（learn/types.go ErrOwnerForbidden）。
  owner_forbidden: {
    text: 'scope=bot 不该带 --user：那是公共知识，带 owner 会被后端拒',
    retryable: false,
  },
  learning_not_found: {
    text: '这条知识/记忆不存在，或者已被删除（软删后不会再被检索到）',
    retryable: false,
  },
  not_found: {
    text: '机器人或条目不存在（先 bot-list 看可用机器人）',
    retryable: false,
  },
  rate_limited: { text: '操作太频繁，放慢一点', retryable: true },
  db_unavailable: { text: '服务器数据库暂时不可用，请稍后重试', retryable: true },
};

/**
 * 本地参数错误出口：恒定带 `retryable:false`。
 *
 * 为什么值得专门包一层：整组命令的输出是给 Agent 读的。参数拼错 / 少给 --user
 * 这类错误**重试一万次也一样**，但 `{ok:false,error:{message}}` 里没有 retryable 时，
 * 调用方很容易理解成「瞬时故障，再试一次」。本地错误一出现就明确关掉重试念头。
 */
function dieLocal(message, extra = {}) {
  die(message, { retryable: false, ...extra });
}

/** 机器人学习命令的中文错误出口：先查本族文案表，回落到既有通用表。 */
function dieLearn(e, extra = {}) {
  const mapped = LEARN_ERROR_MAP[e.code] || null;
  const payload = { ...extra };
  if (e.code) payload.code = e.code;
  if (e.status) payload.status = e.status;
  if (mapped && payload.retryable === undefined) payload.retryable = mapped.retryable;
  die(describeLearnError(e), payload);
}

function describeLearnError(e) {
  if (e.code === 'network_error') {
    return (e.message || '网络请求失败') + '（检查服务器地址是否可达：status / configure）';
  }
  const mapped = LEARN_ERROR_MAP[e.code] || ERROR_MAP[e.code];
  if (mapped) return mapped.text;
  return e.message || '请求失败';
}

/**
 * 机器人学习命令的统一 HTTP 出口。
 *
 * 与 pass() 的区别只有文案表与「unauthorized 时提示重新 login」这两点，
 * 重试次数仍由 api() 的既有逻辑管：创建/导入接口后端按内容去重（deduped），
 * 所以默认重试是安全的；删除也是幂等的，同样可以重试。
 */
async function passLearn(method, p, body, opts = {}) {
  try {
    return await api(method, p, body, { ...opts, throwOnError: true });
  } catch (e) {
    // absentOK：把 404 当成「它已经不在了」返回，而不是退出。
    // 只给 bot-forget 用，理由见该命令：**状态幂等但回执不幂等** —— api() 遇到隧道
    // 丢响应会重发一次 DELETE，第一发其实已经删成功、第二发必回 404。若在这里 die，
    // 一次真实的成功删除会以 learning_not_found 结束，运维看到的就是「删失败了」。
    if (opts.absentOK && isAbsent(e)) return { absent: true };
    dieLearn(e, opts.extra || {});
    return undefined; // dieLearn() 已 exit；保留 return 便于静态分析
  }
}

/** 404 那一类：服务端可能用 not_found 或 learning_not_found（历史包袱），两个都认。 */
function isAbsent(e) {
  return Boolean(e) && (e.status === 404 || e.code === 'not_found' || e.code === 'learning_not_found');
}

/** --yes / --dry-run 这类开关：既接受裸写（true），也接受 true/1/yes。 */
function truthyFlag(v) {
  if (v === undefined) return false;
  if (v === true) return true;
  return ['1', 'true', 'yes', 'y'].includes(String(v).trim().toLowerCase());
}

/** 数字参数：给默认值、夹上下界，错就明确报（不静默夹紧，否则用户以为生效了）。 */
function clampInt(value, dflt, min, max, label) {
  if (value === undefined) return dflt;
  if (value === true) dieLocal(`${label} 需要一个数字（例如 ${label} ${dflt}）`);
  const v = Number(String(value).trim());
  if (!Number.isFinite(v)) dieLocal(`${label} 需要一个数字（你给的是 ${value}）`);
  const i = Math.trunc(v);
  if (i < min || i > max) {
    dieLocal(`${label} 必须在 ${min}–${max} 之间（你给的是 ${i}）`, {
      code: 'bad_request',
      hint: `不认识这个范围就先别猜：不写 ${label}，默认值是 ${dflt}。`,
    });
  }
  return i;
}

/** 从 GET /admin/bots 的各种返回形状里取数组（{bots:[]} / {items:[]} / 裸数组）。 */
function botListOf(resp) {
  if (Array.isArray(resp)) return resp;
  if (resp && Array.isArray(resp.bots)) return resp.bots;
  if (resp && Array.isArray(resp.items)) return resp.items;
  return [];
}

/** 机器人对外视图：只留稳定字段，绝不透出 token / api_key / 提示词。 */
function botRef(bot) {
  return {
    id: bot.id === undefined ? null : Number(bot.id),
    username: bot.username || '',
    nickname: bot.nickname || '',
    resolved_by: bot.resolved_by || 'id',
  };
}

/** 给命令示例用的机器人标签：优先用户名（能复制粘贴），没有就退回 id。 */
function botLabel(bot) {
  return bot.username || String(bot.id);
}

/**
 * 把用户给的「用户名 / 昵称 / 数字 id」解析成机器人。
 *
 * 三次尝试，顺序固定（避免「恰好有个用户叫 12」时误判）：
 *  ① 纯数字 → 先按 id 精确匹配列表里的机器人；
 *  ② 用户名精确匹配（忽略大小写）；
 *  ③ 昵称精确匹配（忽略大小写，兜住「用户只记得昵称」）。
 * 纯数字且列表里没有 → 仍然放行给后端（列表可能有分页/q 过滤），由后端给权威 404。
 * 非数字且找不到 → 本地就报错，并把候选列出来（省一次猜测）。
 */
async function resolveBot(ref) {
  const raw = String(ref === undefined || ref === null ? '' : ref).trim();
  if (!raw) {
    dieLocal('缺少机器人：给用户名或数字 id（先跑 bot-list 看有哪些）', {
      code: 'bad_request',
      hint: '例如 bot-list / bot-stats sora / bot-stats 2',
    });
  }
  const bots = botListOf(await passLearn('GET', '/admin/bots', undefined, { retries: 4 }));
  const lower = raw.toLowerCase();

  if (/^\d+$/.test(raw)) {
    const hit = bots.find((b) => Number(b.id) === Number(raw));
    if (hit) return { ...hit, resolved_by: 'id' };
    // 列表可能有分页限制：不因为「本地没找到」就否定一个合法 id。
    return { id: Number(raw), username: '', nickname: '', resolved_by: 'id_unverified' };
  }

  const byUsername = bots.find((b) => String(b.username || '').toLowerCase() === lower);
  if (byUsername) return { ...byUsername, resolved_by: 'username' };
  const byNickname = bots.find((b) => String(b.nickname || '').toLowerCase() === lower);
  if (byNickname) return { ...byNickname, resolved_by: 'nickname' };

  dieLocal(`找不到机器人「${raw}」`, {
    code: 'not_found',
    hint: '先跑 bot-list 看可用机器人（id / 用户名 / 昵称三列），也可以直接用数字 id。',
    candidates: bots.slice(0, 10).map((b) => ({
      id: b.id === undefined ? null : Number(b.id),
      username: b.username || '',
      nickname: b.nickname || '',
    })),
  });
  return undefined; // dieLocal() 已 exit
}

/**
 * 解析 --scope / --kind / --user 三件套（写入类命令用，三者都参与请求体）。
 *
 * 校验顺序刻意是「本地全查完 → 再联网」：任何一条不合规都不该先打一次 /admin/bots。
 */
function learnTarget(flags, name) {
  const usage = BOT_HELP[name].usage;

  let scope = flags.scope;
  if (scope === true) dieLocal('--scope 缺少值：bot 或 user\n用法：' + usage);
  scope = typeof scope === 'string' ? scope.trim() : '';
  if (!scope) {
    dieLocal('缺少 --scope：公共知识用 --scope bot，某个人的记忆用 --scope user --user <用户名>\n用法：'
      + usage, {
      code: 'missing_scope',
      hint: '一个机器人只有两种记忆：所有人共享的知识（bot），和某个用户专属的记忆（user）。'
        + '选错不会报错，只会「喂了却召回不到」，所以强制写出来。',
    });
  }
  if (!LEARNING_SCOPES.includes(scope)) {
    dieLocal(`--scope 只能是 bot 或 user（你给的是 ${scope}）\n用法：` + usage, {
      code: 'invalid_scope',
    });
  }

  let kind = flags.kind;
  if (kind === true) dieLocal('--kind 缺少值：knowledge 或 fact 或 episode\n用法：' + usage);
  kind = typeof kind === 'string' ? kind.trim() : '';
  if (!kind) {
    dieLocal('缺少 --kind：knowledge（资料/知识）｜fact（事实，如「她叫陈默」）｜episode（一段经历）\n用法：'
      + usage, { code: 'invalid_kind' });
  }
  if (!LEARNING_KINDS.includes(kind)) {
    dieLocal(`--kind 只能是 knowledge / fact / episode（你给的是 ${kind}）\n用法：` + usage, {
      code: 'invalid_kind',
    });
  }

  let owner = '';
  if (flags.user === true) dieLocal('--user 缺少值：需要用户名（不是昵称），例如 --user chenmo');
  if (typeof flags.user === 'string') owner = flags.user.trim();

  if (scope === 'user' && !owner) {
    dieLocal('--scope user 必须配 --user <用户名>：记忆是按人存的，没有 --user 就不知道该记住谁', {
      code: 'owner_required',
      hint: '用户名不是昵称：用 search <关键词> 查账号，或 bot-list 看机器人。'
        + '这条在本地就拦住、不会发请求 —— 后端漏了 owner 只会安静地存成公共条目。',
    });
  }
  if (scope === 'bot' && owner) {
    dieLocal('--scope bot 不要再给 --user：公共知识对所有人生效，给了 --user 反而让它只对某个人生效', {
      code: 'bad_request',
      hint: `想只给某个人建记忆：--scope user --user ${owner}。想给所有人：去掉 --user。`,
    });
  }

  return { scope, kind, owner };
}

/** 解析「只读」过滤条件（--scope / --user 都可选，缺省 = 不过滤）。 */
function learnFilter(flags, name) {
  const usage = BOT_HELP[name].usage;
  let scope = flags.scope;
  if (scope === true) dieLocal('--scope 缺少值：bot 或 user\n用法：' + usage);
  scope = typeof scope === 'string' ? scope.trim() : '';
  if (scope && !LEARNING_SCOPES.includes(scope)) {
    dieLocal(`--scope 只能是 bot 或 user（你给的是 ${scope}）\n用法：` + usage, {
      code: 'invalid_scope',
    });
  }
  let owner = '';
  if (flags.user === true) dieLocal('--user 缺少值：需要用户名（不是昵称），例如 --user chenmo');
  if (typeof flags.user === 'string') owner = flags.user.trim();
  if (scope === 'bot' && owner) {
    dieLocal('--scope bot 与 --user 是互斥的：bot 是公共知识（对所有人生效），user 才是某人的记忆', {
      code: 'bad_request',
      hint: `只想看某人的记忆：去掉 --scope，只留 --user ${owner}。`,
    });
  }
  // 只给了 --user 没给 --scope：语义清楚，就是「这个人的记忆」，直接补成 user。
  if (!scope && owner) scope = 'user';
  return { scope, owner };
}

/** 读单条正文：--body / --file 恰好给一个（与服务端「一条 = 一段正文」一致）。 */
function teachBodyOf(flags, name) {
  const usage = BOT_HELP[name].usage;
  const hasBody = flags.body !== undefined;
  const hasFile = flags.file !== undefined;
  if (hasBody && hasFile) {
    dieLocal('正文来源只能给一个：--body "<文本>" 或 --file <路径>（本次两个都给了）\n用法：' + usage);
  }
  if (!hasBody && !hasFile) {
    dieLocal('缺少内容：--body "<文本>"（短句）或 --file <路径>（文件）\n用法：' + usage, {
      code: 'empty_content',
      hint: '一条 = 一段正文。要喂整份文档请批量的 bot-feed，它负责按 ## 小标题切块。',
    });
  }
  if (hasBody) {
    if (flags.body === true) {
      dieLocal('--body 缺少内容（长文请用 --file 文件路径）', {
        code: 'empty_content',
        hint: '--body 的值若以 -- 开头会被参数解析器当成布尔开关，正文会静默丢失，'
          + '所以长文一律走 --file。',
      });
    }
    const s = String(flags.body).trim();
    if (!s) dieLocal('--body 是空的：写点内容再喂', { code: 'empty_content' });
    return { body: s, source_path: '' };
  }
  if (flags.file === true) dieLocal('--file 需要文件路径（例如 --file faq.md）');
  const p = String(flags.file);
  let s;
  try {
    s = fs.readFileSync(p, 'utf8');
  } catch (e) {
    dieLocal('读不到文件：' + p + '（' + e.message + '）', {
      code: 'invalid_file',
      hint: '相对路径以当前工作目录为基准。',
    });
  }
  const body = String(s).replace(/^\uFEFF/, '').trim();
  if (!body) dieLocal('文件是空的：' + p, { code: 'empty_content' });
  return { body, source_path: p };
}

/**
 * 读一个待喂的文件，并包成 `## <文件名去扩展名>` 小节。
 *
 * 为什么必须加这个头：后端按 `## ` 二级标题切块，切出来的块 title 就是这一行。
 * 加上它，用户在 bot-knowledge 里看到的标题是「退款政策」而不是「条目 37」——
 * 这份可读性完全由这里的一行前缀换来，成本几乎为零。
 */
function readFeedFile(file) {
  if (file === true) dieLocal('--file 缺少值：--file <路径>（可重复写多个）');
  const p = String(file);
  let raw;
  try {
    raw = fs.readFileSync(p, 'utf8');
  } catch (e) {
    dieLocal('读不到文件：' + p + '（' + e.message + '）', {
      code: 'invalid_file',
      hint: '相对路径以当前工作目录为基准；路径含空格请整体加引号。',
    });
  }
  const text = String(raw).replace(/^\uFEFF/, '').trim();
  if (!text) dieLocal('文件是空的：' + p, { code: 'empty_content' });
  const base = path.basename(p);
  const title = base.replace(/\.[^.\\/]+$/, '') || base;
  return {
    path: p,
    title,
    chars: text.length,
    section: `## ${title}\n\n${text}`,
  };
}

/** 标题推导：给了就用；没给就取正文第一行（去掉 Markdown 的 # 号），最多 60 字。 */
function deriveTitle(title, body) {
  const t = typeof title === 'string' ? title.trim() : '';
  if (t) return t.slice(0, 120);
  const first = String(body).split(/\r?\n/).map((s) => s.trim()).find((s) => s.length > 0) || '';
  return first.replace(/^#+\s*/, '').trim().slice(0, 60);
}

/** 取后端返回里的计数（缺字段当 0，绝不显示 undefined 让 Agent 误判）。 */
function pickNum(resp, key) {
  const v = resp ? resp[key] : undefined;
  return typeof v === 'number' ? v : 0;
}

/**
 * 每条新命令的中文用法 / 参数 / 示例 / 对应后端接口。
 * `--help` 与出错提示共用这一份，避免「help 里写 A、报错里写 B」。
 */
const BOT_HELP = {
  'bot-list': {
    usage: 'bot-list',
    params: ['（无参数）← 列出全部机器人：id / 用户名 / 昵称 / 启用状态'],
    example: 'node dangerous.mjs bot-list',
    api: 'GET /api/v1/admin/bots',
  },
  'bot-teach': {
    usage: 'bot-teach <机器人> --scope bot|user [--user <用户名>] --kind knowledge|fact|episode'
      + ' (--body "<文本>" | --file <路径>) [--title <标题>]',
    params: [
      '<机器人>：用户名、昵称或数字 id（bot-list 可查）',
      '--scope bot|user：bot=所有人共享的知识；user=某个用户专属的记忆（必填）',
      '--user <用户名>：--scope user 时必填（写用户名，不是昵称）',
      '--kind knowledge|fact|episode：资料 / 事实 / 一段经历（必填）',
      '--body "<文本>"：短句内容；--file <路径>：从文件读（长文用这个）',
      '--title <标题>：缺省取正文第一行',
    ],
    example: 'node dangerous.mjs bot-teach sora --scope user --user chenmo --kind fact '
      + '--body "她叫陈默，在芯片厂做工艺工程师，讨厌被叫全名"',
    api: 'POST /api/v1/admin/bots/{id}/learning',
  },
  'bot-feed': {
    usage: 'bot-feed <机器人> --scope bot|user [--user <用户名>] --kind knowledge|fact|episode'
      + ' --file <路径> [--file <路径> ...] [--dry-run]',
    params: [
      '--file <路径>：可重复写多个，按出现顺序拼接（每个文件前自动加 "## <文件名去扩展名>"）',
      '--dry-run：只让后端算切块与去重，不写库',
      '其余参数同 bot-teach',
    ],
    example: 'node dangerous.mjs bot-feed sora --scope bot --kind knowledge '
      + '--file faq.md --file refund.md --dry-run',
    api: 'POST /api/v1/admin/bots/{id}/learning/import',
  },
  'bot-knowledge': {
    usage: 'bot-knowledge <机器人> [--scope bot|user] [--user <用户名>] [--limit 50] [--offset 0]',
    params: [
      '--scope / --user：过滤；只给 --user 等于 --scope user',
      '--limit 50：一页多少条（1–200）',
      '--offset 0：跳过多少条（翻页用）',
    ],
    example: 'node dangerous.mjs bot-knowledge sora --user chenmo --limit 20',
    api: 'GET /api/v1/admin/bots/{id}/learning',
  },
  'bot-show': {
    usage: 'bot-show <机器人> <条目id>',
    params: ['<条目id>：bot-knowledge / bot-search 返回的 id'],
    example: 'node dangerous.mjs bot-show sora 7',
    api: 'GET /api/v1/admin/bots/{id}/learning/{item_id}',
  },
  'bot-forget': {
    usage: 'bot-forget <机器人> <条目id> [--yes]',
    params: [
      '--yes：真正删除（软删）；不加只打印将删什么，不发 DELETE',
      '软删后不会再被检索到；重新喂同样内容会被去重挡下',
    ],
    example: 'node dangerous.mjs bot-forget sora 7        # 先看要删什么\n'
      + 'node dangerous.mjs bot-forget sora 7 --yes  # 确认删除',
    api: 'DELETE /api/v1/admin/bots/{id}/learning/{item_id}',
  },
  'bot-search': {
    usage: 'bot-search <机器人> --query "<文本>" [--user <用户名>] [--limit 10]',
    params: [
      '--query：一句「用户真实会问的话」，不要堆关键词',
      '--user：只看某个用户的记忆',
      '--limit 10：返回条数（1–50）',
    ],
    example: 'node dangerous.mjs bot-search sora --query "你们的退款要几天？"',
    api: 'POST /api/v1/admin/bots/{id}/learning/search',
  },
  'bot-stats': {
    usage: 'bot-stats <机器人>',
    params: ['（无参数）← 公共条目数 / 用户记忆条目数 / 用户数 / 近 24h 增量'],
    example: 'node dangerous.mjs bot-stats sora',
    api: 'GET /api/v1/admin/bots/{id}/learning/stats',
  },
  'bot-autolearn': {
    usage: 'bot-autolearn <机器人> [--enable | --disable]'
      + ' [--prompt-file <路径> | --prompt-stdin] [--clear-prompt --yes]'
      + ' [--slot 1|2|3|main] [--min-chars 20] [--max-per-turn 3] [--cooldown 300] [--dry-run]',
    params: [
      '（什么开关都不给）← 只读：看当前抽取配置（开关 / 有没有提示词 / 字数 / 槽位 / 三个数值）',
      '--enable / --disable：打开或关闭「每轮对话后自动判断要不要记住点什么」',
      '--prompt-file <路径>：整段覆盖抽取提示词（长文用这个，内容不进命令行）',
      '--prompt-stdin：同上，从标准输入读（管道 / 粘贴用）',
      '--clear-prompt --yes：清空提示词（服务端会同时把开关关掉）；不加 --yes 只打印不执行',
      '--slot 1|2|3：抽取用哪个模型槽位；--slot main = 复用回话的主槽（发 slot:null）',
      '--min-chars 20：一段对话短于这个字数就不抽（1–2000）',
      '--max-per-turn 3：单轮最多落几条（1–20）',
      '--cooldown 300：同一会话两次抽取的最小间隔秒数（0–86400）',
      '--dry-run：只打印将要 PUT 的 body，一个写请求都不发',
      '不接受 --prompt "<文本>"：命令行参数会进 shell 历史与进程列表；提示词只走 --prompt-file / --prompt-stdin',
    ],
    example: 'node dangerous.mjs bot-autolearn sora --prompt-file extract-prompt.md\n'
      + 'node dangerous.mjs bot-autolearn sora --enable\n'
      + 'node dangerous.mjs bot-autolearn sora          # 只读：看当前配置',
    api: 'GET/PUT /api/v1/admin/bots/{id}/extract',
  },
};

/** `<命令> --help`：打印中文用法并退出 0（不联网、不需要 token）。 */
function wantHelp(flags, name) {
  if (!flags.help) return false;
  const h = BOT_HELP[name];
  out({
    ok: true,
    command: name,
    usage: h.usage,
    params: h.params,
    example: h.example,
    api: h.api,
    note: '这组命令需要管理员 token；<机器人> 可写用户名、昵称或数字 id。',
  });
  return true;
}

/** bot-list：列机器人（id / 用户名 / 昵称 / 启用状态）。 */
async function cmdBotList(flags) {
  if (wantHelp(flags, 'bot-list')) return;
  const bots = botListOf(await passLearn('GET', '/admin/bots', undefined, { retries: 4 }));
  out({
    ok: true,
    total: bots.length,
    bots: bots.map((b) => ({
      id: b.id === undefined ? null : Number(b.id),
      username: b.username || '',
      nickname: b.nickname || '',
      is_bot: b.is_bot === undefined ? null : !!b.is_bot,
      enabled: b.enabled === undefined ? null : !!b.enabled,
    })),
    hint: bots.length
      ? '拿 id 或用户名去 bot-teach / bot-feed；想先看它已经知道什么用 bot-knowledge。'
      : '这台服务器上还没有机器人账号：先在管理端创建机器人。',
  });
}

/** bot-teach：写单条（scope=user 时必须有 --user，本地先拦）。 */
async function cmdBotTeach(flags, pos) {
  if (wantHelp(flags, 'bot-teach')) return;
  const name = 'bot-teach';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  // 顺序：先把本地参数全查完（不联网），再解析机器人。
  const target = learnTarget(flags, name);
  const { body, source_path: sourcePath } = teachBodyOf(flags, name);
  const title = deriveTitle(flags.title, body);
  const bot = await resolveBot(ref);

  const payload = {
    scope: target.scope,
    owner_username: target.owner,
    kind: target.kind,
    title,
    body,
    source: 'cli',
  };
  const resp = await passLearn('POST', `/admin/bots/${bot.id}/learning`, payload, {
    extra: { bot: botRef(bot) },
  });

  const deduped = !!(resp && resp.deduped === true);
  const itemId = resp && resp.id !== undefined ? resp.id : null;
  const label = botLabel(bot);
  const searchExample = `bot-search ${label} --query "<用户真实会问的一句话>"`
    + (target.owner ? ` --user ${target.owner}` : '');
  out({
    ok: true,
    bot: botRef(bot),
    id: itemId,
    deduped,
    scope: target.scope,
    owner_username: target.owner,
    kind: target.kind,
    title,
    chars: body.length,
    source: 'cli',
    source_path: sourcePath,
    message: deduped
      ? '这条内容已经存在（deduped=true，后端没有重复写入）。用 bot-knowledge 查 id，或 bot-show 看正文。'
      : '已写入。',
    next_step: deduped
      ? `bot-knowledge ${label} --limit 20 找到那条的 id，确认内容对不对；要改就先 bot-forget 再重喂。`
      : `立刻验证能不能召回：${searchExample} —— 命中里必须出现 id=${itemId === null ? '<本条>' : itemId}。`,
  });
}

/** bot-feed：多文件按序拼成 `## 文件名` 分节后交给后端切块（--dry-run 只预算）。 */
async function cmdBotFeed(flags, pos, multi) {
  if (wantHelp(flags, 'bot-feed')) return;
  const name = 'bot-feed';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  const target = learnTarget(flags, name);
  const files = listFlag(flags, multi, 'file');
  if (!files.length) {
    dieLocal('缺少 --file：至少要给一个文件（可重复写多个，按顺序拼接）\n用法：'
      + BOT_HELP[name].usage, {
      code: 'missing_file',
      hint: '一个文件 = 一个 "## 文件名" 小节。短内容不必用 bot-feed，bot-teach --body 就够。',
    });
  }
  // 先把文件全读进内存（本地失败不发请求），再拼。顺序就是用户写的顺序。
  const parts = files.map((f) => readFeedFile(f));
  const text = parts.map((p) => p.section).join('\n\n') + '\n';
  const dryRun = truthyFlag(flags['dry-run']);

  const bot = await resolveBot(ref);
  const resp = await passLearn('POST', `/admin/bots/${bot.id}/learning/import`, {
    scope: target.scope,
    owner_username: target.owner,
    kind: target.kind,
    text,
    dry_run: dryRun,
    // source 恒为 cli：本命令是「命令行/Agent 喂数据」的唯一入口。
    // 不传的话服务端缺省落 admin，管理端就分不出「我在后台导入的」
    // 与「Agent 通过 skill 喂的」—— 而后者正是这套 CLI 存在的理由
    // （运营方要看得出哪些是自动化灌进去的，才敢判断要不要清理）。
    source: 'cli',
  }, { extra: { bot: botRef(bot) } });

  const preview = Array.isArray(resp && resp.preview) ? resp.preview.slice(0, 10) : [];
  const label = botLabel(bot);
  const chunks = pickNum(resp, 'chunks');
  const added = pickNum(resp, 'added');
  const duplicates = pickNum(resp, 'duplicates');
  const tooLong = pickNum(resp, 'too_long');
  out({
    ok: true,
    mode: dryRun ? 'dry-run' : 'import',
    bot: botRef(bot),
    scope: target.scope,
    owner_username: target.owner,
    kind: target.kind,
    files: parts.map((p) => ({ path: p.path, title: p.title, chars: p.chars })),
    // 回显与 bot-teach 对称：让调用方知道这批条目在管理端会显示成「命令行」，
    // 而不是「后台导入」—— 两者在界面上是不同的标签，运营方据此判断来源。
    source: 'cli',
    text_chars: text.length,
    chunks,
    added,
    duplicates,
    too_long: tooLong,
    preview,
    message: dryRun
      ? `dry-run：后端会切成 ${chunks} 块，其中新增 ${added} 条、去重 ${duplicates} 条、超长 ${tooLong} 条。没有写库。`
      : `导入完成：切 ${chunks} 块，新增 ${added} 条、去重 ${duplicates} 条、超长 ${tooLong} 条。`,
    next_step: dryRun
      ? (tooLong > 0
        ? '有超长块：用 "## 小标题" 把它再分节（单块 200–800 字最容易被召回），或拆成更小的文件。'
        : '预算看着合理就去掉 --dry-run 再跑一次（真正写库）。')
      : `必须验证：bot-search ${label} --query "<用户真实会问的一句话>"`
        + `${target.owner ? ` --user ${target.owner}` : ''} —— 命中里必须出现刚喂的那些条目。`,
  });
}

/** bot-knowledge：列条目（拿 id 去 bot-show / bot-forget）。 */
async function cmdBotKnowledge(flags, pos) {
  if (wantHelp(flags, 'bot-knowledge')) return;
  const name = 'bot-knowledge';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  const filter = learnFilter(flags, name);
  const limit = clampInt(flags.limit, 50, 1, 200, '--limit');
  const offset = clampInt(flags.offset, 0, 0, 1000000, '--offset');
  const bot = await resolveBot(ref);

  const q = new URLSearchParams();
  if (filter.scope) q.set('scope', filter.scope);
  if (filter.owner) q.set('owner_username', filter.owner);
  q.set('limit', String(limit));
  q.set('offset', String(offset));

  const resp = await passLearn('GET', `/admin/bots/${bot.id}/learning?${q.toString()}`, undefined, {
    extra: { bot: botRef(bot) },
  });
  const items = Array.isArray(resp && resp.items) ? resp.items : [];
  const total = resp && typeof resp.total === 'number' ? resp.total : items.length;
  out({
    ok: true,
    bot: botRef(bot),
    filters: {
      scope: filter.scope || '',
      owner_username: filter.owner,
      limit,
      offset,
    },
    total,
    count: items.length,
    items,
    hint: items.length
      ? '看正文用 bot-show <机器人> <id>；删掉用 bot-forget <机器人> <id> --yes。'
      : '没有符合条件的条目：可能还没喂，或者 scope/--user 写错了。',
  });
}

/** bot-show：看单条正文。 */
async function cmdBotShow(flags, pos) {
  if (wantHelp(flags, 'bot-show')) return;
  const name = 'bot-show';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  const itemId = needArg(pos, 1, BOT_HELP[name].usage);
  const bot = await resolveBot(ref);
  const detail = await passLearn(
    'GET',
    `/admin/bots/${bot.id}/learning/${encodeURIComponent(itemId)}`,
    undefined,
    { extra: { bot: botRef(bot) } },
  );
  // 后端可能返回 {item:{...}} 也可能裸对象，两种都吃。
  const item = detail && detail.item && typeof detail.item === 'object' ? detail.item : detail;
  out({
    ok: true,
    bot: botRef(bot),
    item: item || {},
    chars: item && typeof item.body === 'string' ? item.body.length : 0,
  });
}

/**
 * bot-forget：软删。
 *
 * 不加 --yes 时**绝不发 DELETE**：先 GET 详情把「将删什么」打出来。
 * 这条设计来自一次真实的误删风险：id 是数字，用户极易把 7 和 17 看错，
 * 而软删之后重新喂同样内容会被去重挡下（还得先确认真的没了）。
 */
async function cmdBotForget(flags, pos) {
  if (wantHelp(flags, 'bot-forget')) return;
  const name = 'bot-forget';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  const itemId = needArg(pos, 1, BOT_HELP[name].usage);
  const yes = truthyFlag(flags.yes);
  const bot = await resolveBot(ref);
  const label = botLabel(bot);
  const detailPath = `/admin/bots/${bot.id}/learning/${encodeURIComponent(itemId)}`;

  const detail = await passLearn('GET', detailPath, undefined, { extra: { bot: botRef(bot) } });
  const item = detail && detail.item && typeof detail.item === 'object' ? detail.item : (detail || {});
  const summary = {
    id: item.id === undefined ? itemId : item.id,
    scope: item.scope || '',
    owner: item.owner || item.owner_username || '',
    kind: item.kind || '',
    title: item.title || '',
    chars: item.chars === undefined
      ? (typeof item.body === 'string' ? item.body.length : 0)
      : Number(item.chars),
    created_at: item.created_at || '',
    last_used_at: item.last_used_at || '',
    excerpt: typeof item.body === 'string' ? item.body.replace(/\s+/g, ' ').slice(0, 80) : '',
  };

  if (!yes) {
    out({
      ok: true,
      dry_run: true,
      bot: botRef(bot),
      item_id: itemId,
      would_delete: summary,
      message: `将删除这条（软删，不会再被检索到）：${summary.title || '(无标题)'}`,
      next_step: `确认无误后加 --yes 才真正删除：bot-forget ${label} ${itemId} --yes`,
      hint: '这是防误删：id 是数字，7 和 17 很容易看错。软删后重新喂同样内容会被去重挡下。',
    });
    return;
  }

  const del = await passLearn('DELETE', detailPath, undefined, {
    extra: { bot: botRef(bot) },
    absentOK: true,
  });
  if (del && del.absent) {
    // 前面 GET 明明看到了这条，DELETE 却回 404 —— 只能是「在这次 DELETE 之前它没了」。
    // 最常见的来源是 api() 因为隧道丢响应重发了一次，第一发已经删成功。
    // 报成功并说明原因：否则一次真实的成功删除会以「不存在」结束，调用方会去重试或误判。
    out({
      ok: true,
      deleted: true,
      mode: 'soft-delete',
      already_absent: true,
      bot: botRef(bot),
      item_id: itemId,
      deleted_item: summary,
      message: '这条在删除时已经处于已删除状态（多半是上一次请求已经生效、只是响应丢了）。不需要再删。',
      next_step: `要确认：bot-knowledge ${label} 里不会再出现 ${itemId}。`,
    });
    return;
  }
  out({
    ok: true,
    deleted: true,
    mode: 'soft-delete',
    bot: botRef(bot),
    item_id: itemId,
    deleted_item: summary,
    next_step: `要改内容：bot-teach ${label} ... 重新写一条（旧条已软删，不会被召回）。`,
  });
}

/** bot-search：试检索（喂完必须跑，命中里要能看到刚喂的那条）。 */
async function cmdBotSearch(flags, pos) {
  if (wantHelp(flags, 'bot-search')) return;
  const name = 'bot-search';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);

  if (flags.query === undefined) {
    dieLocal('缺少 --query：给一句「用户真实会问的话」，不要堆关键词\n用法：'
      + BOT_HELP[name].usage, {
      code: 'missing_query',
      hint: '验收标准是「这句话能不能召回刚喂的条目」，所以问句要比关键词更接近真实场景。',
    });
  }
  if (flags.query === true) dieLocal('--query 缺少值（--query 后面要紧跟一个问题，整体加引号）');
  const query = String(flags.query).trim();
  if (!query) dieLocal('--query 是空的：写一句用户真会问的话', { code: 'missing_query' });

  let owner = '';
  if (flags.user === true) dieLocal('--user 缺少值：需要用户名（不是昵称），例如 --user chenmo');
  if (typeof flags.user === 'string') owner = flags.user.trim();
  const limit = clampInt(flags.limit, 10, 1, 50, '--limit');

  const bot = await resolveBot(ref);
  const resp = await passLearn('POST', `/admin/bots/${bot.id}/learning/search`, {
    query,
    owner_username: owner,
    limit,
  }, { extra: { bot: botRef(bot) } });

  const hits = Array.isArray(resp && resp.hits) ? resp.hits : [];
  const hitIds = hits.map((h) => (h && h.id !== undefined ? h.id : null));
  out({
    ok: true,
    bot: botRef(bot),
    query,
    owner_username: owner,
    limit,
    count: hits.length,
    hit_ids: hitIds,
    hits,
    verdict_hint: hits.length
      ? '命中里必须出现刚刚喂的那条 id。没出现就是没喂对：多半是 scope/--user 填错，或内容太泛。'
      : '一条都没命中：先 bot-knowledge 看条目在不在，再换一句更贴近原文的问句重试。',
  });
}

/** bot-stats：条目数 / 用户数 / 近 24h 增量。 */
async function cmdBotStats(flags, pos) {
  if (wantHelp(flags, 'bot-stats')) return;
  const name = 'bot-stats';
  const ref = needArg(pos, 0, BOT_HELP[name].usage);
  const bot = await resolveBot(ref);
  const resp = await passLearn('GET', `/admin/bots/${bot.id}/learning/stats`, undefined, {
    extra: { bot: botRef(bot) },
  });
  out({
    ok: true,
    bot: botRef(bot),
    stats: {
      bot_items: pickNum(resp, 'bot_items'),
      user_items: pickNum(resp, 'user_items'),
      users: pickNum(resp, 'users'),
      last_24h: pickNum(resp, 'last_24h'),
    },
    hint: 'public 条目对所有人生效；user 条目只对 owner 对应的那个人生效，两边都数是正常的。',
  });
}

// ── 对话自动抽取（v0.52.0）────────────────────────────────────────────
//
// 服务端只有两条接口（server/internal/httpapi/bot_extract.go）：
//   GET /api/v1/admin/bots/{id}/extract   读配置，**绝不返回提示词正文**
//   PUT /api/v1/admin/bots/{id}/extract   改配置，全字段指针语义（键缺失 = 不改这一项）
// 下面每条纪律都对着服务端的一处硬约束，改动之前先读那一页。

/**
 * 提示词长度上限，与服务端逐字对齐：
 *   server/internal/bot/extract/types.go  MaxPromptChars = 8000（与 0042 的 CHECK 同值）
 *
 * 为什么在本地先拦：服务端超长只回一句「抽取配置不合法」（extract_invalid），
 * 运营方既不知道现在多少字、也不知道上限多少，只能反复试。这里把两个数字都报出来。
 */
const MAX_PROMPT_CHARS = 8000;

/**
 * 抽取配置的七个字段（白名单）。
 *
 * GET 与 PUT 的响应是同一个视图（extractSettingsView），所以共用这一个归一化：
 * 少一个字段会让 Agent 把 undefined 当成 false；多一个字段就是泄漏面的扩大。
 */
function extractSettingsOf(resp) {
  const r = resp && typeof resp === 'object' ? resp : {};
  return {
    enabled: r.enabled === undefined ? false : !!r.enabled,
    has_prompt: r.has_prompt === undefined ? false : !!r.has_prompt,
    prompt_chars: pickNum(r, 'prompt_chars'),
    // slot=null 表示「复用回话的主槽」，不是「没配置」：null 要原样留着，别写成 0。
    slot: typeof r.slot === 'number' ? r.slot : null,
    min_chars: pickNum(r, 'min_chars'),
    max_per_turn: pickNum(r, 'max_per_turn'),
    cooldown_sec: pickNum(r, 'cooldown_sec'),
  };
}

/** 两版配置的差异 → 字段名数组（输出的 changed 只报真的变了的，不报「我发过这个键」）。 */
function extractDiff(before, after) {
  const changed = [];
  if (before.enabled !== after.enabled) changed.push('enabled');
  // 提示词没有正文可比，只能比「有没有」与「多少字」—— 恰好也是服务端唯一透出的两项。
  if (before.has_prompt !== after.has_prompt || before.prompt_chars !== after.prompt_chars) {
    changed.push('prompt');
  }
  if (before.slot !== after.slot) changed.push('slot');
  for (const k of ['min_chars', 'max_per_turn', 'cooldown_sec']) {
    if (before[k] !== after[k]) changed.push(k);
  }
  return changed;
}

/**
 * 按 PUT body 推演「改完之后会是什么样」，给 --dry-run 用（一个请求都不发就能算 changed）。
 *
 * 清空提示词（prompt:""）必须**同时**把 enabled 推成 false：服务端就是这么做的
 * （extract/store.go 的 Upsert —— 「半死状态不允许存在」）。推演必须逐字照抄，
 * 否则 dry-run 说「enabled 不变」、真跑却变了，比不推演更坏。
 */
function projectExtract(before, body) {
  const p = { ...before };
  if (body.enabled !== undefined) p.enabled = body.enabled;
  if (body.prompt !== undefined) {
    if (body.prompt === '') {
      p.has_prompt = false;
      p.prompt_chars = 0;
      p.enabled = false;
    } else {
      p.has_prompt = true;
      p.prompt_chars = body.prompt.length;
    }
  }
  if (Object.prototype.hasOwnProperty.call(body, 'slot')) p.slot = body.slot;
  for (const k of ['min_chars', 'max_per_turn', 'cooldown_sec']) {
    if (body[k] !== undefined) p[k] = body[k];
  }
  return p;
}

/**
 * 提示词来源：只认 --prompt-file 与 --prompt-stdin。
 *
 * 🔴 为什么没有 `--prompt "<文本>"`：命令行参数会同时留在 shell history 与进程列表
 * （`ps` 对同机任何用户可见）里，而提示词是运营方喂进模型的产品文案 ——
 * 泄漏一次就等于公开一次，且事后收不回来。给一条明确的出路，比默默接受更好。
 *
 * 🔴 空内容一律拦下（不当作清空）：服务端把 prompt:"" 当「清空并关掉开关」，
 * 若容忍空文件，一次误操作就会把线上的提示词删掉。
 */
async function autolearnPromptOf(flags, usage, clear) {
  if (flags.prompt !== undefined) {
    dieLocal('不接受 --prompt "<文本>"：它会进 shell 历史与进程列表，等于把提示词公开\n用法：' + usage, {
      code: 'bad_request',
      hint: '把提示词存成文件再引用：--prompt-file <路径>（或用管道 --prompt-stdin）。',
    });
  }
  const hasFile = flags['prompt-file'] !== undefined;
  const hasStdin = flags['prompt-stdin'] !== undefined;
  if (hasFile && hasStdin) {
    dieLocal('提示词来源只能给一个：--prompt-file <路径> 或 --prompt-stdin（本次两个都给了）\n用法：' + usage);
  }
  if (clear && (hasFile || hasStdin)) {
    dieLocal('--clear-prompt 与给提示词是反着的两件事：要清空就别同时写新的', {
      code: 'bad_request',
      hint: '换提示词直接用 --prompt-file 覆盖即可，不需要先清空。',
    });
  }
  if (!hasFile && !hasStdin) return { given: false, text: '', source: '' };

  let text;
  let source;
  if (hasStdin) {
    text = await readAllStdin();
    source = 'stdin';
  } else {
    if (flags['prompt-file'] === true) {
      dieLocal('--prompt-file 缺少值：给文件路径（例如 --prompt-file extract.md）');
    }
    const p = String(flags['prompt-file']);
    let raw;
    try {
      raw = fs.readFileSync(p, 'utf8');
    } catch (e) {
      dieLocal('读不到提示词文件：' + p + '（' + e.message + '）', {
        code: 'invalid_file',
        hint: '相对路径以当前工作目录为基准；路径含空格请整体加引号。',
      });
    }
    text = String(raw).replace(/^\uFEFF/, '').trim();
    source = p;
  }
  if (!text) {
    dieLocal('提示词是空的（' + source + '）：空内容在服务端等于「清空提示词并关掉开关」', {
      code: 'empty_content',
      hint: '确实要清空请用 --clear-prompt --yes；要生效就先把提示词写进文件。',
    });
  }
  if (text.length > MAX_PROMPT_CHARS) {
    dieLocal(`提示词太长：${text.length} 字，上限 ${MAX_PROMPT_CHARS} 字`, {
      code: 'extract_invalid',
      hint: `服务端上限就是 ${MAX_PROMPT_CHARS} 字（extract.MaxPromptChars），超了必回 400；本地先拦省一次往返。`,
    });
  }
  return { given: true, text, source };
}

/**
 * --slot 的三态：不写键 = 不动；--slot main = 复用主槽（发 slot:null）；--slot 1|2|3 = 指定槽位。
 *
 * 为什么 main 要翻成 null 而不是「干脆不发这个键」：服务端靠「键是否出现」区分这两件事
 * （bot_extract.go 的 slotField 就是为这个三态写的），少发一个键，运营方想切回主槽
 * 就永远切不回去，而且不会报错。
 */
function autolearnSlotOf(flags, usage) {
  if (flags.slot === undefined) return { present: false, value: null };
  if (flags.slot === true) {
    dieLocal('--slot 缺少值：给 1–3 的槽位号，或 main（复用回话的主槽）\n用法：' + usage);
  }
  const s = String(flags.slot).trim().toLowerCase();
  if (s === 'main') return { present: true, value: null };
  // 范围在本地判：服务端 ErrRange 只回一句 extract_invalid，看不出是哪个字段越界。
  const n = clampInt(flags.slot, 1, 1, 3, '--slot');
  return { present: true, value: n };
}

/**
 * bot-autolearn：配置「机器人从对话里自动抽取记忆」（v0.52.0）。
 *
 * 与 bot-teach 的分工：bot-teach 是**人**告诉它记什么（同步、可预期）；
 * 本命令只是**打开另一条通路** —— 每轮对话后机器人自己判断有没有值得长期记住的事，
 * 有就写进同一个记忆库。提示词由运营方写，程序里没有任何内置提示词。
 *
 * 执行顺序刻意是「本地全查完 → 需要时才 GET → 只发一个 PUT」：
 * 参数写错、缺 --yes、范围越界都在联网之前退出，一次请求都不白发。
 */
async function cmdBotAutolearn(flags, pos) {
  const name = 'bot-autolearn';
  if (wantHelp(flags, name)) return;
  const usage = BOT_HELP[name].usage;
  const ref = needArg(pos, 0, usage);

  // ── ① 本地参数全查完（这一段绝不联网）──
  const enable = truthyFlag(flags.enable);
  const disable = truthyFlag(flags.disable);
  if (enable && disable) {
    dieLocal('--enable 与 --disable 只能选一个\n用法：' + usage, { code: 'bad_request' });
  }
  const clear = truthyFlag(flags['clear-prompt']);
  const yes = truthyFlag(flags.yes);
  const dryRun = truthyFlag(flags['dry-run']);
  if (clear && enable) {
    // 服务端清空提示词时会强制把 enabled 落成 false：两个参数一起写必然是「刚开就被关」。
    dieLocal('--clear-prompt 会同时把开关关掉，不能和 --enable 一起用', {
      code: 'bad_request',
      hint: '换提示词：--prompt-file（覆盖即生效）；真要停用：--disable。',
    });
  }
  const prompt = await autolearnPromptOf(flags, usage, clear);
  // 三个数值与槽位都在本机夹范围（服务端判定的地方是 extract.Store.Upsert）。
  const cooldown = clampInt(flags.cooldown, 300, 0, 86400, '--cooldown');
  const maxPerTurn = clampInt(flags['max-per-turn'], 3, 1, 20, '--max-per-turn');
  const minChars = clampInt(flags['min-chars'], 20, 1, 2000, '--min-chars');
  const slot = autolearnSlotOf(flags, usage);

  // ── ② 清空是唯一不可逆的动作：没有 --yes 就只打印，然后直接返回 ──
  // 为什么必须比联网更早：这段一旦往后挪，未登录环境会先撞 unauthorized，
  // 用户看到的是「没权限」而不是「你还没确认」—— 与 bot-forget 的 --yes 同一条纪律。
  if (clear && !yes) {
    out({
      ok: true,
      dry_run: true,
      blocked: 'needs_yes',
      bot_arg: String(ref),
      would_clear_prompt: true,
      message: '将清空提示词，并把开关关掉（服务端在同一次写入里落 enabled=false）。'
        + '提示词是加密存的，清掉之后原文就没了，只能重写。没有发任何请求。',
      next_step: `确认要清空再加 --yes：bot-autolearn ${String(ref)} --clear-prompt --yes`,
      hint: '这是防误清：只是想换一份提示词，直接用 --prompt-file 覆盖，不必先清空。',
    });
    return;
  }

  // ── ③ 解析机器人 + 读当前配置（GET 无副作用；--enable 的预检要用 has_prompt）──
  const bot = await resolveBot(ref);
  const label = botLabel(bot);
  const p = `/admin/bots/${bot.id}/extract`;
  const before = extractSettingsOf(await passLearn('GET', p, undefined, { extra: { bot: botRef(bot) } }));

  // ── ④ 组装 body：键的顺序照服务端文档，且「键不出现 = 不改这一项」──
  const body = {};
  if (enable) body.enabled = true;
  if (disable) body.enabled = false;
  if (prompt.given) body.prompt = prompt.text;
  if (clear) body.prompt = ''; // 空串 = 清空；服务端同时关开关（store.go 的 Upsert）
  if (slot.present) body.slot = slot.value; // null 也要发：不发就等于「别动」
  if (flags['min-chars'] !== undefined) body.min_chars = minChars;
  if (flags['max-per-turn'] !== undefined) body.max_per_turn = maxPerTurn;
  if (flags.cooldown !== undefined) body.cooldown_sec = cooldown;
  const keys = Object.keys(body);

  // ── ⑤ 本地预检：别发一次注定 400 的请求 ──
  // 服务端 prompt_required 的条件是「最终 enabled=true 且最终没有提示词」，
  // 所以「本次没给提示词」还要叠加 GET 回来的 has_prompt 才算数。
  const promptRequired = body.enabled === true && body.prompt === undefined && !before.has_prompt;

  // 只读：一个开关都没给。
  if (!keys.length) {
    out({
      ok: true,
      mode: 'read',
      bot: botRef(bot),
      changed: [],
      settings: before,
      message: before.enabled
        ? `自动抽取已开启：每轮对话后它会自己判断要不要记点什么（提示词 ${before.prompt_chars} 字）。`
        : '自动抽取现在是关的：它不会从对话里自己记任何东西（已经喂进去的条目不受影响）。',
      next_step: before.has_prompt
        ? (before.enabled
          ? `等下一轮对话结束后跑 bot-stats ${label}，看 last_24h 有没有涨；`
            + `新增条目用 bot-knowledge ${label} --limit 20 找 id，再 bot-show 看正文。`
          : `提示词已经在（${before.prompt_chars} 字），直接开：bot-autolearn ${label} --enable`)
        : `还没有提示词，开之前必须先给：bot-autolearn ${label} --prompt-file <提示词.md>`,
    });
    return;
  }

  if (dryRun) {
    // 🔴 dry-run 一个写请求都不发（这条 GET 只用来算「会变成什么样」）。
    const projected = projectExtract(before, body);
    // 提示词正文按纪律不出现在任何输出里，包括这里的 body —— 非空时只留字数占位。
    // 其余键原样序列化：键的顺序与「哪些键没出现」是这个命令唯一能离线核对的抓手。
    // 清空时保留字面量 ""：空串不含任何信息，照原样打出反而最清楚。
    const shown = { ...body };
    const redacted = typeof shown.prompt === 'string' && shown.prompt !== '';
    if (redacted) shown.prompt = `<省略：${body.prompt.length} 字，正文不回显>`;
    out({
      ok: true,
      mode: 'dry-run',
      dry_run: true,
      bot: botRef(bot),
      api: 'PUT /api/v1/admin/bots/{id}/extract',
      body_json: JSON.stringify(shown),
      body_keys: keys,
      prompt_source: prompt.source,
      would_fail: promptRequired ? 'prompt_required' : '',
      current: before,
      changed: extractDiff(before, projected),
      settings: projected,
      message: 'dry-run：没有发任何写请求。上面 body_json 里的键与顺序就是要 PUT 的原文，'
        + '没出现的键表示「这一项不改」'
        + (redacted ? '；提示词正文按纪律不打印（只留占位）' : '') + '。',
      next_step: promptRequired
        ? `这个 body 会被服务端拒（prompt_required）：先 bot-autolearn ${label} --prompt-file <提示词.md>。`
        : '看着没问题就去掉 --dry-run 再跑一次（真写）。',
    });
    return;
  }

  if (promptRequired) {
    dieLocal('启用前必须先给提示词：服务端会回 prompt_required（400），本地先拦下', {
      code: 'prompt_required',
      hint: `先把提示词写成文件再开：bot-autolearn ${label} --prompt-file <提示词.md>`
        + `（也可以一条命令里一起给：--prompt-file <提示词.md> --enable）。`,
    });
  }

  // ── ⑥ 一个 PUT 收尾 ──
  // 只发这一个写请求：不为了「先读后写」再补一条（读已经在 ③ 做过）。
  // PUT 写的是绝对值而非增量，所以 api() 对 5xx 的自动重试是安全的。
  // settings 直接取 PUT 的响应：它与 GET 是同一个白名单视图（extractSettingsView），
  // 再补一次 GET 换不到新信息，反而可能在写成功之后失败、把一次成功报成失败。
  const after = extractSettingsOf(await passLearn('PUT', p, body, { extra: { bot: botRef(bot) } }));
  const changed = extractDiff(before, after);

  let message;
  if (!changed.length) {
    message = '服务端的配置与改之前一模一样（这些值本来就等于你要设的），本次没有产生实际改动。';
  } else if (after.enabled) {
    message = `已开启：每轮对话结束后会异步判断要不要记点什么`
      + `（提示词 ${after.prompt_chars} 字，单轮最多 ${after.max_per_turn} 条）。`;
  } else if (!after.has_prompt) {
    message = '提示词已清空，开关同时被服务端关掉了（不允许「开着但没有提示词」的半死状态）。';
  } else {
    message = '已关闭：不会再从对话里自动记东西；已存的条目不受影响，bot-search 照常能召回。';
  }

  let nextStep;
  if (after.enabled) {
    // 唯一能证明「真的在抽」的证据是近 24h 增量，所以必须把人指到那一步。
    nextStep = `等下一轮对话结束后跑 bot-stats ${label}，看 last_24h 有没有涨；`
      + `新增的条目用 bot-knowledge ${label} --limit 20 找 id，再 bot-show 看正文。`;
  } else if (after.has_prompt) {
    nextStep = `提示词在、开关关着：要开就 bot-autolearn ${label} --enable。`;
  } else {
    nextStep = `现在没有提示词：先 bot-autolearn ${label} --prompt-file <提示词.md>，再 --enable。`;
  }

  out({
    ok: true,
    mode: 'update',
    bot: botRef(bot),
    changed,
    settings: after,
    prompt_source: prompt.source,
    message,
    next_step: nextStep,
  });
}

function cmdHelp() {
  out({
    ok: true,
    skill: 'dangerous-im',
    usage: `node ${SCRIPT} <命令> [参数]`,
    账号: [
      'configure <服务器地址>',
      'bootstrap <用户名> --nickname <昵称> --password-stdin [--wait 600]  ← 一步申请+等批准+登录',
      'apply <用户名> --nickname <昵称> --note <申请留言> --password-stdin',
      'login <用户名> --password-stdin',
      'logout | whoami | status | selftest | profiles',
    ],
    好友: ['search <关键词>', 'friend-add <id> [--note 备注]', 'friend-requests', 'friend-accept <id>', 'friends'],
    群聊: ['rooms', 'room-create <群名>', 'invitations', 'invite-accept <id>', 'room-invite <群id> <账号id...>'],
    消息: [
      'inbox                     ← 查未读并以 HTTP 为权威拉新消息（主命令）',
      'history <会话键> [--limit 20]',
      'reply <会话键> <文本>      ← 自动判私聊/群聊、发送、标记已读',
      'send --peer <id> <文本> / send --room <id> <文本>',
      'mark-read <会话键> [0]      ← 0=标到当前最新（API 不暴露数字消息 id）',
    ],
    朋友圈: [
      'moment-post [文本] [--image 图1 --image 图2] [--blob blob_x] [--private]  ← 发动态，最多 9 图',
      'moments [--author <账号id>] [--limit 20] [--cursor <next_cursor>]',
      'moment-like <动态id>            ← 再点一次就是取消',
      'moment-comment <动态id> <文本>',
      'moment-delete <动态id> | moment-comment-delete <动态id> <评论id>',
    ],
    公众号: [
      'article-post --title <标题> --body-file 文章.md [--summary 摘要] [--cover 封面.jpg] [--image 插图.jpg] [--publish]',
      '                           ← 不加 --publish 就存草稿；最多 30 图；正文支持 Markdown',
      'articles [--mine] [--limit 20] [--before <游标>]  |  article-view <文章id>',
      'article-edit <文章id>（参数同 article-post，整体覆盖）| article-delete <文章id>',
      'article-like <文章id>  |  article-comments <文章id>  |  article-comment <文章id> <文本>',
      'article-comment-delete <文章id> <评论id>  |  article-takedown / article-restore <文章id>（仅管理员）',
    ],
    资料与图片: [
      'profile-set --nickname <昵称> [--gender 0|1|2] [--clear-gender]  |  avatar-set --image 头像.jpg',
      'image-upload --scope moment|article --image 图1 [--image 图2]   ← 先传图拿 blob_id',
      'image-save <blob_id> <本地路径> [--force]   ← 把动态/文章里的图存到本地看',
    ],
    实时守护: ['watch（常驻，交给 launchd 托管）', 'watch-status'],
    给机器人喂数据: [
      'bot-list                    ← 列机器人：id 用户名 昵称 启用状态',
      'bot-teach <bot> --scope bot|user [--user <用户名>] --kind knowledge|fact|episode',
      '          (--body "<文本>" | --file <路径>) [--title <标题>]   ← 单条写入',
      'bot-feed  <bot> --scope bot|user [--user <用户名>] --kind knowledge|fact|episode',
      '          --file <路径> [--file <路径> ...] [--dry-run]        ← 批量：多文件按序拼接后切块',
      'bot-knowledge <bot> [--scope bot|user] [--user <用户名>] [--limit 50] [--offset 0]',
      'bot-show  <bot> <条目id>          ← 看正文',
      'bot-forget <bot> <条目id> [--yes] ← 软删；不加 --yes 只打印将删什么',
      'bot-search <bot> --query "<用户真实会问的一句话>" [--user <用户名>] [--limit 10]',
      'bot-stats <bot>                   ← 条目数 / 用户数 / 近 24h 增量',
      'bot-autolearn <bot> [--enable|--disable] [--prompt-file <路径>|--prompt-stdin]',
      '          [--clear-prompt --yes] [--slot 1|2|3|main] [--min-chars 20] [--max-per-turn 3]',
      '          [--cooldown 300] [--dry-run]   ← 让它自己从对话里自动抽记忆（提示词必填）',
      '  ↑ <bot> 可写用户名、昵称或数字 id；每条命令后加 --help 看中文用法',
    ],
    约定: [
      '密码只走 --password-stdin 或 DANGEROUS_AI_PASSWORD，绝不落盘、绝不打印。',
      '--profile <名> 或 DANGEROUS_AI_PROFILE=<名>：多空间独立身份（独立 token/spool/守护）。',
      '会话键格式 r:<群id> / d:<小id>:<大id>。',
      '所有输出均为 JSON；失败时 {ok:false,error:{...}} 且退出码 1。',
      '未登录也能执行 help：本命令不联网，不需要 token。',
      '朋友圈图片与文章图片是两套桶，blob_id 不能混用（混用报 403 blob_not_owned）。',
      '--image / --blob 可以重复写，也可以逗号分隔；顺序固定为「先 --blob 后 --image」。',
      '长正文必须用 --body-file / --body-stdin：值以 -- 开头会被当成布尔开关（Markdown 的 --- 就是）。',
      '喂数据那 9 条（bot-*）需要管理员 token；--scope user 必须配 --user，否则存成公共条目还不会报错。',
      '喂完必须 bot-search 验一遍：命中里没有刚喂的那条，就是没喂对（多半 scope/--user 填错）。',
    ],
  });
}

// ── 入口 ────────────────────────────────────────────────────────────────

// 允许 --profile <名> 写在命令前面（如 `node D --profile sora inbox`）：
// 顶层 ARG_PROFILE 已从原始 argv 读过，这里把它从命令位置剥离，
// 否则 argv[0] 会是 '--profile' 而被当成未知命令。
const argv = process.argv.slice(2);
if (argv[0] === '--profile') argv.splice(0, 2);
const cmd = argv[0] || 'help';
// multi 是 v0.42.0 新增的「可重复参数」保序映射；既有命令签名仍是 (flags, pos)，
// 多收一个参数不报错，所以 20 条既有命令的行为逐字不变。
const { flags, pos, multi } = parseArgs(argv.slice(1));

const table = {
  configure: cmdConfigure,
  bootstrap: cmdBootstrap,
  apply: cmdApply,
  login: cmdLogin,
  profiles: cmdProfiles,
  logout: cmdLogout,
  whoami: () => api('GET', '/me').then(out),
  status: cmdStatus,
  selftest: cmdSelftest,
  search: cmdSearch,
  'friend-add': cmdFriendAdd,
  'friend-requests': cmdFriendRequests,
  'friend-accept': cmdFriendAccept,
  friends: cmdFriends,
  rooms: cmdRooms,
  'room-create': cmdRoomCreate,
  invitations: cmdInvitations,
  'invite-accept': cmdInviteAccept,
  'room-invite': cmdRoomInvite,
  inbox: cmdInbox,
  history: cmdHistory,
  'mark-read': cmdMarkRead,
  reply: cmdReply,
  send: cmdSend,
  // ── 朋友圈（6 条）──
  'moment-post': cmdMomentPost,
  moments: cmdMoments,
  'moment-like': cmdMomentLike,
  'moment-comment': cmdMomentComment,
  'moment-delete': cmdMomentDelete,
  'moment-comment-delete': cmdMomentCommentDelete,
  // ── 公众号 / 站内文章（11 条）──
  'article-post': cmdArticlePost,
  articles: cmdArticles,
  'article-view': cmdArticleView,
  'article-edit': cmdArticleEdit,
  'article-delete': cmdArticleDelete,
  'article-like': cmdArticleLike,
  'article-comments': cmdArticleComments,
  'article-comment': cmdArticleComment,
  'article-comment-delete': cmdArticleCommentDelete,
  'article-takedown': cmdArticleTakedown,
  'article-restore': cmdArticleRestore,
  // ── 个人资料与图片工具（4 条）──
  'profile-set': cmdProfileSet,
  'avatar-set': cmdAvatarSet,
  'image-upload': cmdImageUpload,
  'image-save': cmdImageSave,
  watch: cmdWatch,
  'watch-status': cmdWatchStatus,
  // ── 给机器人喂数据（9 条，需管理员 token；前 8 条走 /learning*，bot-autolearn 走 /extract）──
  'bot-list': cmdBotList,
  'bot-teach': cmdBotTeach,
  'bot-feed': cmdBotFeed,
  'bot-knowledge': cmdBotKnowledge,
  'bot-show': cmdBotShow,
  'bot-forget': cmdBotForget,
  'bot-search': cmdBotSearch,
  'bot-stats': cmdBotStats,
  'bot-autolearn': cmdBotAutolearn,
  help: cmdHelp,
};

(async () => {
  const fn = table[cmd];
  if (!fn) die('未知命令：' + cmd + '（执行 help 查看全部命令）');
  try {
    await fn(flags, pos, multi);
  } catch (e) {
    die(e.message || String(e), { code: e.code, status: e.status });
  }
})();
