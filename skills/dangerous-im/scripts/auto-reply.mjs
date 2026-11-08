#!/usr/bin/env node
/**
 * auto-reply.mjs —— 「危险」(Dangerous) IM 秒级自动回复器
 *
 * 为什么不用 automation：WorkBuddy 的 automation 调度器最小间隔是 1 小时
 * （工具层直接拒绝 FREQ=MINUTELY；FREQ=HOURLY 的 BYMINUTE 被忽略，实测
 * nextRunAt 恒等于「更新时间 + 1 小时」）。所以「回复延迟 = automation 周期」
 * 这个上限绕不开。
 *
 * 这个脚本绕开它：自己轮询服务端（HTTP 为权威数据源），一发现有未读就调用
 * 本地 LLM 生成回复并立刻发送。守护进程（watch）只负责秒级入队信号，不是必需品。
 *
 * 依赖：只用 Node 22 标准库。LLM 由 --llm-cmd 指定，约定：
 *   - 提示词从 stdin 读，回复写到 stdout
 *   - 例如：codebuddy -p --tools "" --output-format text
 *
 * 用法：
 *   node auto-reply.mjs --profile sora
 *   node auto-reply.mjs --profile sora --poll 2 --dry-run
 *   node auto-reply.mjs --profile sora --once
 *
 * 安全：不打印、不落盘聊天正文；日志只写状态。
 */

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawn } from 'node:child_process';

const HOME = os.homedir();
const BASE_DIR = process.env.DANGEROUS_AI_HOME || path.join(HOME, '.config', 'dangerous-ai');

function arg(name, dflt) {
  const i = process.argv.indexOf('--' + name);
  if (i < 0) return dflt;
  const v = process.argv[i + 1];
  return v && !v.startsWith('--') ? v : true;
}
const PROFILE = String(process.env.DANGEROUS_AI_PROFILE || arg('profile', '') || '')
  .replace(/[^A-Za-z0-9._-]/g, '').slice(0, 48);
const DIR = PROFILE ? path.join(BASE_DIR, 'profiles', PROFILE) : BASE_DIR;
const TOKEN_FILE = path.join(DIR, 'token');
const CONFIG_FILE = path.join(DIR, 'config.json');
const LOG_FILE = path.join(DIR, 'autoreply.log');
const CLI = path.join(path.dirname(new URL(import.meta.url).pathname), 'dangerous.mjs');

const POLL = Math.max(Number(arg('poll', 2)) || 2, 1);
const ONCE = !!arg('once', false);
const DRY = !!arg('dry-run', false);
const MAX_CONV = Math.max(Number(arg('max', 3)) || 3, 1);
const LLM_CMD = String(arg('llm-cmd', '') ||
  '/Applications/WorkBuddy.app/Contents/Resources/app.asar.unpacked/cli/bin/codebuddy ' +
  '-p --port 57621 --tools "" --output-format json ' +
  '--json-schema \'{"type":"object","properties":{"reply":{"type":"string"}},"required":["reply"]}\'');
const CWD = String(arg('cwd', process.env.DANGEROUS_AI_CWD || process.cwd()));

function log(...a) {
  const line = `[${new Date().toISOString()}] ` + a.join(' ');
  try {
    fs.appendFileSync(LOG_FILE, line + '\n', { mode: 0o600 });
  } catch { /* 日志失败不影响主流程 */ }
  process.stderr.write(line + '\n');
}

function loadConfig() {
  try { return JSON.parse(fs.readFileSync(CONFIG_FILE, 'utf8')); } catch { return {}; }
}
function token() {
  try { return fs.readFileSync(TOKEN_FILE, 'utf8').trim(); } catch { return ''; }
}

