'use strict';
/**
 * 「危险」IM 机器人大脑桥接口（部署在 <N2_MACHINE>,Gentoo 控制面板内）
 *
 * 背景：机器人大脑在 IM 节点本地触发，但 CodeBuddy CLI 装在第三台机器 <N2_MACHINE>。
 * 本模块由 gentoo-panel/server.js 在 /api/brain 处调用，把 IM 的对话转给本机
 * codebuddy -p，再把答案回给 IM 节点。两端通过已有的 cpolar HTTPS 域名访问。
 *
 * 🔴 安全红线（与 Go 侧 provider_codebuddy_cli.go 一致）：
 *  1. 独立 Bearer token 鉴权（BRAIN_TOKEN），不走面板 cookie 会话 —— 机器人服务
 *     没有面板账号，也不能拿到面板会话。
 *  2. 强制 --tools "" 禁用全部内置工具：IM 消息是不可信输入，绝不能借 CodeBuddy
 *     的 Bash / Edit / WebFetch 等工具驱动这台服务器干活或外联。
 *  3. 对话正文只走 stdin，绝不进 argv（无注入面、无 argv 长度限制）。
 *  4. 不记录任何对话正文到日志；错误只回脱敏分类。
 *  5. 限制并发 / body 大小 / 超时，防止一条消息打爆机器（codebuddy 单进程 ~700MB）。
 *
 * 输出解析兼容两代：
 *  - 新版 2.185：`[...]` 数组，取 type=result 元素的 .result；
 *  - 旧版单对象：{"result":"..."}。
 *  其余 thinking / 工具事件 / 用户回显一律不读。
 */
const { spawn } = require('child_process');
const crypto = require('crypto');

const TOKEN = process.env.BRAIN_TOKEN || '';
const CB_BIN = process.env.BRAIN_CB_BIN || '/root/.local/bin/codebuddy';
const CB_CWD = process.env.BRAIN_CB_CWD || '/root/cbwork';
const MAX_BODY = 128 * 1024;          // 对话历史上限（字节）
const MAX_SYSTEM = 16000;             // 人设上限（字符）
const MAX_PROMPT = 96000;             // prompt 上限（字符）
const MAX_CONCURRENT = 2;             // 同时跑的 codebuddy 进程数
const DEFAULT_TIMEOUT_MS = 90000;
const MAX_TIMEOUT_MS = 150000;
const PATH_ENV = '/root/.local/bin:/usr/local/bin:/usr/bin:/bin';

let inFlight = 0;

function json(res, code, obj) {
  res.writeHead(code, { 'Content-Type': 'application/json; charset=utf-8' });
  res.end(JSON.stringify(obj));
}

function safeEqual(a, b) {
  const ba = Buffer.from(String(a));
  const bb = Buffer.from(String(b));
  if (ba.length !== bb.length) return false;
  return crypto.timingSafeEqual(ba, bb);
}

function readBody(req, cb) {
  let data = '';
  let over = false;
  req.on('data', c => {
    if (over) return;
    data += c;
    if (Buffer.byteLength(data) > MAX_BODY) {
      over = true;
      cb(null);
      try { req.destroy(); } catch (_) {}
    }
  });
  req.on('end', () => {
    if (over) return;
    try { cb(JSON.parse(data || '{}')); } catch (_) { cb(null); }
  });
}

// 解析 codebuddy -p 输出：只取答案正文（白名单），兼容数组 / 单对象两代格式。
function parseCodeBuddyOutput(raw) {
  let d;
  try { d = JSON.parse(raw); } catch (_) {
    return { error: 'UPSTREAM_BAD_JSON' };
  }
  if (Array.isArray(d)) {
    // 新版：倒序找最后一个 type=result 事件（成功或失败）。
    for (let i = d.length - 1; i >= 0; i--) {
      const ev = d[i];
      if (!ev || ev.type !== 'result') continue;
      if (ev.subtype && ev.subtype !== 'success') {
        return { error: 'UPSTREAM_ERROR' };
      }
      return { result: String(ev.result == null ? '' : ev.result) };
    }
    // 兜底：最后一条 assistant 消息的文本（避免未来版本改了 result 事件名）。
    for (let i = d.length - 1; i >= 0; i--) {
      const ev = d[i];
      if (!ev || ev.type !== 'message' || ev.role !== 'assistant') continue;
      const c = ev.content;
      let text = '';
      if (typeof c === 'string') text = c;
      else if (Array.isArray(c)) {
        for (const part of c) {
          if (part && typeof part === 'object' && typeof part.text === 'string') text += part.text;
        }
      }
      if (text) return { result: text };
    }
    return { error: 'UPSTREAM_NO_RESULT' };
  }
  if (d && typeof d === 'object') {
    if (d.is_error) return { error: 'UPSTREAM_ERROR' };
    if (typeof d.result === 'string') return { result: d.result };
    return { error: 'UPSTREAM_NO_RESULT' };
  }
  return { error: 'UPSTREAM_BAD_JSON' };
}

