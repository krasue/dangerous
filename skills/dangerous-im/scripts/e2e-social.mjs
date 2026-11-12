#!/usr/bin/env node
/**
 * e2e-social.mjs —— 危险 IM 社交命令（朋友圈 / 公众号 / 图片 / 资料）本地验收
 *
 * 为什么需要这个脚本：
 *   本机没有可用账号（status 里 token_present:false），既有的 e2e.sh 依赖生产库与
 *   ssh 到 pi。要让「CLI 的接线是对的」这件事可以被证明，只能在本地造一个假服务器：
 *   它不联网、不需要账号、不需要 ssh、不碰真实的 ~/.config/dangerous-ai/。
 *
 * 设计（与 docs/CLI-social-v1.0.md §6 一致）：
 *   - 零第三方依赖，只用 node: 标准库；
 *   - 在 127.0.0.1 上用 listen(0) 拿随机端口，避免和任何本地服务撞端口；
 *   - 每条用例用独立的 DANGEROUS_AI_HOME（mkdtemp），互不污染；
 *   - 断言方式：异步 spawn 真跑 CLI → JSON.parse(stdout) → 逐字段断言。
 *     **不 grep 字符串**：JSON 才是契约，字符串匹配会把格式调整误判成回归；
 *   - 每条用例一个 assert，末尾打印 N PASS / M FAIL / K PENDING，有 FAIL 退出码 1。
 *
 * 假服务器额外承担「校验器」职责（这些是最容易写错的地方）：
 *   - multipart 字段名必须是 file（不是 image / upload），服务端 media.go:39 读的是 file；
 *   - blob_ids 是数组且顺序对；
 *   - visibility 只可能是 friends / private；
 *   - takedown 的 body 必须是 {"action":"takedown"|"restore"}，不能是空 body；
 *   - 游标原样透传：朋友圈 before 是数字，文章 before 是 <RFC3339Nano>|<article_id> 复合串；
 *   - 能按需返回指定业务错误码（测错误映射与 retryable 标记）；
 *   - 能统计每个路径的请求次数（证明「预检失败时一次请求都没发」「retries:0 时只发一次」）。
 *
 * PENDING 是什么：
 *   如果 CLI 还没有这条命令（返回「未知命令：xxx」），用例会被记为 PENDING 而不是 FAIL。
 *   那不是 bug，是「CLI 还没落地」，等 CLI 落地后复跑即可。只有命令存在但输出形状 /
 *   请求体 / 字段名不符的，才算 FAIL（真 bug）。断言永远不为了让脚本变绿而放宽。
 *
 * 用法：
 *   node scripts/e2e-social.mjs             # 跑全部
 *   node scripts/e2e-social.mjs --verbose   # 失败时也打印请求流水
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

// 1×1 的合法 PNG。用真图而不是随机字节，这样即使 CLI 额外校验了文件头也不会误报。
const PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg==',
  'base64',
);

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

/** 上传文件名允许带路径前缀（服务端只看内容），但必须以本地文件名结尾。 */
function endsWith(actual, suffix, label) {
  if (typeof actual !== 'string' || !actual.endsWith(suffix)) {
    throw new Error(`${label}\n        期望以 ${JSON.stringify(suffix)} 结尾\n        实际: ${JSON.stringify(actual)}`);
  }
}

// ── 临时工作区 ────────────────────────────────────────────────────────────

const WORK = fs.mkdtempSync(path.join(os.tmpdir(), 'dangerous-e2e-'));
const IMG = path.join(WORK, 'img');
fs.mkdirSync(IMG, { recursive: true });

/** 在临时目录里造一个 PNG（内容相同，服务端会 SHA256 去重，假服务器不模拟去重）。 */
function makePng(name) {
  const p = path.join(IMG, name);
  fs.writeFileSync(p, PNG);
  return p;
}

const IMG_A = makePng('a.png');
const IMG_B = makePng('b.png');
const IMG_C = makePng('c.png');
// 文件名本身含逗号：这是「重复写法能不能救回逗号路径」的唯一证物（QA 实测缺陷的回归看守）。
const IMG_COMMA = makePng('a,b.png');
const IMG_PLAIN = makePng('plain.png');
// 10 张用于触发「朋友圈最多 9 张」的本地预检
const IMG_TEN = Array.from({ length: 10 }, (_, i) => makePng(`ten-${i + 1}.png`));

function writeHome(dir) {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  fs.writeFileSync(path.join(dir, 'config.json'), JSON.stringify({ base: BASE, device_id: 'ai-e2e-fixed' }, null, 2) + '\n', { mode: 0o600 });
  return dir;
}

// ── 假服务器 ──────────────────────────────────────────────────────────────

const state = {
  requests: [],   // {method, pathname, query, headers, rawBody, json, multipart, file}
  pathCounts: new Map(),
  failRules: [],  // {method, path:RegExp, status, code, message}
  uploads: [],    // {scope, blob_id, filename, size}
  likedMoments: new Set(),
  likedArticles: new Set(),
  seq: { moment: 0, article: 0, momentId: 900, articleId: 1 },
};

function resetState() {
  state.requests = [];
  state.pathCounts = new Map();
  state.failRules = [];
  state.uploads = [];
  state.likedMoments = new Set();
  state.likedArticles = new Set();
  state.seq = { moment: 0, article: 0, momentId: 900, articleId: 1 };
}

/** 读满整个请求体（multipart 必须拿全量 Buffer）。 */
function readBody(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks)));
  });
}

/**
 * 极简 multipart 解析：只取每段的 name / filename / content-type / 字节数。
 * 不追求 RFC 完备，够用来断言「字段名是不是 file」。
 */