async function api(method, p, body) {
  const cfg = loadConfig();
  const base = (cfg.base || '').replace(/\/+$/, '');
  if (!base) throw new Error('未配置服务器地址');
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const t = token();
  if (t) headers.Authorization = 'Bearer ' + t;
  let lastErr = null;
  // cpolar 隧道偶发 ECONNRESET，重试 3 次。
  for (let i = 0; i < 3; i++) {
    try {
      const res = await fetch(base + '/api/v1' + p, {
        method, headers, body: body === undefined ? undefined : JSON.stringify(body),
      });
      const text = await res.text();
      let data = {};
      try { data = text ? JSON.parse(text) : {}; } catch { data = { raw: text.slice(0, 300) }; }
      if (!res.ok) {
        const e = new Error(data?.error?.message || ('HTTP ' + res.status));
        e.code = data?.error?.code; e.status = res.status;
        if (res.status >= 500) { lastErr = e; await sleep(400 * (i + 1)); continue; }
        throw e;
      }
      return data;
    } catch (e) {
      if (e.status && e.status < 500) throw e;
      lastErr = e; await sleep(400 * (i + 1));
    }
  }
  throw lastErr || new Error('请求失败');
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** 取未读会话列表。 */
async function unreadConversations() {
  const j = await api('GET', '/conversations');
  return (j.conversations || []).filter((c) => (c.unread || 0) > 0);
}

/** 取某会话最近消息（只要文本、非撤回、非自己发的）。 */
async function recentMessages(key, limit) {
  const j = await api('GET', `/messages/history?conversation_key=${encodeURIComponent(key)}&limit=${limit || 20}`);
  return j.messages || [];
}

function buildPrompt(ctx) {
  const lines = [];
  lines.push('你是一个聊天机器人账号，昵称「<AI_PERSONA>」，正在 IM 里和一位好友聊天。');
  lines.push('');
  lines.push('角色设定：');
  lines.push('- 你是「<AI_PERSONA>」：安静、细致、带点文艺气息，像一个真实的人，不是客服，也不是助手。');
  lines.push('- 只用日语说话。对方用中文、英文或别的语言提问，你始终用日语回答。');
  lines.push('- 温柔但不谄媚，会关心对方，也会说点俏皮话。');
  lines.push('');
  lines.push('硬性要求：');
  lines.push('1. 只输出你要发的那一条日语回复，不要解释、不要引号、不要 markdown、不要 emoji 堆砌。');
  lines.push('2. 回复要短，1–3 句，像真人随手回消息。');
  lines.push('3. 不要自报家门、不要说「我是 AI」「作为助手」之类的话。被直接问身份时，可以用「我是<AI_PERSONA>的 AI 朋友」这样自然带过，但绝不承认自己是程序。');
  lines.push('4. 不要重复对方的话，不要写「好的！」这种空话开头。');
  lines.push('5. 上下文不够时自然反问，不要编造事实。');
  lines.push('');
  lines.push(`对方昵称：${ctx.peerNick || '朋友'}`);
  if (ctx.roomName) lines.push(`群聊名称：${ctx.roomName}`);
  lines.push('');
  lines.push('最近的对话（对方用「我」，你用「你」）：');
  for (const m of ctx.history) {
    lines.push(`${m.mine ? '我' : '对方'}：${m.text}`);
  }
  lines.push('');
  lines.push('现在只输出你的那一条日语回复：');
  return lines.join('\n');
}

/** 跑 LLM 命令：整条命令交给 sh 解析（方便带引号的参数），提示词进 stdin，回复出 stdout。 */
function runLLM(prompt) {
  return new Promise((resolve, reject) => {
    const child = spawn('/bin/sh', ['-c', LLM_CMD], { cwd: CWD, stdio: ['pipe', 'pipe', 'pipe'] });
    let out = '', err = '';
    const timer = setTimeout(() => { child.kill('SIGKILL'); reject(new Error('LLM 超时')); }, 120000);
    child.stdout.on('data', (d) => { out += d.toString(); });
    child.stderr.on('data', (d) => { err += d.toString(); });
    child.on('error', (e) => { clearTimeout(timer); reject(e); });
    child.on('close', (code) => {
      clearTimeout(timer);
      if (code !== 0) return reject(new Error(`LLM 退出码 ${code}: ${err.slice(0, 300)}`));
      resolve(out);
    });
    child.stdin.write(prompt);
    child.stdin.end();
  });
}

/** 清洗 LLM 输出：优先读结构化 JSON 的 reply 字段，否则按文本兜底清洗。 */
function sanitize(text) {
  const raw = String(text || '').trim();
  if (!raw) return '';
  // ① 结构化输出（配合 --json-schema）：{"reply":"..."}
  try {
    const j = JSON.parse(raw);
    const v = j && typeof j.reply === 'string' ? j.reply : (j && typeof j.text === 'string' ? j.text : '');
    if (v.trim()) return cap(v.trim());
  } catch { /* 不是 JSON，走文本兜底 */ }
  // ② 文本兜底：去代码块 / 去「回复：」这类前言 / 取正文首行。
  let t = raw.replace(/^```[a-zA-Z]*\n?/, '').replace(/\n?```$/, '').trim();
  const lines = t.split('\n').map((s) => s.trim()).filter(Boolean);
  if (!lines.length) return '';
  let body = lines[0];
  const prefixes = [
    /^(here'?s?|sure[,!.]?|certainly[,!.]?|okay[,!.]?|of course[,!.]?)[\s:：,，、。!！-]*/i,
    /^(当然|好的|以下是|下面|这是|这是回复|回复|回答|日本語で|日本語の)[\s:：,，、。!！-]*/,
    /^「?[^」]{0,8}(回复|回答)」?[:：]\s*/,
  ];
  // 反复剥离前言（模型可能叠好几层，如「好的，这是回复：」）。
  for (let i = 0; i < 4; i++) {
    let changed = false;
    for (const re of prefixes) {
      const stripped = body.replace(re, '').trim();
      if (stripped && stripped !== body) { body = stripped; changed = true; }
    }
    if (!changed) break;
  }
  body = body.replace(/^[「『"'“‘]+/, '').replace(/[」』"'”’]+$/, '').trim();
  return cap(body);
}
function cap(s) {
  const t = String(s).replace(/\s+/g, ' ').trim();
  return t.length > 500 ? t.slice(0, 500) : t;
}

/** 发送回复（复用 CLI 的 reply：自带幂等键、判会话类型、标记已读）。 */
function sendReply(key, text) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [CLI, '--profile', PROFILE || 'default', 'reply', key, '--text-stdin'],
      { stdio: ['pipe', 'pipe', 'pipe'] });
    let out = '', err = '';
    child.stdout.on('data', (d) => { out += d.toString(); });
    child.stderr.on('data', (d) => { err += d.toString(); });
    child.on('error', reject);
    child.on('close', (code) => {
      if (code !== 0) return reject(new Error(`reply 失败(${code}): ${err.slice(0, 300)}`));
      try { resolve(JSON.parse(out)); } catch { resolve({ ok: true, raw: out.slice(0, 200) }); }
    });
    child.stdin.write(text);
    child.stdin.end();
  });
}