// 把上游错误归成几个粗类，绝不把 stderr 原文（可能含内网路径）回给公网调用方。
function classifySpawnError(err, killed, stderr) {
  if (killed || (err && (err.code === 'ETIMEDOUT' || err.signal === 'SIGKILL'))) return 'timeout';
  const lower = String(stderr || (err && err.message) || '').toLowerCase();
  if (/not logged in|please log in|unauthorized|authentication|401|403/.test(lower)) return 'auth';
  if (/rate limit|too many requests|429/.test(lower)) return 'rate_limit';
  if (/quota|insufficient balance|402/.test(lower)) return 'quota';
  if (err && err.code === 'ENOENT') return 'network';
  return 'unknown';
}

/**
 * 桥接处理器。由 server.js 传入 (req,res)，返回 true 表示已接管。
 */
function handleBrain(req, res) {
  if (!TOKEN) return json(res, 503, { ok: false, error: 'NOT_CONFIGURED' });

  const auth = req.headers.authorization || '';
  if (!auth.startsWith('Bearer ') || !safeEqual(auth.slice(7).trim(), TOKEN)) {
    return json(res, 401, { ok: false, error: 'UNAUTHORIZED' });
  }

  return readBody(req, body => {
    if (!body) return json(res, 400, { ok: false, error: 'BAD_JSON' });
    const system = String(body.system || '').slice(0, MAX_SYSTEM);
    const prompt = String(body.prompt || '').slice(0, MAX_PROMPT);
    const model = String(body.model || '').replace(/[^A-Za-z0-9._\-]/g, '').slice(0, 128);
    if (!prompt.trim()) return json(res, 400, { ok: false, error: 'EMPTY_PROMPT' });

    let timeoutMs = parseInt(body.timeout_ms, 10);
    if (!Number.isFinite(timeoutMs) || timeoutMs <= 0) timeoutMs = DEFAULT_TIMEOUT_MS;
    timeoutMs = Math.max(1000, Math.min(timeoutMs, MAX_TIMEOUT_MS));

    if (inFlight >= MAX_CONCURRENT) {
      return json(res, 429, { ok: false, error: 'BUSY' });
    }

    // 🔴 参数组装：工具永远禁用，且不接受客户端任何覆盖（不读 body 里的 tools 字段）。
    const args = [
      '-p',
      '--output-format', 'json',
      '--tools', '',                  // 禁用全部内置工具
      '--no-session-persistence',     // 不留 transcript
    ];
    if (system) args.push('--system-prompt', system);
    if (model) args.push('--model', model);

    inFlight++;
    let stdout = '', stderr = '', settled = false, killed = false;
    let child;
    const finish = (payload) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      inFlight--;
      json(res, 200, payload);
    };

    try {
      child = spawn(CB_BIN, args, {
        cwd: CB_CWD,
        env: Object.assign({}, process.env, { PATH: PATH_ENV }),
        stdio: ['pipe', 'pipe', 'pipe'],
      });
    } catch (e) {
      inFlight--;
      return json(res, 502, { ok: false, error: 'SPAWN_FAILED', kind: 'network' });
    }

    const timer = setTimeout(() => {
      killed = true;
      try { child.kill('SIGKILL'); } catch (_) {}
    }, timeoutMs);

    child.stdout.on('data', d => { stdout += d.toString(); });
    child.stderr.on('data', d => {
      if (stderr.length < 4096) stderr += d.toString();
    });
    child.on('error', err => {
      finish({ ok: false, error: classifySpawnError(err, killed, stderr), kind: 'network' });
    });
    child.on('close', code => {
      if (settled) return;
      if (killed || code !== 0) {
        return finish({ ok: false, error: classifySpawnError(null, killed, stderr), kind: 'upstream' });
      }
      const parsed = parseCodeBuddyOutput(stdout);
      if (parsed.error) return finish({ ok: false, error: parsed.error });
      finish({ ok: true, result: parsed.result });
    });

    // 对话正文只走 stdin —— 不经 shell、不进 argv，无注入面。
    try {
      child.stdin.write(prompt);
      child.stdin.end();
    } catch (_) {
      try { child.kill('SIGKILL'); } catch (__) {}
    }
  });
}

module.exports = handleBrain;
module.exports.parseCodeBuddyOutput = parseCodeBuddyOutput; // 供 selftest 用
