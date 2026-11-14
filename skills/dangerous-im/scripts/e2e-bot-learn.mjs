#!/usr/bin/env node
/**
 * e2e-bot-learn.mjs —— 「给机器人喂数据」7 条 bot-* 命令的本地验收
 *
 * 为什么需要这个脚本：
 *   后端 /api/v1/admin/bots/{id}/learning* 还在另一端实现中，生产环境没有可用管理员账号，
 *   也没有可以安全清空的机器人记忆库。要让「CLI 的接线是对的」这件事可以被证明，
 *   只能在本地造一个假服务器：不联网、不要账号、不碰真实 ~/.config/dangerous-ai/。
 *
 * 设计（与 e2e-social.mjs 同一套路，刻意保持一致）：
 *   - 零第三方依赖，只用 node: 标准库；
 *   - 127.0.0.1 + listen(0) 拿随机端口，不和任何本地服务撞；
 *   - 断言方式：异步 spawn 真跑 CLI → JSON.parse(stdout) → 逐字段断言。
 *     **不 grep 字符串**：JSON 才是契约，字符串匹配会把格式调整误判成回归；
 *   - 每条用例一个 assert，末尾打印 PASS/FAIL/PENDING，有 FAIL 退出码 1。
 *
 * 假服务器额外承担「校验器」职责（这几处最容易写错，所以用请求流水证明）：
 *   - body 字段名必须是 scope / owner_username / kind / title / body / source（不是 owner / content）；
 *   - scope=user 缺 owner 时**一条请求都不该发**（后端漏 owner 只会安静地存成公共条目）；
 *   - 多文件拼接必须产出 `## <文件名去扩展名>` 小节，且顺序就是 --file 的出现顺序；
 *   - --dry-run 必须只翻 dry_run 这个开关，别的字段逐字不变；
 *   - bot-forget 不加 --yes 时**绝不能有 DELETE**（软删后重新喂会被去重挡下）；
 *   - 鉴权头必须是本地 token（复用既有登录态，不新增凭据机制）。
 *
 * PENDING 是什么：
 *   如果 CLI 还没有这条命令（返回「未知命令：xxx」），用例记为 PENDING 而不是 FAIL。
 *   那不是 bug，是「CLI 还没落地」。命令存在但请求体 / 输出形状不符的，才算 FAIL。
 *   断言永远不为了让脚本变绿而放宽。
 *
 * 用法：
 *   node scripts/e2e-bot-learn.mjs             # 跑全部
 *   node scripts/e2e-bot-learn.mjs --verbose   # 失败时也打印请求流水
 */

import http from 'node:http';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const SCRIPT_DIR = path.dirname(fileURLToPath(import.meta.url));
const CLI = path.join(SCRIPT_DIR, 'dangerous.mjs');
const VERBOSE = process.argv.includes('--verbose');

// ── 断言工具 ──────────────────────────────────────────────────────────────

/** 标记为「CLI 未落地」，不计入 FAIL。 */
function pending(msg) {
  const e = new Error(msg);
  e.pending = true;
  throw e;
}

function expect(cond, msg) {
  if (!cond) throw new Error(msg);
}

function eq(actual, expected, label) {
  const a = JSON.stringify(actual);
  const b = JSON.stringify(expected);
  if (a !== b) throw new Error(`${label}\n        期望: ${b}\n        实际: ${a}`);
}

function includes(haystack, needle, label) {
  if (typeof haystack !== 'string' || !haystack.includes(needle)) {
    throw new Error(`${label}\n        期望包含: ${JSON.stringify(needle)}\n        实际: ${JSON.stringify(haystack)}`);
  }
}

function matches(str, re, label) {
  if (typeof str !== 'string' || !re.test(str)) {
    throw new Error(`${label}\n        期望匹配: ${re}\n        实际: ${JSON.stringify(str)}`);
  }
}

/** 反向断言：文案里**不能**出现某串。用于「别套错表」这类判据。 */
function excludes(haystack, needle, label) {
  if (typeof haystack !== 'string' || haystack.includes(needle)) {
    throw new Error(`${label}\n        期望不含: ${JSON.stringify(needle)}\n        实际: ${JSON.stringify(haystack)}`);
  }
}

function trunc(s, n = 400) {
  const t = String(s || '').replace(/\s+$/, '');
  return t.length > n ? t.slice(0, n) + '…' : t;
}

// ── 临时工作区 ────────────────────────────────────────────────────────────

const WORK = fs.mkdtempSync(path.join(os.tmpdir(), 'dangerous-bot-learn-'));
const SRC = path.join(WORK, 'docs');
fs.mkdirSync(SRC, { recursive: true });

/** 造一个待喂的文件，返回绝对路径（相对路径的用例另算）。 */
function makeDoc(name, text) {
  const p = path.join(SRC, name);
  fs.writeFileSync(p, text, 'utf8');
  return p;
}

const FAQ_MD = makeDoc('faq.md', [
  '# 常见问题',
  '',
  '## 退款要几天？',
  '',
  '退款 3 个工作日内原路退回，遇节假日顺延。',
  '',
  '## 能开发票吗？',
  '',
  '可以，下单时勾选「需要发票」，电子发票 24 小时内发到注册邮箱。',
].join('\n'));
const REFUND_MD = makeDoc('refund.md', [
  '退款细则：',
  '',
  '超过 7 天未发货可申请全额退款；定制类商品不支持无理由退款。',
].join('\n'));
const SHIPPING_MD = makeDoc('shipping.md', '默认顺丰，偏远地区走邮政，一般 2–4 天到。');
const EMPTY_MD = makeDoc('empty.md', '   \n\n  \n');

function writeHome(dir) {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  fs.writeFileSync(
    path.join(dir, 'config.json'),
    JSON.stringify({ base: BASE, device_id: 'ai-e2e-bot-fixed' }, null, 2) + '\n',
    { mode: 0o600 },
  );
  return dir;
}

