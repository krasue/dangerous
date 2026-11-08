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
 * LLM 生成回复并立刻发送。守护进程（watch）只负责秒级入队信号，不是必需品。
 *
 * LLM 后端与故障切换：
 *   默认链 minimax → deepseek → ollama，全部从 ~/.workbuddy/models.json 读端点与凭据
 *   （运行时读取，不复制、不落盘、不打印）。额度用尽 / 限流 / 5xx / 网络错误时，
 *   该后端进入冷却期并自动切到下一个；冷却期满后下一条消息会重新回探主模型，
 *   所以主模型额度恢复后会自动切回来，不是一次性永久切走。
 *
 *   --llm-chain minimax,deepseek,ollama  自定义顺序（可只写一个）
 *   --llm <单个后端>                      单后端覆盖，等于只写一个的链
 *   --cooldown 600                      额度类故障冷却秒数（默认 600）
 *   --model <id>                        覆盖链里所有后端的模型 id（一般别用）
 *   cmd:<命令>                          自定义后端：提示词进 stdin，回复出 stdout
 *
 * 用法：
 *   node auto-reply.mjs --profile sora
 *   node auto-reply.mjs --profile sora --once --dry-run
 *   node auto-reply.mjs --profile sora --llm-chain minimax,deepseek
 *
 * 安全：不打印、不落盘聊天正文与 API Key；日志只写状态。
 */

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawn } from 'node:child_process';

const HOME = os.homedir();
const BASE_DIR = process.env.DANGEROUS_AI_HOME || path.join(HOME, '.config', 'dangerous-ai');
const MODELS_FILE = process.env.DANGEROUS_AI_MODELS_FILE || path.join(HOME, '.workbuddy', 'models.json');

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
const DEFAULT_CHAIN = 'minimax,deepseek,ollama';
const CHAIN_STR = String(arg('llm-chain', '') || arg('llm', '') || DEFAULT_CHAIN);
const CHAIN_NAMES = CHAIN_STR.split(',').map((s) => s.trim()).filter(Boolean);
const LLM_MODEL_OVERRIDE = String(arg('model', '') || '');
const CWD = String(arg('cwd', process.env.DANGEROUS_AI_CWD || process.cwd()));
const MAX_TOKENS = Math.max(Number(arg('max-tokens', 1200)) || 1200, 64);
const COOLDOWN_MS = Math.max(Number(arg('cooldown', 600)) || 600, 0) * 1000;
const SOFT_COOLDOWN_MS = 60 * 1000;   // 非额度类故障（网络抖动等）的短冷却
const cooldownUntil = new Map();       // 后端名 -> 冷却截止时间戳（仅内存，重启即回探）

function log(...a) {
  const line = `[${new Date().toISOString()}] ` + a.join(' ');
  try { fs.appendFileSync(LOG_FILE, line + '\n', { mode: 0o600 }); } catch { /* 日志失败不影响主流程 */ }
  process.stderr.write(line + '\n');
}