function parseMultipart(contentType, body) {
  const m = /boundary=(?:"([^"]+)"|([^;]+))/i.exec(contentType || '');
  if (!m) return null;
  const boundary = Buffer.from('--' + (m[1] || m[2]).trim(), 'utf8');
  const parts = [];
  let cursor = body.indexOf(boundary);
  while (cursor !== -1) {
    let p = cursor + boundary.length;
    if (body.slice(p, p + 2).toString('latin1') === '--') break; // 结束标记
    if (body[p] === 0x0d && body[p + 1] === 0x0a) p += 2;
    const headerEnd = body.indexOf('\r\n\r\n', p);
    if (headerEnd === -1) break;
    const headers = body.slice(p, headerEnd).toString('utf8');
    const dataStart = headerEnd + 4;
    const next = body.indexOf(boundary, dataStart);
    if (next === -1) break;
    let dataEnd = next;
    if (body[dataEnd - 2] === 0x0d && body[dataEnd - 1] === 0x0a) dataEnd -= 2;
    const data = body.slice(dataStart, dataEnd);
    const nameM = /name="([^"]*)"/i.exec(headers);
    const fnM = /filename="([^"]*)"/i.exec(headers);
    const ctM = /content-type:\s*([^\r\n]+)/i.exec(headers);
    parts.push({
      name: nameM ? nameM[1] : '',
      filename: fnM ? fnM[1] : '',
      contentType: ctM ? ctM[1].trim() : '',
      size: data.length,
      data,
    });
    cursor = next;
  }
  return parts;
}

function sendJson(res, status, obj) {
  const body = Buffer.from(JSON.stringify(obj), 'utf8');
  res.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': String(body.length) });
  res.end(body);
}

function sendError(res, status, code, message) {
  sendJson(res, status, { error: { code, message } });
}

const ARTICLE_CURSOR_RE = /^\d{4}-\d{2}-\d{2}T[0-9:.]+Z\|art_\d+$/;

function handleRequest(req, res, rawBody) {
  const url = new URL(req.url, 'http://127.0.0.1');
  const pathname = url.pathname;
  const method = req.method || 'GET';
  const query = Object.fromEntries(url.searchParams.entries());

  const isMultipart = /multipart\/form-data/i.test(req.headers['content-type'] || '');
  const multipart = isMultipart ? parseMultipart(req.headers['content-type'], rawBody) : null;
  let json = null;
  if (!isMultipart && rawBody.length) {
    try { json = JSON.parse(rawBody.toString('utf8')); } catch { json = null; }
  }

  const rec = {
    method,
    pathname,
    query,
    headers: req.headers,
    rawBody,
    json,
    multipart,
    // 服务端 media.go:39 读的字段名就是 file。这里显式取出来，方便断言。
    file: multipart ? multipart.find((p) => p.name === 'file') || null : null,
  };
  state.requests.push(rec);
  const key = `${method} ${pathname}`;
  state.pathCounts.set(key, (state.pathCounts.get(key) || 0) + 1);

  // 按需返回业务错误（测错误映射 / retryable / 请求次数）
  for (const rule of state.failRules) {
    if (rule.method === method && rule.path.test(pathname)) {
      return sendError(res, rule.status, rule.code, rule.message);
    }
  }

  // ── 账号 ────────────────────────────────────────────────────────────────
  if (method === 'GET' && pathname === '/api/healthz') return sendJson(res, 200, { ok: true });
  if (method === 'GET' && pathname === '/api/v1/me') return sendJson(res, 200, accountView());

  if (method === 'PATCH' && pathname === '/api/v1/me/profile') {
    const body = json || {};
    const view = accountView();
    if (body.nickname !== undefined) view.nickname = body.nickname;
    if (body.gender !== undefined) view.gender = body.gender;
    return sendJson(res, 200, view);
  }

  if (method === 'POST' && pathname === '/api/v1/me/avatar') {
    if (!rec.file) return sendError(res, 400, 'invalid_image', '缺少 file 字段');
    return sendJson(res, 200, { avatar_object: 'blob_avatar_1', width: 256, height: 256 });
  }

  // ── 图片上传（朋友圈桶 / 文章桶，两个不同端点） ─────────────────────────
  if (method === 'POST' && pathname === '/api/v1/moments/images') {
    return handleUpload(res, 'moment', rec);
  }
  if (method === 'POST' && pathname === '/api/v1/articles/images') {
    return handleUpload(res, 'article', rec);
  }

  // ── 朋友圈 ──────────────────────────────────────────────────────────────
  if (method === 'GET' && pathname === '/api/v1/moments') {
    return sendJson(res, 200, { moments: [], has_more: false, next_cursor: 0 });
  }

  if (method === 'POST' && pathname === '/api/v1/moments') {
    const body = json || {};
    const id = ++state.seq.momentId;
    return sendJson(res, 201, {
      moment_id: id,
      text: body.text || '',
      images: Array.isArray(body.blob_ids) ? body.blob_ids : [],
      visibility: body.visibility === 'private' ? 'private' : 'friends',
      liked: false,
      comments: [],
      created_at: '2025-11-12T03:04:05Z',
      mine: true,
    });
  }

  let m = /^\/api\/v1\/moments\/(\d+)\/like$/.exec(pathname);
  if (m && method === 'POST') {
    const id = Number(m[1]);
    const liked = !state.likedMoments.has(id);
    if (liked) state.likedMoments.add(id); else state.likedMoments.delete(id);
    return sendJson(res, 200, { liked });
  }

  m = /^\/api\/v1\/moments\/(\d+)\/comments$/.exec(pathname);
  if (m && method === 'POST') {
    const body = json || {};
    return sendJson(res, 201, {
      comment_id: 'c_m_1',
      author: { id: 42, nickname: '[AI] 助手' },
      text: body.text || '',
      created_at: '2025-11-12T03:04:06Z',
      mine: true,
    });
  }

  m = /^\/api\/v1\/moments\/(\d+)\/comments\/[^/]+$/.exec(pathname);
  if (m && method === 'DELETE') return sendJson(res, 200, { deleted: true });

  m = /^\/api\/v1\/moments\/\d+$/.exec(pathname);
  if (m && method === 'DELETE') return sendJson(res, 200, { deleted: true });

  // ── 公众号 ──────────────────────────────────────────────────────────────
  if (method === 'GET' && pathname === '/api/v1/articles') {
    return sendJson(res, 200, {
      articles: [],
      next: '',
      mine: query.mine === '1',
    });
  }

  if (method === 'POST' && pathname === '/api/v1/articles') {
    const body = json || {};
    const id = `art_${state.seq.articleId++}`;
    return sendJson(res, 201, { article_id: id, status: body.publish === true ? 'published' : 'draft' });
  }

  m = /^\/api\/v1\/articles\/([^/]+)\/takedown$/.exec(pathname);
  if (m && method === 'POST') {
    // 服务端必须收到 {action:"takedown"|"restore"}，空 body 会被 decodeJSON 拒。
    if (!json || (json.action !== 'takedown' && json.action !== 'restore')) {
      return sendError(res, 400, 'bad_request', '请求体格式错误');
    }
    const status = json.action === 'restore' ? 'published' : 'taken_down';
    return sendJson(res, 200, { article_id: m[1], status });
  }

  m = /^\/api\/v1\/articles\/([^/]+)\/like$/.exec(pathname);
  if (m && method === 'POST') {
    const id = decodeURIComponent(m[1]);
    const liked = !state.likedArticles.has(id);
    if (liked) state.likedArticles.add(id); else state.likedArticles.delete(id);
    return sendJson(res, 200, { liked });
  }

  m = /^\/api\/v1\/articles\/([^/]+)\/comments$/.exec(pathname);
  if (m && method === 'GET') {
    return sendJson(res, 200, { comments: [], comment_count: 0 });
  }
  if (m && method === 'POST') {
    const body = json || {};
    return sendJson(res, 201, {
      comment_id: 'c_a_1',
      author: { id: 42, nickname: '[AI] 助手' },
      text: body.text || '',
      created_at: '2025-11-12T03:04:07Z',
      can_delete: true,
    });
  }

  m = /^\/api\/v1\/articles\/([^/]+)\/comments\/[^/]+$/.exec(pathname);
  if (m && method === 'DELETE') return sendJson(res, 200, { deleted: true });

  m = /^\/api\/v1\/articles\/([^/]+)$/.exec(pathname);
  if (m && method === 'GET') {
    return sendJson(res, 200, {
      article: { article_id: decodeURIComponent(m[1]), title: '示例', body: '# 正文', status: 'published', views: 1 },
    });
  }
  if (m && method === 'PATCH') return sendJson(res, 200, { article_id: decodeURIComponent(m[1]), status: 'ok' });
  if (m && method === 'DELETE') return sendJson(res, 200, { article_id: decodeURIComponent(m[1]), deleted: true });

  // ── 图片下载（image-save） ──────────────────────────────────────────────
  m = /^\/api\/v1\/images\/(.+)$/.exec(pathname);
  if (m && method === 'GET') {
    res.writeHead(200, { 'Content-Type': 'image/png', 'Content-Length': String(PNG.length) });
    return res.end(PNG);
  }

  return sendError(res, 404, 'not_found', `假服务器未实现该路由：${method} ${pathname}`);
}