// ── 假服务器 ──────────────────────────────────────────────────────────────

const BOTS = [
  { id: 1, username: 'sora', nickname: '苍井空', is_bot: true, enabled: true, role: 'bot' },
  { id: 2, username: 'nurse', nickname: '小护士', is_bot: true, enabled: false, role: 'bot' },
];

const state = {
  requests: [],    // {method, pathname, query, headers, json}
  pathCounts: new Map(),
  failRules: [],   // {method, path:RegExp, status, code, message}
  items: [],       // 假记忆库
  nextId: 9,
};

function resetState() {
  state.requests = [];
  state.pathCounts = new Map();
  state.failRules = [];
  state.nextId = 9;
  // 两条种子：一条 user 记忆、一条 bot 知识。show / forget / search / dedupe 都靠它们。
  state.items = [
    {
      id: 7,
      bot_id: 1,
      scope: 'user',
      owner: 'chenmo',
      kind: 'fact',
      title: '陈默的基本情况',
      body: '她叫陈默，在芯片厂做工艺工程师，讨厌别人叫她全名。',
      source: 'cli',
      created_at: '2026-11-14T10:00:00Z',
      last_used_at: '',
    },
    {
      id: 8,
      bot_id: 1,
      scope: 'bot',
      owner: '',
      kind: 'knowledge',
      title: '退款政策',
      body: '退款 3 个工作日内原路退回。',
      source: 'cli',
      created_at: '2026-11-14T10:05:00Z',
      last_used_at: '2026-11-14T11:00:00Z',
    },
  ];
}

function readBody(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks)));
  });
}

function sendJson(res, status, obj) {
  const body = Buffer.from(JSON.stringify(obj), 'utf8');
  res.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': String(body.length) });
  res.end(body);
}

function sendError(res, status, code, message) {
  sendJson(res, status, { error: { code, message } });
}

function send204(res) {
  res.writeHead(204);
  res.end();
}

/** 条目列表视图（与后端契约同形：不含 body，只有 chars）。 */
function itemView(it) {
  return {
    id: it.id,
    scope: it.scope,
    owner: it.owner,
    kind: it.kind,
    title: it.title,
    chars: it.body.length,
    source: it.source,
    created_at: it.created_at,
    last_used_at: it.last_used_at,
  };
}

/**
 * 按后端规则切块：`^## ` 起一个新块，块 title 就是那一行（去 # 与空白）。
 * 没有 `## ` 时整段算一块（title 取第一行）。
 */