function loadConfig() {
  try { return JSON.parse(fs.readFileSync(CONFIG_FILE, 'utf8')); } catch { return {}; }
}
function token() {
  try { return fs.readFileSync(TOKEN_FILE, 'utf8').trim(); } catch { return ''; }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function api(method, p, body) {
  const cfg = loadConfig();
  const base = (cfg.base || '').replace(/\/+$/, '');
  if (!base) throw new Error('未配置服务器地址');
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const t = token();
  if (t) headers.Authorization = 'Bearer ' + t;
  let lastErr = null;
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

// ── LLM 后端 ────────────────────────────────────────────────────────────

/** 从 ~/.workbuddy/models.json 解析出一条有序的后端链。凭据只留在内存里。 */
function resolveChain() {
  let list = [];
  try { list = JSON.parse(fs.readFileSync(MODELS_FILE, 'utf8')); } catch { /* 无配置 */ }
  if (!Array.isArray(list) || !list.length) throw new Error('读不到 ' + MODELS_FILE);
  const pick = (pred) => list.find(pred);
  // 优先按 vendor 字段找（用户可能把云端模型挂到自己的网关/代理上，URL 会变）；
// URL 只作为 vendor 缺失时的兜底。
  const byName = {
    minimax: () => pick((m) => /minimax/i.test(m.vendor || ''))
      || pick((m) => /minimaxi\.com/i.test(m.url || '')),
    deepseek: () => pick((m) => /deepseek/i.test(m.vendor || ''))
      || pick((m) => /deepseek\.com/i.test(m.url || '')),
    ollama: () => pick((m) => /ollama/i.test(m.vendor || ''))
      || pick((m) => /localhost:11434|127\.0\.0\.1:11434/.test(m.url || '')),
  };
  const chain = [];
  for (const raw of CHAIN_NAMES) {
    // cmd:<命令> 自定义后端。
    if (raw.startsWith('cmd:')) {
      chain.push({ kind: 'cmd', cmd: raw.slice(4), name: 'cmd', label: '自定义命令' });
      continue;
    }
    const key = raw.toLowerCase();
    const entry = byName[key] ? byName[key]() : null;
    if (!entry) { log('链里的后端不可用，跳过：', raw); continue; }
    chain.push({
      kind: 'openai',
      url: entry.url,
      apiKey: entry.apiKey || '',
      model: LLM_MODEL_OVERRIDE || entry.id,
      name: key,
      label: `${key} (${entry.id})`,
    });
  }
  if (!chain.length) throw new Error('没有任何可用 LLM 后端：' + CHAIN_STR);
  return chain;
}

/** 判断是不是「额度用完 / 限流 / 服务端不可用」这类该换后端的错误。 */
function isQuotaError(e) {
  const s = String(e?.message || '').toLowerCase();
  const code = e?.status || 0;
  if (code === 402 || code === 429 || code >= 500) return true;
  return /quota|insufficient|balance|rate.?limit|too many requests|exceeded|额度|余额|欠费|限流|频率|1401|1004|payment|billing/.test(s);
}

/** 去掉模型输出的 <think>…</think> 思考块（MiniMax / Qwen 推理模型会带）。 */
function stripThink(text) {
  return String(text || '').replace(/<think>[\s\S]*?<\/think>/gi, '').replace(/<\/?think>/gi, '').trim();
}

/** 跑 OpenAI 兼容 chat/completions。 */
async function callOpenAI(llm, system, user) {
  const body = {
    model: llm.model,
    messages: [{ role: 'system', content: system }, { role: 'user', content: user }],
    max_tokens: MAX_TOKENS,
    temperature: 0.6,
    top_p: 0.9,
  };
  const headers = { 'Content-Type': 'application/json' };
  if (llm.apiKey) headers.Authorization = 'Bearer ' + llm.apiKey;
  const res = await fetch(llm.url, { method: 'POST', headers, body: JSON.stringify(body) });
  const text = await res.text();
  let j = {};
  try { j = JSON.parse(text); } catch {
    const e = new Error('LLM 返回非 JSON (HTTP ' + res.status + ')：' + text.slice(0, 200));
    e.status = res.status; throw e;
  }
  if (j.error || !res.ok) {
    const e = new Error('LLM 报错 (HTTP ' + res.status + ')：'
      + String(j.error?.message || j.error?.code || JSON.stringify(j.error) || text).slice(0, 200));
    e.status = res.status;
    e.code = j.error?.code || j.error?.type || '';
    throw e;
  }
  const msg = j.choices?.[0]?.message || {};
  return stripThink(msg.content || msg.reasoning_content || '');
}

/** 跑自定义命令：提示词进 stdin，回复出 stdout。 */
function runCmd(cmd, prompt) {
  return new Promise((resolve, reject) => {
    const child = spawn('/bin/sh', ['-c', cmd], { cwd: CWD, stdio: ['pipe', 'pipe', 'pipe'] });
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
  const raw = stripThink(text);
  if (!raw) return '';
  try {
    const j = JSON.parse(raw);
    const v = j && typeof j.reply === 'string' ? j.reply : (j && typeof j.text === 'string' ? j.text : '');
    if (v.trim()) return cap(v.trim());
  } catch { /* 不是 JSON，走文本兜底 */ }
  let t = raw.replace(/^```[a-zA-Z]*\n?/, '').replace(/\n?```$/, '').trim();
  const lines = t.split('\n').map((s) => s.trim()).filter(Boolean);
  if (!lines.length) return '';
  let body = lines[0];
  const prefixes = [
    /^(here'?s?|sure[,!.]?|certainly[,!.]?|okay[,!.]?|of course[,!.]?)[\s:：,，、。!！-]*/i,
    /^(当然|好的|以下是|下面|这是|这是回复|回复|回答|日本語で|日本語の)[\s:：,，、。!！-]*/,
    /^「?[^」]{0,8}(回复|回答)」?[:：]\s*/,
  ];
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

// ── 提示词 ──────────────────────────────────────────────────────────────

// 系统提示词整段用日语写——模型会跟着提示词的语言说话；
// 提示词写成中文时，模型常把中文词混进日语句子里。
const SYSTEM_PROMPT = [
  'あなたは IM チャットで親しい相手と話している bots アカウント「<AI_PERSONA>」です。',
  '',
  '【人物】',
  '・<AI_PERSONA>：静かで细致、带一点文艺气息。像真人，不像客服，也不像助手。',
  '・日本語だけで話してください。相手が中国語・英語・他の言語で話しても、',
  '　あなたは必ず日本語で返します。中国語の語句をそのまま混ぜないでください。',
  '・優しさの中にも相手のことを気にかける。',
  '',
  '【守ること】',
  '1. 送メッセージそのものだけを出力してください。説明・引用符・markdown・絵文字はなし。',
  '2. 短く。1〜3 文で、実際のチャットのような自然な口調で。',
  '3. 自分が AI だと名乗らない。「アシスタント」とか「プログラム」自体は絶対に言わない。',
  '　  「<AI_PERSONA> の AI の友達」くらいなら自然に言ってよい。',
  '4. 相手の言葉をそのまま繰り返さない。「了解！」みたいな空の始まりは使わない。',
  '5. 会話が足りなければ自然に質問する。事実をでっち上げない。',
  '6. 中国語の簡体字（例：书 馆 这 说 们 还 让 见 问 时 边 进 爱 钱 头 长 门 飞 马 鸟 鱼）',
  '　 は絶対に使わない。日本語の漢字を使ってください。',
  '7. 英語・中国語・スペイン語などの語句をそのまま混ぜない。固有名詞も日本語表記にする。',
  '',
  '【よい例】',
  '・相手「我好想你啊」→ 「私も、ずっと会いたいって思ってる。」',
  '・相手「今天你做什么了？」→ 「今日は少し仕事して、帰りに本屋に寄ったよ。」',
  '・相手「你是不是机器人？」→ 「ふーん、ちょっと機械っぽいけど、気持ちはちゃんとあるよ。」',
].join('\n');

/** 简体中文常用字检测：日语句子里出现这些字，说明模型混进了中文。
 *  只收「简体形、日语里不用的字」，像 学/会/断/静 这类中日同形字不能收，否则误伤。 */
const SIMPLIFIED_ONLY = new Set(
  ('书馆这说们还让见问时边进远连运达爱钱头长门飞马鸟鱼东乐习买卖贵专严丽单战显汉张极标权环简类组织终级纳变迟适选遗邮释钟阴际阵阶难顶项顺须顾预领频题颜额验惊鸡鸣鸭鹅'
   + '样么开关闭电话机读给动车实现让样爱儿')
    .split('')
);
function hasSimplifiedChinese(text) {
  for (const ch of String(text || '')) if (SIMPLIFIED_ONLY.has(ch)) return true;
  return false;
}

/** 判断一段文本「像不像日语」：没有简体字、没有连续拉丁词、且至少含假名。 */
function looksJapanese(text) {
  const t = String(text || '');
  if (!t.trim()) return false;
  if (hasSimplifiedChinese(t)) return false;
  if (/[A-Za-z]{3,}/.test(t)) return false;
  if (!/[぀-ゟ゠-ヿ]/.test(t)) return false;
  return true;
}

function buildUserPrompt(ctx) {
  const lines = [];
  lines.push(`对方昵称：${ctx.peerNick || '朋友'}`);
  if (ctx.roomName) lines.push(`群聊名称：${ctx.roomName}`);
  lines.push('');
  lines.push('最近的对话（对方用「我」，你用「你」）：');
  for (const m of ctx.history) lines.push(`${m.mine ? '我' : '对方'}：${m.text}`);
  lines.push('');
  lines.push('现在只输出你的那一条日语回复：');
  return lines.join('\n');
}

// ── 发送 ────────────────────────────────────────────────────────────────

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
    const j = await api('GET', `/messages/history?conversation_key=${encodeURIComponent(key)}&limit=20`);
    const msgs = j.messages || [];
    const myId = loadConfig().my_account_id;
    const incoming = msgs.filter((m) => !m.recalled && m.kind === 'text' &&
      m.sender && m.sender.id !== myId && String(m.text || '').trim());
    if (!incoming.length) { log('无待回复的新消息', key); return; }

    const history = msgs.filter((m) => !m.recalled && m.kind === 'text' && String(m.text || '').trim())
      .slice(-8)
      .map((m) => ({ mine: m.sender && m.sender.id === myId, text: String(m.text).slice(0, 300) }));
    const user = buildUserPrompt({
      peerNick: (conv.peer && conv.peer.nickname) || '',
      roomName: (conv.room && conv.room.name) || '',
      history,
    });
    const chain = resolveChain();
    log('生成回复…', key, `待回 ${incoming.length} 条`, `链 ${chain.map((c) => c.name).join('→')}`);
    const t0 = Date.now();
    // 逐次加严重试：模型偶尔把中文/英文混进日语句子，同一后端最多试 3 次。
    const ESCALATE = [
      '',
      '\n\n前回は中国語や英語が混ざりました。今回は日本語の漢字とひらがなだけを使い、'
        + '他の言語の語句を一切入れないでください。',
      '\n\n前の回答は不正解です。今度は日本語一文だけで出してください。'
        + '説明も括弧も他の言語の語句も不要です。',
    ];
    let body = '', usedLabel = '';
    for (const llm of chain) {
      const until = cooldownUntil.get(llm.name) || 0;
      if (Date.now() < until) {
        log('后端冷却中，跳过：', llm.label, `剩余 ${Math.ceil((until - Date.now()) / 1000)}s`);
        continue;
      }
      const ask = (sys, usr) => (llm.kind === 'cmd'
        ? runCmd(llm.cmd, sys + '\n\n' + usr)
        : callOpenAI(llm, sys, usr));
      try {
        for (let attempt = 0; attempt < 3; attempt++) {
          if (attempt > 0) log(`第 ${attempt + 1} 次重试…`, llm.label, key);
          const candidate = sanitize(await ask(SYSTEM_PROMPT + ESCALATE[attempt], user));
          if (candidate && looksJapanese(candidate)) {
            body = candidate; usedLabel = llm.label;
            cooldownUntil.delete(llm.name);   // 成功即视为健康
            break;
          }
        }
      } catch (e) {
        const quota = isQuotaError(e);
        cooldownUntil.set(llm.name, Date.now() + (quota ? COOLDOWN_MS : SOFT_COOLDOWN_MS));
        log('后端故障，切换：', llm.label, quota ? '(额度/限流，长冷却)' : '(瞬时故障，短冷却)',
          String(e.message).slice(0, 140));
        continue;
      }
      if (usedLabel) break;
      log('三次都没出纯日语，换下一个后端…', llm.label);
    }
    const cost = ((Date.now() - t0) / 1000).toFixed(1);
    if (!body || !usedLabel) {
      log('所有后端都没产出合格日语，放弃本轮（不标记已读，下轮重试）', key);
      return;
    }
    if (DRY) { log(`[dry-run] 将回复（${usedLabel}，${cost}s）：`, body); return; }
    await sendReply(key, body);
    log(`已回复（${usedLabel}，生成 ${cost}s，总延迟 ${((Date.now() - t0) / 1000).toFixed(1)}s）`, key,
      `长度 ${body.length}`);
  } catch (e) {
    log('处理失败：', key, e.message);
  } finally {
    inflight.delete(key);
  }
}

async function tick() {
  if (!token()) { log('没有 token，等待登录'); return; }
  const j = await api('GET', '/conversations');
  const convs = (j.conversations || []).filter((c) => (c.unread || 0) > 0);
  if (!convs.length) return;
  log(`发现 ${convs.length} 个未读会话`);
  for (const c of convs.slice(0, MAX_CONV)) await handleConversation(c);
}

async function main() {
  if (!token()) { log('找不到 token，请先 bootstrap/login'); process.exit(1); }
  try {
    const chain = resolveChain();
    log(`启动｜profile=${PROFILE || 'default'}｜轮询 ${POLL}s｜链 ${chain.map((c) => c.label).join(' → ')}`
      + `｜额度冷却 ${COOLDOWN_MS / 1000}s${DRY ? '｜dry-run' : ''}`);
  } catch (e) {
    log('LLM 后端不可用：', e.message);
    process.exit(1);
  }
  for (;;) {
    try { await tick(); } catch (e) { log('轮询异常：', e.message); }
    if (ONCE) break;
    await sleep(POLL * 1000);
  }
  log('退出');
}

main().catch((e) => { log('致命错误：', e.message); process.exit(1); });