function accountView() {
  return {
    id: 42,
    username: 'ai_e2e',
    nickname: '[AI] 助手',
    gender: 0,
    avatar_object: '',
    status: 'active',
    role: 'user',
    is_admin: false,
  };
}

function handleUpload(res, scope, rec) {
  if (!rec.file) {
    // 字段名写错（image / upload）会落到这里——这正是本项目最容易写错的一处。
    return sendError(res, 400, 'invalid_image', '缺少 multipart 字段 file');
  }
  const n = ++state.seq[scope];
  const blobId = `blob_${scope === 'moment' ? 'm' : 'a'}_${n}`;
  state.uploads.push({ scope, blob_id: blobId, filename: rec.file.filename, size: rec.file.size });
  return sendJson(res, 201, {
    blob_id: blobId,
    width: 1,
    height: 1,
    byte_size: rec.file.size,
    deduplicated: false,
  });
}

const server = http.createServer((req, res) => {
  readBody(req).then((body) => {
    try {
      handleRequest(req, res, body);
    } catch (e) {
      sendError(res, 500, 'mock_crash', String(e && e.stack || e));
    }
  });
});

await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
const PORT = server.address().port;
const BASE = `http://127.0.0.1:${PORT}`;

// 两个隔离的状态目录：一个已「登录」，一个刻意没有 token（验证 help 不需要凭据）
const HOME_AUTH = writeHome(fs.mkdtempSync(path.join(WORK, 'home-auth-')));
fs.writeFileSync(path.join(HOME_AUTH, 'token'), 'e2e-fake-token\n', { mode: 0o600 });
const HOME_ANON = writeHome(fs.mkdtempSync(path.join(WORK, 'home-anon-')));

// ── CLI 调用 ──────────────────────────────────────────────────────────────

/**
 * 跑一次 CLI。
 *
 * ⚠️ 必须用异步 spawn，不能用 spawnSync：假服务器跑在本进程里，spawnSync 会阻塞事件循环，
 * 结果就是 CLI 等响应、假服务器等事件循环——直接死锁（实测会跑到 30s 超时）。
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
        r.json = { ok: false, error: { message: `CLI 在 30s 内没有退出（可能是死循环或等 stdin）：${args.join(' ')}` } };
        r.status = 124;
      }
      resolve(r);
    });
  });
}

/** 期望成功：退出码 0 且 stdout 是合法 JSON。若命令尚未实现 → PENDING（不是 bug）。 */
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