function parseSections(text) {
  const raw = String(text || '');
  const lines = raw.split(/\r?\n/);
  const secs = [];
  let cur = null;
  for (const line of lines) {
    const m = /^##\s+(.+?)\s*$/.exec(line);
    if (m) {
      if (cur) secs.push(cur);
      cur = { title: m[1], lines: [] };
      continue;
    }
    if (cur) cur.lines.push(line);
  }
  if (cur) secs.push(cur);
  if (secs.length === 0) {
    const first = lines.find((l) => l.trim()) || '';
    secs.push({ title: first.replace(/^#+\s*/, '').slice(0, 60), lines });
  }
  return secs.map((s) => ({ title: s.title, body: s.lines.join('\n').trim() }));
}

function handleRequest(req, res, rawBody) {
  const url = new URL(req.url, 'http://127.0.0.1');
  const pathname = url.pathname;
  const method = req.method || 'GET';
  const query = Object.fromEntries(url.searchParams.entries());
  let json = null;
  if (rawBody.length) {
    try { json = JSON.parse(rawBody.toString('utf8')); } catch { json = null; }
  }

  const rec = { method, pathname, query, headers: req.headers, json };
  state.requests.push(rec);
  const key = `${method} ${pathname}`;
  state.pathCounts.set(key, (state.pathCounts.get(key) || 0) + 1);

  // 按需返回业务错误（测错误映射 / retryable / 请求次数）
  for (const rule of state.failRules) {
    if (rule.method === method && rule.path.test(pathname)) {
      return sendError(res, rule.status, rule.code, rule.message);
    }
  }

  // ── 机器人列表 ──────────────────────────────────────────────────────────
  if (method === 'GET' && pathname === '/api/v1/admin/bots') {
    return sendJson(res, 200, { bots: BOTS, total: BOTS.length });
  }

  // 注意顺序：import / search / stats 必须在 {item_id} 之前判，否则会被数字正则漏掉。
  if (method === 'POST' && /^\/api\/v1\/admin\/bots\/\d+\/learning\/import$/.test(pathname)) {
    const body = json || {};
    const secs = parseSections(body.text);
    const preview = secs.slice(0, 10).map((s, i) => ({
      title: s.title,
      chars: s.body.length,
      sha8: `sha${i}0000`.slice(0, 8),
    }));
    const dryRun = body.dry_run === true;
    const duplicates = secs.filter((s) => state.items.some((it) => it.body === s.body)).length;
    const added = secs.length - duplicates;
    if (!dryRun) {
      for (const s of secs) {
        state.items.push({
          id: state.nextId++,
          bot_id: Number(/\/bots\/(\d+)\//.exec(pathname)[1]),
          scope: body.scope,
          owner: body.owner_username || '',
          kind: body.kind,
          title: s.title,
          body: s.body,
          source: 'cli',
          created_at: '2026-11-14T12:00:00Z',
          last_used_at: '',
        });
      }
    }
    return sendJson(res, 200, {
      chunks: secs.length,
      added,
      duplicates,
      too_long: 0,
      dry_run: dryRun,
      preview,
    });
  }

  if (method === 'POST' && /^\/api\/v1\/admin\/bots\/\d+\/learning\/search$/.test(pathname)) {
    const body = json || {};
    let pool = state.items;
    if (body.owner_username) pool = pool.filter((it) => it.owner === body.owner_username);
    const limit = Number(body.limit) || 10;
    // 命中判定刻意简单：query 里任意 3 字连续片段出现在 body/标题里就算命中。
    // 目的不是模拟向量检索，而是证明「CLI 把 query/owner/limit 原样发出来且能读回 hits」。
    const q = String(body.query || '');
    const grams = [];
    for (let i = 0; i + 3 <= q.length; i++) grams.push(q.slice(i, i + 3));
    const hits = pool
      .filter((it) => grams.some((g) => it.body.includes(g) || it.title.includes(g)))
      .slice(0, limit)
      .map((it, i) => ({ id: it.id, kind: it.kind, score: Number((0.9 - i * 0.1).toFixed(2)), body: it.body }));
    return sendJson(res, 200, { hits });
  }

  if (method === 'GET' && /^\/api\/v1\/admin\/bots\/\d+\/learning\/stats$/.test(pathname)) {
    const botId = Number(/\/bots\/(\d+)\//.exec(pathname)[1]);
    const mine = state.items.filter((it) => it.bot_id === botId);
    const users = new Set(mine.filter((it) => it.scope === 'user').map((it) => it.owner));
    return sendJson(res, 200, {
      bot_items: mine.filter((it) => it.scope === 'bot').length,
      user_items: mine.filter((it) => it.scope === 'user').length,
      users: users.size,
      last_24h: mine.length,
    });
  }

  if (method === 'GET' && /^\/api\/v1\/admin\/bots\/\d+\/learning$/.test(pathname)) {
    const botId = Number(/\/bots\/(\d+)\//.exec(pathname)[1]);
    let pool = state.items.filter((it) => it.bot_id === botId);
    if (query.scope) pool = pool.filter((it) => it.scope === query.scope);
    if (query.owner_username) pool = pool.filter((it) => it.owner === query.owner_username);
    const total = pool.length;
    const limit = Number(query.limit) || 50;
    const offset = Number(query.offset) || 0;
    return sendJson(res, 200, { items: pool.slice(offset, offset + limit).map(itemView), total });
  }

  if (method === 'POST' && /^\/api\/v1\/admin\/bots\/\d+\/learning$/.test(pathname)) {
    const body = json || {};
    // 字段名逐字校验：写错就是 400，而不是安静地存一条空记录。
    const missing = ['scope', 'kind', 'body'].filter((k) => typeof body[k] !== 'string' || !body[k]);
    if (missing.length) {
      return sendError(res, 400, 'bad_request', `缺少字段：${missing.join(', ')}`);
    }
    if (body.scope === 'user' && !body.owner_username) {
      return sendError(res, 400, 'owner_required', 'scope=user 必须给 owner_username');
    }
    const dup = state.items.find((it) => it.body === body.body);
    if (dup) return sendJson(res, 200, { id: dup.id, deduped: true });
    const it = {
      id: state.nextId++,
      bot_id: Number(/\/bots\/(\d+)\//.exec(pathname)[1]),
      scope: body.scope,
      owner: body.owner_username || '',
      kind: body.kind,
      title: body.title || '',
      body: body.body,
      source: body.source || '',
      created_at: '2026-11-14T12:30:00Z',
      last_used_at: '',
    };
    state.items.push(it);
    return sendJson(res, 201, { id: it.id, deduped: false });
  }

  const itemMatch = /^\/api\/v1\/admin\/bots\/(\d+)\/learning\/(\d+)$/.exec(pathname);
  if (itemMatch) {
    const botId = Number(itemMatch[1]);
    const itemId = Number(itemMatch[2]);
    const it = state.items.find((x) => x.bot_id === botId && x.id === itemId);
    if (!it) return sendError(res, 404, 'learning_not_found', '条目不存在');
    if (method === 'GET') return sendJson(res, 200, itemView(it) && { ...itemView(it), body: it.body });
    if (method === 'DELETE') {
      state.items = state.items.filter((x) => !(x.bot_id === botId && x.id === itemId));
      return send204(res);
    }
  }

  return sendError(res, 404, 'not_found', `假服务器未实现该路由：${method} ${pathname}`);
}

const server = http.createServer((req, res) => {
  readBody(req).then((body) => {
    try {
      handleRequest(req, res, body);
    } catch (e) {
      sendError(res, 500, 'mock_crash', String((e && e.stack) || e));
    }
  });
});

await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
const PORT = server.address().port;
const BASE = `http://127.0.0.1:${PORT}`;

// 两个隔离的状态目录：一个已「登录」（有 token），一个刻意没有 token。
const HOME_AUTH = writeHome(fs.mkdtempSync(path.join(WORK, 'home-auth-')));
fs.writeFileSync(path.join(HOME_AUTH, 'token'), 'e2e-fake-token\n', { mode: 0o600 });
const HOME_ANON = writeHome(fs.mkdtempSync(path.join(WORK, 'home-anon-')));

// ── CLI 调用 ──────────────────────────────────────────────────────────────

/**
 * 跑一次 CLI。
 *
 * ⚠️ 必须用异步 spawn，不能用 spawnSync：假服务器跑在本进程里，spawnSync 会阻塞事件循环，
 * 结果就是 CLI 等响应、假服务器等事件循环——直接死锁。
 */
function run(args, opts = {}) {
  return new Promise((resolve) => {
    const child = spawn(process.execPath, [CLI, ...args], {
      cwd: opts.cwd || WORK,
      env: {
        ...process.env,
        // 完全隔离：绝不碰真实的 ~/.config/dangerous-ai/
        DANGEROUS_AI_HOME: opts.home || HOME_AUTH,
        DANGEROUS_AI_PROFILE: '',
        DANGEROUS_AI_PASSWORD: '',
      },
    });
    let stdout = '';
    let stderr = '';
    let timedOut = false;
    const timer = setTimeout(() => { timedOut = true; child.kill('SIGKILL'); }, 30000);
    child.stdout.on('data', (d) => { stdout += d.toString('utf8'); });
    child.stderr.on('data', (d) => { stderr += d.toString('utf8'); });
    if (child.stdin) child.stdin.end(opts.input === undefined ? '' : String(opts.input));
    child.on('close', (code, signal) => {
      clearTimeout(timer);
      let json = null;
      try { json = stdout ? JSON.parse(stdout) : null; } catch { json = null; }
      const r = { status: code, signal, stdout, stderr, json, args, timedOut };
      if (timedOut) {
        r.json = { ok: false, error: { message: `CLI 在 30s 内没有退出：${args.join(' ')}` } };
        r.status = 124;
      }
      resolve(r);
    });
  });
}

/** 期望成功：退出码 0 且 stdout 是合法 JSON。命令尚未实现 → PENDING。 */
async function cliOk(args, opts = {}) {
  const r = await run(args, opts);
  const msg = r.json && r.json.error && typeof r.json.error.message === 'string' ? r.json.error.message : '';
  if (r.status !== 0 && msg.includes('未知命令')) {
    pending(`CLI 尚未实现 \`${args[0]}\`（待 CLI 落地后复跑），原始输出：${msg}`);
  }
  if (r.status !== 0) {
    throw new Error(
      `命令 \`${args.join(' ')}\` 期望退出码 0，实际 ${r.status}`
      + `\n        stdout: ${trunc(r.stdout)}`
      + (r.stderr ? `\n        stderr: ${trunc(r.stderr)}` : ''),
    );
  }
  if (!r.json) throw new Error(`命令 \`${args.join(' ')}\` 的 stdout 不是 JSON：${trunc(r.stdout)}`);
  return r;
}

/** 期望失败：退出码 1 且 {ok:false,error:{...}}。 */
async function cliFail(args, opts = {}) {
  const r = await run(args, opts);
  const msg = r.json && r.json.error && typeof r.json.error.message === 'string' ? r.json.error.message : '';
  if (r.status !== 0 && msg.includes('未知命令')) {
    pending(`CLI 尚未实现 \`${args[0]}\`（待 CLI 落地后复跑），原始输出：${msg}`);
  }
  if (r.status !== 1) {
    throw new Error(
      `命令 \`${args.join(' ')}\` 期望退出码 1，实际 ${r.status}`
      + `\n        stdout: ${trunc(r.stdout)}`,
    );
  }
  if (!r.json) throw new Error(`命令 \`${args.join(' ')}\` 失败时 stdout 不是 JSON：${trunc(r.stdout)}`);
  if (r.json.ok !== false) throw new Error(`失败输出应带 ok:false，实际：${trunc(r.stdout)}`);
  return r;
}

function failRule(method, pathRe, status, code, message) {
  state.failRules.push({ method, path: pathRe, status, code, message });
}

function hits(method, pathRe) {
  return state.requests.filter((r) => r.method === method && pathRe.test(r.pathname));
}

function lastHit(method, pathRe) {
  const list = hits(method, pathRe);
  return list[list.length - 1];
}

function assertLearnError(r, { code, status, messageRe, retryable }, label) {
  const err = r.json.error || {};
  if (code !== undefined) eq(err.code, code, `${label}：error.code`);
  if (status !== undefined) eq(err.status, status, `${label}：error.status`);
  if (retryable !== undefined) eq(err.retryable, retryable, `${label}：error.retryable`);
  if (messageRe !== undefined) matches(err.message, messageRe, `${label}：error.message 应是可读中文`);
}

const LEARN_PATH = /\/api\/v1\/admin\/bots\/\d+\/learning/;

// ── 用例表 ────────────────────────────────────────────────────────────────

const tests = [
  { group: '通用 / help' },
  {
    name: 'help 输出「给机器人喂数据」分区，且既有分区与命令一个不少',
    fn: async () => {
      const r = await cliOk(['help'], { home: HOME_ANON });
      eq(r.json.ok, true, 'help 应 ok:true');
      const legacy = ['账号', '好友', '群聊', '消息', '朋友圈', '公众号', '资料与图片', '实时守护', '约定'];
      const missingLegacy = legacy.filter((k) => !Array.isArray(r.json[k]));
      if (missingLegacy.length) {
        throw new Error(`既有 help 分区被删了：${missingLegacy.join('、')}`);
      }
      const group = r.json['给机器人喂数据'];
      if (!Array.isArray(group)) {
        pending('help 里还没有「给机器人喂数据」分区，待 CLI 落地后复跑');
      }
      const blob = group.join('\n');
      for (const c of ['bot-list', 'bot-teach', 'bot-feed', 'bot-knowledge', 'bot-show', 'bot-forget', 'bot-search', 'bot-stats']) {
        includes(blob, c, `「给机器人喂数据」分区应含 ${c}`);
      }
      // 既有命令抽样：这条分区是加的，不是替换的。
      const legacyBlob = ['账号', '好友', '群聊', '消息', '朋友圈', '公众号', '资料与图片']
        .map((k) => (r.json[k] || []).join('\n')).join('\n');
      for (const c of ['inbox', 'moment-post', 'article-post', 'image-upload', 'room-invite', 'friend-add']) {
        includes(legacyBlob, c, `既有命令 ${c} 不该消失`);
      }
      eq(state.requests.length, 0, 'help 不应发出任何网络请求');
    },
  },
  {
    name: '每条新命令的 --help 都退出 0、给出中文用法、且不联网',
    fn: async () => {
      const cmds = ['bot-list', 'bot-teach', 'bot-feed', 'bot-knowledge', 'bot-show', 'bot-forget', 'bot-search', 'bot-stats'];
      for (const c of cmds) {
        const r = await cliOk([c, '--help'], { home: HOME_ANON });
        eq(r.json.ok, true, `${c} --help 应 ok:true`);
        eq(r.json.command, c, `${c} --help 应回显命令名`);
        includes(r.json.usage, c, `${c} --help 的 usage 应含命令名`);
        expect(Array.isArray(r.json.params) && r.json.params.length > 0, `${c} --help 应给出参数说明`);
        expect(typeof r.json.api === 'string' && r.json.api.includes('/admin/bots'),
          `${c} --help 应给出对应后端接口（admin/bots）`);
        matches(JSON.stringify(r.json), /[\u4e00-\u9fa5]/, `${c} --help 应是中文`);
      }
      eq(state.requests.length, 0, '--help 不应发出任何网络请求');
    },
  },

  { group: 'bot-list' },
  {
    name: 'bot-list 列出 id / 用户名 / 昵称 / 启用状态，并复用本地 token',
    fn: async () => {
      const r = await cliOk(['bot-list']);
      eq(r.json.ok, true, 'ok');
      eq(r.json.total, 2, 'total');
      const first = r.json.bots[0];
      eq(first.id, 1, 'id');
      eq(first.username, 'sora', 'username');
      eq(first.nickname, '苍井空', 'nickname');
      eq(first.enabled, true, 'enabled');
      eq(r.json.bots[1].enabled, false, 'enabled=false 的机器人也要如实显示');
      eq(r.json.bots[1].is_bot, true, 'is_bot');
      const req = lastHit('GET', /^\/api\/v1\/admin\/bots$/);
      eq(req.headers.authorization, 'Bearer e2e-fake-token', '应复用本地 token，不新增凭据机制');
    },
  },

  { group: 'bot-teach' },
  {
    name: 'bot-teach 写单条：body 字段名逐字对齐后端契约（scope/owner_username/kind/title/body/source）',
    fn: async () => {
      const r = await cliOk([
        'bot-teach', '1', '--scope', 'user', '--user', 'chenmo', '--kind', 'fact',
        '--body', '她叫陈默，在芯片厂做工艺工程师。',
      ]);
      eq(r.json.ok, true, 'ok');
      eq(r.json.deduped, false, '首次写入不该是 deduped');
      eq(r.json.scope, 'user', 'scope');
      eq(r.json.owner_username, 'chenmo', 'owner_username');
      eq(typeof r.json.id, 'number', '应返回数字 id');
      const req = lastHit('POST', /^\/api\/v1\/admin\/bots\/1\/learning$/);
      eq(req.json, {
        scope: 'user',
        owner_username: 'chenmo',
        kind: 'fact',
        title: '她叫陈默，在芯片厂做工艺工程师。',
        body: '她叫陈默，在芯片厂做工艺工程师。',
        source: 'cli',
      }, 'POST body 必须逐字对齐后端契约（title 缺省取正文首行）');
    },
  },
  {
    name: 'bot-teach 用用户名定位机器人（内部解析成数字 id），并支持 --file + --title',
    fn: async () => {
      const r = await cliOk([
        'bot-teach', 'nurse', '--scope', 'bot', '--kind', 'knowledge',
        '--file', FAQ_MD, '--title', '客服 FAQ',
      ]);
      eq(r.json.bot.id, 2, '用户名 nurse 应解析成 id=2');
      eq(r.json.bot.resolved_by, 'username', 'resolved_by');
      eq(r.json.title, '客服 FAQ', '--title 优先');
      const req = lastHit('POST', /^\/api\/v1\/admin\/bots\/2\/learning$/);
      expect(req !== undefined, '应打到 /admin/bots/2/learning');
      eq(req.json.owner_username, '', 'scope=bot 时 owner_username 必须是空串');
      includes(req.json.body, '## 退款要几天？', '--file 应把文件内容整体作为 body');
      expect(hits('GET', /^\/api\/v1\/admin\/bots$/).length >= 1, '应先 GET /admin/bots 解析用户名');
    },
  },
  {
    name: 'bot-teach scope=user 缺 --user：本地就报 owner_required，一条请求都不发',
    fn: async () => {
      const r = await cliFail(['bot-teach', '1', '--scope', 'user', '--kind', 'fact', '--body', '她喜欢喝美式']);
      assertLearnError(r, { code: 'owner_required', retryable: false, messageRe: /--user/ }, 'owner_required');
      eq(state.requests.length, 0, '本地校验失败时不该发任何请求（连 /admin/bots 都不该打）');
    },
  },
  {
    name: 'bot-teach --body 与 --file 同给：本地报错，不发请求',
    fn: async () => {
      const r = await cliFail([
        'bot-teach', '1', '--scope', 'bot', '--kind', 'fact', '--body', 'x', '--file', FAQ_MD,
      ]);
      includes(r.json.error.message, '只能给一个', '互斥提示');
      eq(state.requests.length, 0, '不该发请求');
    },
  },
  {
    name: 'bot-teach --scope 拼错 / 缺 --kind：本地拦截且提示可选值',
    fn: async () => {
      const r1 = await cliFail(['bot-teach', '1', '--scope', 'public', '--kind', 'fact', '--body', 'x']);
      assertLearnError(r1, { code: 'invalid_scope' }, 'scope 拼错');
      includes(r1.json.error.message, 'bot', '应提示合法值 bot');
      const r2 = await cliFail(['bot-teach', '1', '--scope', 'bot', '--body', 'x']);
      assertLearnError(r2, { code: 'invalid_kind' }, '缺 kind');
      includes(r2.json.error.message, 'episode', '应提示合法值 episode');
      eq(state.requests.length, 0, '两次都该在本地拦住');
    },
  },
  {
    name: 'bot-teach 命中已存在内容：deduped=true 被翻译成「已存在，别重复喂」',
    fn: async () => {
      const r = await cliOk([
        'bot-teach', '1', '--scope', 'bot', '--kind', 'knowledge',
        '--body', '退款 3 个工作日内原路退回。', '--title', '退款政策（重喂）',
      ]);
      eq(r.json.deduped, true, 'deduped 应透出');
      eq(r.json.id, 8, 'deduped 时应返回已存在条目的 id');
      includes(r.json.message, '已经存在', 'message 应明确说已存在');
      includes(r.json.next_step, 'bot-knowledge', 'next_step 应指引去查 id');
    },
  },

  { group: 'bot-feed' },
  {
    name: 'bot-feed 多文件按序拼接，每个文件前是「## 文件名去扩展名」',
    fn: async () => {
      const r = await cliOk([
        'bot-feed', 'sora', '--scope', 'bot', '--kind', 'knowledge',
        '--file', FAQ_MD, '--file', SHIPPING_MD,
      ]);
      eq(r.json.ok, true, 'ok');
      eq(r.json.mode, 'import', 'mode');
      const req = lastHit('POST', /\/learning\/import$/);
      const text = req.json.text;
      // 顺序：faq 在前，shipping 在后
      const iFaq = text.indexOf('## faq');
      const iShip = text.indexOf('## shipping');
      expect(iFaq >= 0 && iShip > iFaq, `拼接顺序应与 --file 顺序一致：${trunc(text, 200)}`);
      // 分节之间空一行；每节标题就是文件名（去扩展名）
      includes(text, '## faq\n\n', '文件标题后应空一行再开始正文');
      includes(text, '## shipping\n\n', '第二个文件同样');
      eq(req.json.dry_run, false, '不加 --dry-run 时 dry_run 必须是 false（布尔，不是字符串）');
      eq(req.json.scope, 'bot', 'scope');
      eq(req.json.owner_username, '', 'owner_username');
      eq(r.json.files.map((f) => f.title), ['faq', 'shipping'], 'files[].title 应回显解析出的节标题');
    },
  },
  {
    name: 'bot-feed --dry-run 只翻 dry_run 开关，其余字段逐字不变',
    fn: async () => {
      const r = await cliOk([
        'bot-feed', '1', '--scope', 'bot', '--kind', 'knowledge',
        '--file', FAQ_MD, '--dry-run',
      ]);
      eq(r.json.mode, 'dry-run', 'mode 应是 dry-run');
      includes(r.json.message, '没有写库', '应明确说没写库');
      const req = lastHit('POST', /\/learning\/import$/);
      eq(req.json.dry_run, true, 'dry_run 必须是布尔 true');
      includes(req.json.text, '## faq', 'dry-run 也要发完整正文（后端要据此算切块）');
      eq(req.json.kind, 'knowledge', 'kind 原样透传');
      expect(r.json.chunks >= 1, 'chunks 应透传后端结果');
      expect(Array.isArray(r.json.preview) && r.json.preview.length <= 10, 'preview 最多 10 条');
      expect(r.json.preview.length >= 1, 'preview 不应为空');
      eq(typeof r.json.preview[0].title, 'string', 'preview[].title');
      eq(typeof r.json.preview[0].chars, 'number', 'preview[].chars');
    },
  },
  {
    name: 'bot-feed 缺 --file / 文件是空的：本地拦截，不发请求',
    fn: async () => {
      const r1 = await cliFail(['bot-feed', '1', '--scope', 'bot', '--kind', 'knowledge']);
      includes(r1.json.error.message, '--file', '缺 --file 提示');
      const r2 = await cliFail(['bot-feed', '1', '--scope', 'bot', '--kind', 'knowledge', '--file', EMPTY_MD]);
      includes(r2.json.error.message, '空', '空文件提示');
      const r3 = await cliFail(['bot-feed', '1', '--scope', 'bot', '--kind', 'knowledge', '--file', path.join(WORK, 'nope.md')]);
      includes(r3.json.error.message, '读不到文件', '文件不存在提示');
      eq(state.requests.length, 0, '三次都该在本地拦住');
    },
  },
  {
    name: 'bot-feed scope=user 缺 --user：本地拦截（批量也不许漏 owner）',
    fn: async () => {
      const r = await cliFail([
        'bot-feed', '1', '--scope', 'user', '--kind', 'fact', '--file', REFUND_MD,
      ]);
      assertLearnError(r, { code: 'owner_required' }, 'owner_required');
      eq(state.requests.length, 0, '不该发请求');
    },
  },

  { group: 'bot-knowledge / bot-show' },
  {
    name: 'bot-knowledge 正确带 scope/owner_username/limit/offset 并回显条目',
    fn: async () => {
      const r = await cliOk(['bot-knowledge', '1', '--user', 'chenmo', '--limit', '10', '--offset', '0']);
      eq(r.json.ok, true, 'ok');
      eq(r.json.bot.id, 1, 'bot.id');
      const req = lastHit('GET', /^\/api\/v1\/admin\/bots\/1\/learning$/);
      eq(req.query.scope, 'user', '只给 --user 时应自动补 scope=user');
      eq(req.query.owner_username, 'chenmo', 'owner_username');
      eq(req.query.limit, '10', 'limit');
      eq(req.query.offset, '0', 'offset');
      eq(r.json.total, 1, 'total 透传');
      eq(r.json.items[0].id, 7, '条目 id');
      eq(r.json.items[0].chars > 0, true, '列表应给 chars（不下载正文）');
      eq(r.json.items[0].body, undefined, '列表不该带 body');
    },
  },
  {
    name: 'bot-knowledge --scope bot 配 --user 互斥：本地报错；--limit 超范围也本地报错',
    fn: async () => {
      const r1 = await cliFail(['bot-knowledge', '1', '--scope', 'bot', '--user', 'chenmo']);
      includes(r1.json.error.message, '互斥', '互斥提示');
      const r2 = await cliFail(['bot-knowledge', '1', '--limit', '9999']);
      includes(r2.json.error.message, '1–200', '范围提示');
      eq(state.requests.length, 0, '两次都该在本地拦住');
    },
  },
  {
    name: 'bot-show 返回正文 body 与 chars',
    fn: async () => {
      const r = await cliOk(['bot-show', '1', '7']);
      eq(r.json.ok, true, 'ok');
      eq(r.json.item.id, 7, 'item.id');
      includes(r.json.item.body, '陈默', '应给出正文');
      eq(r.json.chars, r.json.item.body.length, 'chars 应等于正文字符数');
      const req = lastHit('GET', /^\/api\/v1\/admin\/bots\/1\/learning\/7$/);
      expect(req !== undefined, '应请求 /learning/7');
    },
  },
  {
    name: 'bot-show 条目不存在：404 翻成中文「不存在或已删除」',
    fn: async () => {
      const r = await cliFail(['bot-show', '1', '999']);
      assertLearnError(r, { code: 'learning_not_found', status: 404 }, 'learning_not_found');
      includes(r.json.error.message, '不存在', '中文文案');
    },
  },

  { group: 'bot-forget' },
  {
    name: 'bot-forget 不加 --yes：只 GET，绝不发 DELETE，并打印将删什么',
    fn: async () => {
      const r = await cliOk(['bot-forget', '1', '7']);
      eq(r.json.dry_run, true, '应是 dry-run');
      eq(r.json.would_delete.id, 7, 'would_delete.id');
      eq(r.json.would_delete.title, '陈默的基本情况', 'would_delete.title');
      includes(r.json.next_step, '--yes', 'next_step 要告诉用户怎么真删');
      eq(hits('DELETE', LEARN_PATH).length, 0, '没有 --yes 时绝不能发 DELETE');
      eq(lastHit('GET', /\/learning\/7$/).method, 'GET', '应先 GET 详情');
    },
  },
  {
    name: 'bot-forget --yes：先 GET 再 DELETE，输出软删结果',
    fn: async () => {
      const r = await cliOk(['bot-forget', '1', '7', '--yes']);
      eq(r.json.deleted, true, 'deleted');
      eq(r.json.mode, 'soft-delete', 'mode 应说明是软删');
      eq(r.json.item_id, '7', 'item_id 原样回显');
      eq(hits('DELETE', /\/learning\/7$/).length, 1, '必须且只发一次 DELETE');
      // 顺序证明：DELETE 之前一定先 GET（否则 CLI 是「闭着眼删」）
      const getIdx = state.requests.findIndex((x) => x.method === 'GET' && /\/learning\/7$/.test(x.pathname));
      const delIdx = state.requests.findIndex((x) => x.method === 'DELETE' && /\/learning\/7$/.test(x.pathname));
      expect(getIdx >= 0 && delIdx > getIdx, 'DELETE 前应先 GET 详情（防误删）');
    },
  },

  {
    name: 'bot-forget --yes：DELETE 回 404 时按「已删掉了」报成功（丢响应重发的常见结果）',
    // 契约是「状态幂等、回执不幂等」：api() 因隧道丢响应会重发 DELETE，
    // 第一发已删成功、第二发必回 404。若把它当失败，一次真实的删除会以
    // learning_not_found 结束，调用方会去重试或误判。
    fn: async () => {
      resetState();
      failRule('DELETE', /\/learning\/7$/, 404, 'not_found', '学习条目不存在或已删除');
      const r = await cliOk(['bot-forget', '1', '7', '--yes']);
      eq(r.json.ok, true, '应判成功，不是失败');
      eq(r.json.deleted, true, 'deleted');
      eq(r.json.already_absent, true, '必须显式标出「删的时候已经不在了」，别让人以为这次删的就是它');
      includes(r.json.message, '已删除状态', '要说清为什么报成功');
    },
  },

  {
    group: 'bot-search / bot-stats',
  },
  {
    name: 'bot-search 发送 query/owner_username/limit，并回显命中 id',
    fn: async () => {
      const r = await cliOk([
        'bot-search', '1', '--query', '你还记得她叫陈默吗？', '--user', 'chenmo', '--limit', '5',
      ]);
      eq(r.json.ok, true, 'ok');
      const req = lastHit('POST', /\/learning\/search$/);
      eq(req.json, {
        query: '你还记得她叫陈默吗？',
        owner_username: 'chenmo',
        limit: 5,
      }, 'search body 必须逐字对齐后端契约');
      eq(r.json.count, 1, '应命中 1 条');
      eq(r.json.hit_ids, [7], 'hit_ids 要让 Agent 能直接对照刚喂的 id');
      eq(r.json.hits[0].kind, 'fact', 'hits[].kind');
      eq(typeof r.json.hits[0].score, 'number', 'hits[].score');
    },
  },
  {
    name: 'bot-search 缺 --query：本地报错；查不到时给出可执行结论',
    fn: async () => {
      const r1 = await cliFail(['bot-search', '1']);
      includes(r1.json.error.message, '--query', '缺 --query 提示');
      eq(state.requests.length, 0, '缺 query 不该发请求');
      const r2 = await cliOk(['bot-search', '1', '--query', 'zzz 完全不相关 zzz']);
      eq(r2.json.count, 0, '不相关问句应 0 命中');
      includes(r2.json.verdict_hint, '一条都没命中', '应给出下一步诊断');
    },
  },
  {
    name: 'bot-stats 透出四个计数字段',
    fn: async () => {
      const r = await cliOk(['bot-stats', 'sora']);
      eq(r.json.ok, true, 'ok');
      eq(r.json.bot.id, 1, 'bot.id（用户名解析）');
      eq(r.json.stats.bot_items, 1, 'bot_items');
      eq(r.json.stats.user_items, 1, 'user_items');
      eq(r.json.stats.users, 1, 'users');
      eq(typeof r.json.stats.last_24h, 'number', 'last_24h');
    },
  },

  { group: '后端错误映射' },
  {
    name: '400 owner_required 翻成中文且 retryable:false（不重试、不发第二遍）',
    fn: async () => {
      failRule('POST', /\/learning$/, 400, 'owner_required', 'owner_username required');
      const r = await cliFail(['bot-teach', '1', '--scope', 'bot', '--kind', 'fact', '--body', '新内容 A']);
      assertLearnError(r, { code: 'owner_required', status: 400, retryable: false }, 'owner_required');
      includes(r.json.error.message, '--user', '应告诉用户怎么修');
      eq(hits('POST', /\/learning$/).length, 1, '4xx 不该重试');
    },
  },
  {
    name: '401 unauthorized 提示重新 login；403 not_admin 提示需要管理员',
    fn: async () => {
      failRule('GET', /^\/api\/v1\/admin\/bots$/, 401, 'unauthorized', 'token expired');
      const r1 = await cliFail(['bot-list']);
      assertLearnError(r1, { code: 'unauthorized', status: 401, retryable: false }, 'unauthorized');
      includes(r1.json.error.message, '重新 login', '应提示重新登录');
      resetState();
      failRule('GET', /^\/api\/v1\/admin\/bots$/, 403, 'not_admin', 'admin only');
      const r2 = await cliFail(['bot-list']);
      assertLearnError(r2, { code: 'not_admin', status: 403, retryable: false }, 'not_admin');
      includes(r2.json.error.message, '管理员', '应提示需要管理员');
    },
  },
  {
    name: '403 forbidden 也提示需要管理员（服务端真码是 forbidden，不是 not_admin）',
    // v0.51.1：QA 在真接口上打出来的 —— withAdmin 写的是 403 {"code":"forbidden"}，
    // 于是老实现回落到 ERROR_MAP.forbidden（「无权操作：这条内容不是你发的」），
    // 用户看到的原因和实际撞的墙完全两回事。这里钉住「真码也要有对的文案」。
    fn: async () => {
      resetState();
      failRule('GET', /^\/api\/v1\/admin\/bots$/, 403, 'forbidden', '需要管理员权限');
      const r = await cliFail(['bot-list']);
      assertLearnError(r, { code: 'forbidden', status: 403, retryable: false }, 'forbidden');
      includes(r.json.error.message, '管理员', '应提示需要管理员');
      excludes(r.json.error.message, '不是你发的', '不能套用朋友圈/公众号那条归属文案');
    },
  },
  {
    name: '500 是 transport-ish：仍按既有 retries 逻辑重试（不是立刻放弃）',
    fn: async () => {
      failRule('GET', /\/learning\/stats$/, 500, 'db_unavailable', 'db down');
      const r = await cliFail(['bot-stats', '1']);
      eq(r.json.error.retryable, true, 'db_unavailable 应标 retryable');
      expect(hits('GET', /\/learning\/stats$/).length > 1, '5xx 应重试（沿用 api() 的既有重试逻辑）');
    },
  },
];

// ── 跑起来 ────────────────────────────────────────────────────────────────

let pass = 0;
let failed = 0;
let pendings = 0;
const results = [];

console.log('危险 IM「给机器人喂数据」验收（本地假服务器，不联网 / 不需要账号 / 不需要后端）');
console.log(`  假服务器：${BASE}`);
console.log(`  CLI：${CLI}`);
console.log(`  临时目录：${WORK}`);
if (!fs.existsSync(CLI)) {
  console.error(`\n找不到 CLI：${CLI}`);
  process.exit(1);
}
console.log('');

for (const t of tests) {
  if (t.group) {
    console.log(`\n${t.group}`);
    continue;
  }
  resetState();
  try {
    await t.fn();
    pass++;
    console.log(`  ✓ ${t.name}`);
  } catch (e) {
    if (e && e.pending) {
      pendings++;
      results.push({ kind: 'PENDING', name: t.name, message: e.message });
      console.log(`  ◌ PENDING ${t.name}`);
    } else {
      failed++;
      results.push({ kind: 'FAIL', name: t.name, message: String((e && e.message) || e) });
      console.log(`  ✗ FAIL ${t.name}`);
      console.log(`      ${String((e && e.message) || e).split('\n').join('\n      ')}`);
      if (VERBOSE) {
        console.log('      最近的请求流水：');
        for (const r of state.requests.slice(-6)) {
          console.log(`        ${r.method} ${r.pathname} body=${trunc(JSON.stringify(r.json), 200)}`);
        }
      }
    }
  }
}

server.close();

// 收尾：删掉临时目录（假服务器与假 token 都不留在磁盘上）
try { fs.rmSync(WORK, { recursive: true, force: true }); } catch { /* 忽略清理失败 */ }

console.log('');
console.log('─'.repeat(64));
console.log(`PASS ${pass} / FAIL ${failed} / PENDING ${pendings}`);

if (pendings) {
  console.log('\nPENDING（CLI 未落地，不是 bug；等 CLI 补上后复跑）：');
  for (const r of results.filter((x) => x.kind === 'PENDING')) console.log(`  ◌ ${r.name}\n      ${r.message}`);
}
if (failed) {
  console.log('\nFAIL（命令存在但行为不符契约，这是真 bug）：');
  for (const r of results.filter((x) => x.kind === 'FAIL')) console.log(`  ✗ ${r.name}\n      ${r.message.split('\n')[0]}`);
}

process.exitCode = failed ? 1 : 0;
