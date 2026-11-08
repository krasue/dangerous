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
const DEFAULT_BASE = 'https://<N0_PUBLIC_HOST>';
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

function config() {
  const c = readJSON(CONFIG_FILE, null);
  if (c && c.base) return c;
  const init = { base: DEFAULT_BASE, device_id: 'ai-' + crypto.randomUUID() };
  writeJSON(CONFIG_FILE, init);
  return init;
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

/** 调 /api/v1/*；opts.raw=true 时直接拼路径（用于 /api/healthz）。 */
async function api(method, p, body, opts = {}) {
  const cfg = config();
  const base = cfg.base.replace(/\/+$/, '');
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
      if (res.status >= 500 && attempt < attempts) {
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

function parseArgs(list) {
  const flags = {};
  const pos = [];
  for (let i = 0; i < list.length; i++) {
    const a = list[i];
    if (a.startsWith('--')) {
      const k = a.slice(2);
      if (i + 1 < list.length && !list[i + 1].startsWith('--')) flags[k] = list[++i];
      else flags[k] = true;
    } else pos.push(a);
  }
  return { flags, pos };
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
  if (!s) die('用法：configure <服务器地址>，例如 configure https://<N0_PUBLIC_HOST>');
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
      const u = new URL(cfg.base);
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
    实时守护: ['watch（常驻，交给 launchd 托管）', 'watch-status'],
    约定: [
      '密码只走 --password-stdin 或 DANGEROUS_AI_PASSWORD，绝不落盘、绝不打印。',
      '--profile <名> 或 DANGEROUS_AI_PROFILE=<名>：多空间独立身份（独立 token/spool/守护）。',
      '会话键格式 r:<群id> / d:<小id>:<大id>。',
      '所有输出均为 JSON；失败时 {ok:false,error:{...}} 且退出码 1。',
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
const { flags, pos } = parseArgs(argv.slice(1));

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
  watch: cmdWatch,
  'watch-status': cmdWatchStatus,
  help: cmdHelp,
};

(async () => {
  const fn = table[cmd];
  if (!fn) die('未知命令：' + cmd + '（执行 help 查看全部命令）');
  try {
    await fn(flags, pos);
  } catch (e) {
    die(e.message || String(e), { code: e.code, status: e.status });
  }
})();