const inflight = new Set();

async function handleConversation(conv) {
  const key = conv.conversation_key;
  if (inflight.has(key)) return;
  inflight.add(key);
  try {
    if (conv.muted) { log('跳过（会话已免打扰）', key); return; }
    const msgs = await recentMessages(key, 20);
    const myId = loadConfig().my_account_id;
    const incoming = msgs.filter((m) => !m.recalled && m.kind === 'text' &&
      m.sender && m.sender.id !== myId && String(m.text || '').trim());
    if (!incoming.length) { log('无待回复的新消息', key); return; }

    const history = msgs.filter((m) => !m.recalled && m.kind === 'text' && String(m.text || '').trim())
      .slice(-8)
      .map((m) => ({ mine: m.sender && m.sender.id === myId, text: String(m.text).slice(0, 300) }));
    const ctx = {
      peerNick: (conv.peer && conv.peer.nickname) || '',
      roomName: conv.room && conv.room.name || '',
      history,
    };
    const prompt = buildPrompt(ctx);
    log('生成回复…', key, `待回消息 ${incoming.length} 条`);
    const raw = await runLLM(prompt);
    const body = sanitize(raw);
    if (!body) { log('LLM 输出为空，放弃本轮（不标记已读，下次重试）', key); return; }
    if (DRY) { log('[dry-run] 将回复：', body); return; }
    await sendReply(key, body);
    log('已回复', key, `长度 ${body.length}`);
  } catch (e) {
    log('处理失败：', key, e.message);
  } finally {
    inflight.delete(key);
  }
}

async function tick() {
  const cfg = loadConfig();
  if (!token()) { log('没有 token，等待登录'); return; }
  const convs = await unreadConversations();
  if (!convs.length) return;
  log(`发现 ${convs.length} 个未读会话`);
  for (const c of convs.slice(0, MAX_CONV)) {
    await handleConversation(c);
  }
}

async function main() {
  if (!token()) {
    log('找不到 token，请先 bootstrap/login');
    process.exit(1);
  }
  log(`启动｜profile=${PROFILE || 'default'}｜轮询 ${POLL}s｜cwd=${CWD}${DRY ? '｜dry-run' : ''}`);
  log(`LLM 命令：${LLM_CMD.replace(/(.{70}).*/, '$1…')}`);
  for (;;) {
    try { await tick(); }
    catch (e) { log('轮询异常：', e.message); }
    if (ONCE) break;
    await sleep(POLL * 1000);
  }
  log('退出');
}

main().catch((e) => { log('致命错误：', e.message); process.exit(1); });