function trunc(s, n = 400) {
  const t = String(s || '').replace(/\s+$/, '');
  return t.length > n ? t.slice(0, n) + '…' : t;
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

function assertError(r, { code, status, messageRe }, label) {
  const err = r.json.error || {};
  if (code !== undefined) eq(err.code, code, `${label}：error.code`);
  if (status !== undefined) eq(err.status, status, `${label}：error.status`);
  if (messageRe !== undefined) matches(err.message, messageRe, `${label}：error.message 应是可读中文`);
}

// ── 用例表 ────────────────────────────────────────────────────────────────

const tests = [
  // ══ 通用 ══════════════════════════════════════════════════════════════
  { group: '通用' },
  {
    name: 'help 在没有 token 时也能正常输出（cmdHelp 不联网、不读凭据）',
    fn: async () => {
      const r = await cliOk(['help'], { home: HOME_ANON });
      eq(r.json.ok, true, 'help 应返回 ok:true');
      eq(r.json.skill, 'dangerous-im', 'help 应标识 skill');
      expect(typeof r.json.usage === 'string' && r.json.usage.length > 0, 'help 应给出 usage');
      eq(state.requests.length, 0, 'help 不应发出任何网络请求');
    },
  },
  {
    name: 'help 里有「朋友圈 / 公众号 / 资料与图片」三组命令',
    fn: async () => {
      const r = await cliOk(['help'], { home: HOME_ANON });
      const missing = ['朋友圈', '公众号', '资料与图片'].filter((k) => !Array.isArray(r.json[k]));
      if (missing.length) pending(`help 分组尚未补全（缺 ${missing.join('、')}），待 CLI 落地后复跑`);
      expect(r.json['朋友圈'].some((s) => s.includes('moment-post')), '朋友圈分组应含 moment-post');
      expect(r.json['公众号'].some((s) => s.includes('article-post')), '公众号分组应含 article-post');
      expect(r.json['资料与图片'].some((s) => s.includes('image-upload')), '资料与图片分组应含 image-upload');
    },
  },
  {
    name: '未知命令给出可读报错（退出码 1 + ok:false）',
    fn: async () => {
      const r = await run(['momentz-post', 'x']);
      eq(r.status, 1, '未知命令应退出 1');
      eq(r.json && r.json.ok, false, '未知命令应输出 ok:false');
      includes(r.json.error.message, '未知命令', '未知命令提示');
    },
  },

  // ══ 朋友圈 ════════════════════════════════════════════════════════════
  { group: '朋友圈' },
  {
    name: 'moment-post 纯文字：blob_ids 为空数组、visibility 缺省 friends',
    fn: async () => {
      const r = await cliOk(['moment-post', '纯文字动态']);
      const post = lastHit('POST', /^\/api\/v1\/moments$/);
      expect(!!post, '应发出一次 POST /api/v1/moments');
      eq(post.json.text, '纯文字动态', '请求体 text');
      eq(post.json.blob_ids, [], '请求体 blob_ids 应为空数组');
      eq(post.json.visibility, 'friends', '缺省可见性应为 friends');
      eq(hits('POST', /\/images$/).length, 0, '纯文字不该上传任何图片');
      eq(r.json.ok, true, '输出应带 ok:true');
      eq(r.json.image_count, 0, '输出 image_count');
      eq(r.json.visibility, 'friends', '输出 visibility');
    },
  },
  {
    name: 'moment-post 带 2 图：两次 multipart、字段名是 file、blob_ids 顺序正确',
    fn: async () => {
      const r = await cliOk(['moment-post', '两张图', '--image', IMG_A, '--image', IMG_B]);
      const ups = hits('POST', /^\/api\/v1\/moments\/images$/);
      eq(ups.length, 2, '应上传两次（串行，每张一次）');
      for (const u of ups) {
        expect(!!u.file, `multipart 字段名必须是 file（实际收到的字段：${JSON.stringify((u.multipart || []).map((p) => p.name))}）`);
        eq(u.file.size, PNG.length, '上传字节数应与本地文件一致');
      }
      endsWith(ups[0].file.filename, 'a.png', '第一次上传应从 --image a.png 开始');
      endsWith(ups[1].file.filename, 'b.png', '第二次上传应是 --image b.png');      eq(state.uploads.map((u) => u.scope), ['moment', 'moment'], '两次都打到朋友圈桶');

      const post = lastHit('POST', /^\/api\/v1\/moments$/);
      eq(post.json.blob_ids, ['blob_m_1', 'blob_m_2'], 'blob_ids 顺序应与 --image 顺序一致');
      eq(post.json.visibility, 'friends', '可见性');
      eq(r.json.image_count, 2, '输出 image_count');
      eq(r.json.uploaded_blobs.map((b) => b.blob_id), ['blob_m_1', 'blob_m_2'], '输出 uploaded_blobs 顺序');
    },
  },
  {
    // QA 实测缺陷的回归看守：listFlag 曾经对 multi 的每个值也 split(',')，
    // 于是「路径含逗号时改用重复写法」这个承诺是假的 —— 两种写法都被切成碎片。
    // 现在语义是「重复写法逐字使用，只有单值回落分支才按逗号切」。
    name: 'moment-post 重复写 --image 保住含逗号的路径（逗号不再被当分隔符）',
    fn: async () => {
      const r = await cliOk(['moment-post', '逗号路径', '--image', IMG_COMMA, '--image', IMG_PLAIN]);
      eq(r.json.ok, true, '含逗号的真文件名应该能过');
      eq(r.json.image_count, 2, '两个真文件都应上传成功，image_count 应为 2');
      eq((r.json.uploaded_blobs || []).length, 2, 'uploaded_blobs 应有 2 项');
      // 逐字断言：path 必须原样含 "a,b.png"。如果它退化成 "a"，说明逗号又被当分隔符了。
      includes(
        String(r.json.uploaded_blobs[0].path),
        'a,b.png',
        'uploaded_blobs[0].path 必须逐字含 "a,b.png"（不能是切碎的 "a"）',
      );
      eq(
        r.json.uploaded_blobs.map((b) => path.basename(String(b.path))),
        ['a,b.png', 'plain.png'],
        'uploaded_blobs 的文件名顺序与重复写法一致，且逗号原样保留',
      );
      const ups = hits('POST', /^\/api\/v1\/moments\/images$/);
      eq(ups.length, 2, '应恰好上传两次');
      eq(ups[0].file.filename, 'a,b.png', '第一次 multipart 的文件名应逐字是 a,b.png');
      eq(ups[1].file.filename, 'plain.png', '第二次 multipart 的文件名应是 plain.png');
    },
  },
  {
    // 老的兼容写法不能因为上面那条修复而坏掉。
    name: 'moment-post 兼容写法 --image a.png,b.png 仍按逗号切成 2 张（不回归）',
    fn: async () => {
      const r = await cliOk(['moment-post', '逗号糖', '--image', `${IMG_A},${IMG_B}`]);
      eq(r.json.image_count, 2, '单值 + 逗号分隔仍是 2 张（回落分支的 split 行为不变）');
      const ups = hits('POST', /^\/api\/v1\/moments\/images$/);
      eq(ups.length, 2, '应恰好上传两次');
      endsWith(ups[0].file.filename, 'a.png', '切出来的第一个应是 a.png');
      endsWith(ups[1].file.filename, 'b.png', '切出来的第二个应是 b.png');
      eq(r.json.blob_ids, ['blob_m_1', 'blob_m_2'], 'blob_ids 顺序与切分顺序一致');
    },
  },
  {
    // --blob 与 --image 共用同一个 listFlag：两个 key 都必须既支持逐字重复、又保留逗号糖。
    name: '--blob 与 --image 共用 listFlag：重复写法不切逗号，逗号糖仍成立',
    fn: async () => {
      // ① 重复写法逐字保留（blob_id 里理论上也可能含逗号，行为必须与 --image 一致）
      await cliOk(['moment-post', '逗号 blob', '--blob', 'blob,x', '--blob', 'blob_y']);
      eq(
        lastHit('POST', /^\/api\/v1\/moments$/).json.blob_ids,
        ['blob,x', 'blob_y'],
        '重复写的 --blob 必须逐字保留（逗号不切）',
      );
      eq(hits('POST', /\/images$/).length, 0, '纯 --blob 不该上传任何图');

      // ② 兼容写法仍按逗号切（回落分支没坏）
      await cliOk(['moment-post', '逗号糖 blob', '--blob', 'blob_p,blob_q']);
      eq(
        lastHit('POST', /^\/api\/v1\/moments$/).json.blob_ids,
        ['blob_p', 'blob_q'],
        '--blob 的逗号分隔兼容写法必须仍切成 2 个',
      );
    },
  },
  {
    name: 'moment-post --private：visibility 只可能是 private',
    fn: async () => {
      await cliOk(['moment-post', '只给自己看', '--private']);
      const post = lastHit('POST', /^\/api\/v1\/moments$/);
      eq(post.json.visibility, 'private', '--private 应发 private');
      expect(['friends', 'private'].includes(post.json.visibility), 'visibility 只允许 friends/private');
    },
  },
  {
    name: 'moment-post 混用 --blob 与 --image：顺序固定「先 blob 后 image」',
    fn: async () => {
      const r = await cliOk(['moment-post', '混着来', '--image', IMG_A, '--blob', 'blob_z', '--image', IMG_B]);
      const post = lastHit('POST', /^\/api\/v1\/moments$/);
      eq(
        post.json.blob_ids,
        ['blob_z', 'blob_m_1', 'blob_m_2'],
        'blob_ids 必须是「先所有 --blob，再所有 --image」',
      );
      // image_count 是这条动态的图片总数（--blob + 上传得到的），不是「本次上传了几张」。
      // 规格 §1.2.1 已把口径写成契约：image_count = blob_ids.length，含 --blob。
      eq(r.json.image_count, post.json.blob_ids.length, 'image_count 应等于动态的图片总数');
      eq(r.json.image_count, 3, '1 个 --blob + 2 个 --image = 3 张图');
      // 同一小节的硬要求：「image_count 与 uploaded_blob_ids 两个断言都得写，写一个都会漏」。
      eq(r.json.uploaded_blob_ids, ['blob_m_1', 'blob_m_2'], 'uploaded_blob_ids 只含本次上传的 2 张');
      eq(r.json.blob_ids, ['blob_z', 'blob_m_1', 'blob_m_2'], '响应里的 blob_ids 应与请求体一致');
    },
  },
  {
    name: 'moment-post 10 张图：本地预检失败，且服务器一次请求都没收到',
    fn: async () => {
      const args = ['moment-post', '太多图了'];
      for (const p of IMG_TEN) args.push('--image', p);
      const r = await cliFail(args);
      matches(r.json.error.message, /9/, '预检错误应说明最多 9 张');
      eq(state.requests.length, 0, '预检失败时绝不能发出任何请求（否则留下孤儿 blob）');
    },
  },
  {
    name: 'moment-post 建对象失败：错误里带 uploaded_blob_ids，且 retries:0 只发一次',
    fn: async () => {
      failRule('POST', /^\/api\/v1\/moments$/, 503, 'db_unavailable', '服务器数据库暂时不可用，请稍后重试');
      const r = await cliFail(['moment-post', '会失败', '--image', IMG_A]);
      const posts = hits('POST', /^\/api\/v1\/moments$/);
      eq(posts.length, 1, '这些接口没有幂等键，retries 必须是 0（只能发一次）');
      eq(hits('POST', /^\/api\/v1\/moments\/images$/).length, 1, '图已上传成功，只该传一次');
      eq(r.json.error.code, 'db_unavailable', '错误码');
      eq(r.json.error.uploaded_blob_ids, ['blob_m_1'], '失败时必须回传已上传的 blob_id 供 --blob 复用');
      expect(typeof r.json.error.hint === 'string' && r.json.error.hint.length > 0, '应带可执行的 hint');
    },
  },
  {
    name: 'moment-like 两次：两次都真的发出、未重试、liked 由 true 转 false',
    fn: async () => {
      const a = await cliOk(['moment-like', '128']);
      eq(a.json.liked, true, '第一次点赞 liked:true');
      const b = await cliOk(['moment-like', '128']);
      eq(b.json.liked, false, '再点一次是取消，liked:false');
      const likes = hits('POST', /^\/api\/v1\/moments\/\d+\/like$/);
      eq(likes.length, 2, '两次调用应恰好发两次请求（切换语义不允许重试）');
      eq(likes[0].pathname, '/api/v1/moments/128/like', '点赞路径');
      eq(likes[0].json, {}, '点赞 body 应为空对象 {}');
    },
  },
  {
    name: 'moment-comment：body 只带 text，输出评论视图',
    fn: async () => {
      const r = await cliOk(['moment-comment', '128', '这张我也去过']);
      const post = lastHit('POST', /^\/api\/v1\/moments\/\d+\/comments$/);
      eq(post.json, { text: '这张我也去过' }, '评论请求体');
      eq(r.json.comment_id, 'c_m_1', '输出应是评论视图（passthrough，不额外包 ok）');
      eq(r.json.mine, true, '视图应带 mine');
    },
  },
  {
    name: 'moment-comment-delete：DELETE 到嵌套路径',
    fn: async () => {
      const r = await cliOk(['moment-comment-delete', '128', 'c_m_1']);
      const del = lastHit('DELETE', /^\/api\/v1\/moments\/\d+\/comments\/[^/]+$/);
      expect(!!del, '应 DELETE /api/v1/moments/{id}/comments/{cid}');
      eq(del.pathname, '/api/v1/moments/128/comments/c_m_1', '删除路径');
      eq(r.json.deleted, true, '输出应是 {deleted:true}');
    },
  },
  {
    name: 'moments：--cursor 数字游标原样透传为 before，--author 透传',
    fn: async () => {
      await cliOk(['moments', '--author', '42', '--limit', '3', '--cursor', '128']);
      const get = lastHit('GET', /^\/api\/v1\/moments$/);
      eq(get.query.before, '128', '数字游标必须原样透传（不能改写成别的格式）');
      eq(get.query.limit, '3', 'limit 透传');
      eq(get.query.author_id, '42', 'author_id 透传');
    },
  },

  // ══ 公众号 ════════════════════════════════════════════════════════════
  { group: '公众号' },
  {
    name: 'article-post --body-file 默认存草稿（publish:false）',
    fn: async () => {
      const md = path.join(WORK, 'draft.md');
      fs.writeFileSync(md, '# 标题\n\n---\n\n正文第一段。\n');
      const r = await cliOk(['article-post', '--title', '我的 NAS 折腾记', '--body-file', md]);
      const post = lastHit('POST', /^\/api\/v1\/articles$/);
      eq(post.json.publish, false, '不加 --publish 必须是草稿');
      includes(post.json.body, '正文第一段', '正文应从 --body-file 读出');
      eq(r.json.ok, true, '输出 ok:true');
      eq(r.json.status, 'draft', '输出 status 应为 draft');
      // 规格 §1.3.1：要判断「发出去了没」只认 published 布尔，别读 status（edit 时它是 'ok'）。
      eq(r.json.published, false, '草稿的 published 必须是 false');
      expect(typeof r.json.article_id === 'string' && r.json.article_id.length > 0, '输出应带 article_id');
    },
  },
  {
    name: 'article-post --publish：publish:true 且 status 为 published',
    fn: async () => {
      const md = path.join(WORK, 'pub.md');
      fs.writeFileSync(md, '正文\n');
      const r = await cliOk(['article-post', '--title', '发布会', '--body-file', md, '--publish']);
      eq(lastHit('POST', /^\/api\/v1\/articles$/).json.publish, true, '--publish 应发 publish:true');
      eq(r.json.status, 'published', '输出 status 应为 published');
      eq(r.json.published, true, '发布态的 published 必须是 true');
    },
  },
  {
    name: 'article-post 封面 --cover + 插图 --image：两次上传都打到文章桶',
    fn: async () => {
      const md = path.join(WORK, 'cover.md');
      fs.writeFileSync(md, '正文\n');
      const r = await cliOk(['article-post', '--title', '有图', '--body-file', md, '--cover', IMG_A, '--image', IMG_B, '--image', IMG_C]);
      const ups = hits('POST', /^\/api\/v1\/articles\/images$/);
      eq(ups.length, 3, '封面 + 2 张插图 = 三次上传（--image 是可重复的）');
      for (const u of ups) expect(!!u.file, '文章上传的 multipart 字段名也必须是 file');
      eq(ups.map((u) => u.file.filename).sort(), ['a.png', 'b.png', 'c.png'], '封面与插图都应上传');
      eq(state.uploads.map((u) => u.scope), ['article', 'article', 'article'], '三次都打到文章桶');
      const body = lastHit('POST', /^\/api\/v1\/articles$/).json;
      expect(state.uploads.some((u) => u.blob_id === body.cover_blob), `cover_blob 应来自本桶的上传（实际 ${JSON.stringify(body.cover_blob)}）`);
      eq(body.blob_ids.length, 2, 'blob_ids 应含 2 张插图，且封面不进 blob_ids');
      expect(!body.blob_ids.includes(body.cover_blob), '封面与插图必须是不同的 blob');
      eq(r.json.cover_blob, body.cover_blob, '输出应回显 cover_blob');
      // 规格 §1.2.1：文章的 image_count 只数正文插图，**不含封面**（服务端会自己把封面并进
      // article_images，CLI 再把封面算进来就会重复计）。这是最容易写错、也最难事后发现的一条。
      eq(r.json.image_count, 2, '文章 image_count 只数正文插图，不含封面');
    },
  },
  {
    name: 'article-post --cover-blob：直接引用已有 blob，不上传',
    fn: async () => {
      const md = path.join(WORK, 'coverblob.md');
      fs.writeFileSync(md, '正文\n');
      await cliOk(['article-post', '--title', '复用封面', '--body-file', md, '--cover-blob', 'blob_a_9']);
      eq(hits('POST', /^\/api\/v1\/articles\/images$/).length, 0, '--cover-blob 不该再上传任何图');
      eq(lastHit('POST', /^\/api\/v1\/articles$/).json.cover_blob, 'blob_a_9', 'cover_blob 应原样引用');
    },
  },
  {
    name: 'articles --mine：mine=1、limit 与复合游标 before 原样透传',
    fn: async () => {
      const cursor = '2025-11-12T03:04:05.123456789Z|art_88';
      await cliOk(['articles', '--mine', '--limit', '5', '--before', cursor]);
      const get = lastHit('GET', /^\/api\/v1\/articles$/);
      eq(get.query.mine, '1', '--mine 应发 mine=1');
      eq(get.query.limit, '5', 'limit 透传');
      eq(get.query.before, cursor, '文章游标是 <RFC3339Nano>|<article_id> 复合串，必须逐字透传');
    },
  },
  {
    name: 'article-edit 是整体覆盖：PATCH 且 title 与正文都重新提交',
    fn: async () => {
      const md = path.join(WORK, 'edit.md');
      fs.writeFileSync(md, '# 新正文\n\n改过了。\n');
      await cliOk(['article-edit', 'art_1', '--title', '新标题', '--body-file', md]);
      const patch = lastHit('PATCH', /^\/api\/v1\/articles\/[^/]+$/);
      expect(!!patch, '应 PATCH /api/v1/articles/{id}');
      eq(patch.pathname, '/api/v1/articles/art_1', 'PATCH 路径');
      eq(patch.json.title, '新标题', '整体覆盖必须带 title');
      includes(patch.json.body, '改过了', '整体覆盖必须带完整正文（不能只提交改动部分）');
    },
  },
  {
    name: 'article-comment：body 只带 text',
    fn: async () => {
      const r = await cliOk(['article-comment', 'art_1', '写得很实用']);
      eq(lastHit('POST', /^\/api\/v1\/articles\/[^/]+\/comments$/).json, { text: '写得很实用' }, '评论请求体');
      eq(r.json.comment_id, 'c_a_1', '输出应是 ArticleCommentView');
      eq(r.json.can_delete, true, '视图应带 can_delete');
    },
  },
  {
    name: 'article-comments：--before 与 --before-id 一起透传',
    fn: async () => {
      const cursor = '2025-11-12T03:04:05.123456789Z';
      await cliOk(['article-comments', 'art_1', '--before', cursor, '--before-id', '88']);
      const get = lastHit('GET', /^\/api\/v1\/articles\/[^/]+\/comments$/);
      eq(get.query.before, cursor, 'before 透传');
      eq(get.query.before_id, '88', 'before_id 透传（两个一起才能严格续读）');
    },
  },
  {
    name: 'article-like：切换语义，只发一次请求',
    fn: async () => {
      const r = await cliOk(['article-like', 'art_1']);
      eq(r.json.liked, true, 'liked:true');
      const likes = hits('POST', /^\/api\/v1\/articles\/[^/]+\/like$/);
      eq(likes.length, 1, '只该发一次（切换语义不允许自动重试）');
    },
  },
  {
    name: 'article-takedown / restore：body 必须是 {action:...}，不能空 body',
    fn: async () => {
      const down = await cliOk(['article-takedown', 'art_1']);
      const downReq = lastHit('POST', /^\/api\/v1\/articles\/[^/]+\/takedown$/);
      eq(downReq.json, { action: 'takedown' }, '下架必须显式带 action（空 body 服务端会拒）');
      eq(down.json.status, 'taken_down', '输出 status');

      const up = await cliOk(['article-restore', 'art_2']);
      const upReq = lastHit('POST', /^\/api\/v1\/articles\/[^/]+\/takedown$/);
      eq(upReq.json, { action: 'restore' }, '恢复必须显式带 action');
      eq(up.json.status, 'published', '输出 status');
    },
  },
  {
    name: 'article-takedown 非管理员：403 not_admin 有中文文案，且不重试',
    fn: async () => {
      failRule('POST', /^\/api\/v1\/articles\/[^/]+\/takedown$/, 403, 'not_admin', '只有管理员能下架/恢复文章');
      const r = await cliFail(['article-takedown', 'art_1']);
      assertError(r, { code: 'not_admin', status: 403, messageRe: /管理员/ }, '非管理员下架');
      eq(hits('POST', /\/takedown$/).length, 1, '管理动作失败要让人看见，不该自动重试');
    },
  },
  {
    name: '对草稿评论：400 article_not_open 有中文文案',
    fn: async () => {
      failRule('POST', /^\/api\/v1\/articles\/[^/]+\/comments$/, 400, 'article_not_open', '草稿或被下架的文章不接受新评论');
      const r = await cliFail(['article-comment', 'art_draft', '试试']);
      assertError(r, { code: 'article_not_open', status: 400, messageRe: /草稿|下架/ }, '草稿评论');
    },
  },
  {
    name: 'article-post 超长正文：900KB 预检失败，且一次请求都不发',
    fn: async () => {
      const big = path.join(WORK, 'big.md');
      fs.writeFileSync(big, 'a'.repeat(950 * 1024));
      const r = await cliFail(['article-post', '--title', '超长', '--body-file', big, '--cover', IMG_A]);
      matches(r.json.error.message, /900|1\s*MB|1MB/i, '预检错误应说明请求体上限');
      eq(state.requests.length, 0, '预检失败时不该上传封面、也不该发 POST');
    },
  },

  // ══ 资料与图片 ════════════════════════════════════════════════════════
  { group: '资料与图片' },
  {
    name: 'profile-set --nickname：只带给出的键',
    fn: async () => {
      const r = await cliOk(['profile-set', '--nickname', '[AI] 小助手']);
      const patch = lastHit('PATCH', /^\/api\/v1\/me\/profile$/);
      expect(!!patch, '应 PATCH /api/v1/me/profile');
      eq(patch.json, { nickname: '[AI] 小助手' }, '未给出的键不该出现在 body 里');
      eq(r.json.nickname, '[AI] 小助手', '输出应是脱敏 accountView');
    },
  },
  {
    name: 'avatar-set：multipart 字段名是 file',
    fn: async () => {
      const r = await cliOk(['avatar-set', '--image', IMG_A]);
      const post = lastHit('POST', /^\/api\/v1\/me\/avatar$/);
      expect(!!post, '应 POST /api/v1/me/avatar');
      expect(!!post.file, '头像上传的 multipart 字段名必须是 file');
      eq(r.json.width, 256, '头像会被服务端裁成 256');
    },
  },
  {
    name: 'image-upload --scope moment / article 打到不同端点',
    fn: async () => {
      const m = await cliOk(['image-upload', '--scope', 'moment', '--image', IMG_A]);
      eq(hits('POST', /^\/api\/v1\/moments\/images$/).length, 1, 'scope=moment 应打到 /moments/images');
      eq(hits('POST', /^\/api\/v1\/articles\/images$/).length, 0, 'scope=moment 不该碰文章桶');
      eq(m.json.ok, true, '输出 ok:true');
      eq(m.json.scope, 'moment', '输出 scope');
      eq(m.json.blobs.map((b) => b.blob_id), ['blob_m_1'], '输出 blob_id');

      resetState();
      const a = await cliOk(['image-upload', '--scope', 'article', '--image', IMG_A, '--image', IMG_B]);
      eq(hits('POST', /^\/api\/v1\/articles\/images$/).length, 2, 'scope=article 应打到 /articles/images');
      eq(hits('POST', /^\/api\/v1\/moments\/images$/).length, 0, 'scope=article 不该碰朋友圈桶');
      eq(a.json.blobs.map((b) => b.blob_id), ['blob_a_1', 'blob_a_2'], '输出两个 blob_id');
    },
  },
  {
    name: 'image-save：落盘字节数与服务端返回一致',
    fn: async () => {
      // 用相对路径：image-save 的契约是「输出必须落在当前工作目录内」（主理人 Q4 拍板），
      // 所以它本来就该用相对路径调用。绝对路径在 macOS 上还会踩 /var → /private/var
      // 符号链接的前缀比对问题（已单独报给 CLI 工程师，不在这里断言）。
      const out = 'saved.png';
      const abs = path.join(WORK, out);
      const r = await cliOk(['image-save', 'blob_m_1', out]);
      eq(r.json.ok, true, '输出 ok:true');
      eq(r.json.bytes, PNG.length, '输出 bytes');
      expect(fs.existsSync(abs), '图片应真的落盘');
      eq(fs.statSync(abs).size, PNG.length, '磁盘字节数应与服务端一致');
      eq(r.json.mime, 'image/png', 'mime');
    },
  },
  {
    name: 'image-save 不带 --force 不覆盖已有文件',
    fn: async () => {
      const out = 'saved.png';
      const abs = path.join(WORK, out);
      // 独立于上一条用例地准备前置文件，避免结果依赖执行顺序。
      if (!fs.existsSync(abs)) fs.writeFileSync(abs, 'pre-existing');
      const before = fs.statSync(abs).size;
      const r = await cliFail(['image-save', 'blob_m_1', out]);
      matches(r.json.error.message, /已存在|覆盖|force/i, '应说明目标文件已存在、需要 --force');
      eq(fs.statSync(abs).size, before, '拒绝覆盖时文件不该被改动');
    },
  },
  {
    name: 'image-save 接受 cwd 内的绝对路径（74ae876 的回归看守）',
    fn: async () => {
      // 这条守的是「路径归一化」：WORK 由 mkdtemp 拼出的是 /var/folders/...，
      // 而子进程的 process.cwd() 拿到的是 /private/var/folders/...，
      // 两者是同一个目录的两种写法。只做字符串前缀比对会误拒 —— 那正是 74ae876 修掉的老 bug。
      const abs = path.join(WORK, 'abs-inside.png');
      expect(!abs.startsWith('/private/'), '前置条件：本用例必须用未解软链的绝对路径写法');
      const r = await cliOk(['image-save', 'blob_m_1', abs]);
      eq(r.json.ok, true, 'cwd 内的绝对路径应被接受');
      eq(r.json.bytes, PNG.length, '输出 bytes');
      eq(fs.statSync(abs).size, PNG.length, '文件应真的落盘');
      expect(fs.existsSync(abs), '落盘位置应是调用方传的那个路径（不能是 realpath 后的另一个路径）');
    },
  },
  {
    name: 'image-save 拒绝三种越界路径（护栏未被放宽）',
    fn: async () => {
      const outside = path.join(os.tmpdir(), `dangerous-e2e-outside-${process.pid}.png`);
      const r1 = await cliFail(['image-save', 'blob_m_1', outside]);
      matches(r1.json.error.message, /工作目录/, 'cwd 之外的绝对路径必须被拒，且文案要点明是工作目录限制');
      expect(!fs.existsSync(outside), '被拒时不该写出任何文件');

      // 前缀冒充：/a/bc 不能被当成 /a/b 的子目录。少一个 path.sep 就是越权。
      const sibling = `${WORK}-sibling`;
      fs.mkdirSync(sibling, { recursive: true });
      try {
        const target = path.join(sibling, 'evil.png');
        const r2 = await cliFail(['image-save', 'blob_m_1', target]);
        matches(r2.json.error.message, /工作目录/, '同名前缀的兄弟目录必须被拒（前缀比对要带 path.sep）');
        expect(!fs.existsSync(target), '被拒时不该写出任何文件');
      } finally {
        fs.rmSync(sibling, { recursive: true, force: true });
      }

      // 相对路径向上穿越
      const r3 = await cliFail(['image-save', 'blob_m_1', '../escape.png']);
      matches(r3.json.error.message, /工作目录/, '../ 穿越到 cwd 之外必须被拒');
      expect(!fs.existsSync(path.join(WORK, '..', 'escape.png')), '被拒时不该写出任何文件');
    },
  },
  {
    name: 'image-save 的软链归一化：目标用软链别名、cwd 本身是软链，都必须通过',
    fn: async () => {
      // 这条守的是 74ae876 修掉的另一类问题（比 /var↔/private/var 更普遍）：
      // 同一个目录可以有很多种写法（软链别名、符号链接目录）。只做字符串前缀比对，
      // 「明明在 cwd 内」的路径会被判越界，而且报错还会说「必须在当前工作目录内」——
      // 错误信息本身在撒谎。归一化两侧才成立。
      const realDir = path.join(WORK, 'sl-real');
      const linkDir = path.join(WORK, 'sl-link');
      fs.mkdirSync(realDir, { recursive: true });
      try { fs.rmSync(linkDir, { force: true }); } catch { /* 首次不存在 */ }
      fs.symlinkSync(realDir, linkDir, 'dir');
      try {
        // 情形 A：cwd 是真实目录，目标路径用「软链别名拼出的绝对路径」写 —— 同一个目录的另一种拼法。
        const viaLink = path.join(linkDir, 'via-link.png');
        const a = await cliOk(['image-save', 'blob_m_1', viaLink], { cwd: realDir });
        eq(a.json.ok, true, '目标路径用软链别名拼写时应通过（不做归一化就会误拒）');
        expect(fs.existsSync(path.join(realDir, 'via-link.png')), '文件应落在软链指向的真实目录里');
        eq(a.json.path, viaLink, '输出的 path 必须是调用方那条路径（path.resolve 结果），不能是解开软链后的路径');

        // 情形 B：cwd 本身就是软链，用相对路径。
        const b = await cliOk(['image-save', 'blob_m_1', 'inside.png'], { cwd: linkDir });
        eq(b.json.ok, true, 'cwd 是软链时相对路径必须通过');
        expect(fs.existsSync(path.join(realDir, 'inside.png')), '相对路径应写进软链指向的真实目录');
      } finally {
        fs.rmSync(realDir, { recursive: true, force: true });
        try { fs.rmSync(linkDir, { force: true }); } catch { /* 已清理 */ }
      }
    },
  },
];

// ── 跑 ────────────────────────────────────────────────────────────────────

const results = [];
let pass = 0;
let failed = 0;
let pendings = 0;

console.log('危险 IM 社交命令验收（本地假服务器，不联网 / 不需要账号 / 不需要 ssh）');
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
          console.log(`        ${r.method} ${r.pathname}${Object.keys(r.query).length ? '?' + new URLSearchParams(r.query) : ''} body=${trunc(JSON.stringify(r.json), 200)}`);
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
