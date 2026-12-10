#!/usr/bin/env node
/**
 * content.mjs —— 「危险」图文知识入库 Skill 的零依赖辅助 CLI
 *
 * 设计约束（对齐 dangerous-im/scripts/dangerous.mjs）：
 *  - 零第三方依赖：只用 node:fs / path / os / crypto 与全局 fetch（Node 22+）。
 *  - 凭据安全：token 只从环境变量 DANGEROUS_AI_TOKEN 或 token 文件读取，
 *    绝不打印 token / 密码，绝不写 Cookie，绝不把凭据放进命令行参数或日志。
 *  - 可移植：所有路径来自 config.json（data_dir）与环境变量覆盖，不写死任何用户目录 / 域名 / bot_id。
 *  - 输出 JSON，便于 agent 解析；失败输出 {ok:false,error:{...}} 并 exit 1。
 *
 * 分工（重要）：本脚本只做「辅助工具」——doctor/init/dedup/filter(L1+L2)/manifest/stats/入库封装。
 *  真实抓取靠 agent 用 browser MCP（人在环）；L3 语义判定 / 结构化 / 图注靠 agent 自身这个 LLM。
 *  脚本不会自动抓网页，也不会替你做 L3 判定（filter 只标注 needs_l3=true）。
 *
 * 子命令：doctor | init | dedup | filter | manifest | stats | upload-image | ingest-text | help
 * 每个子命令都支持 --help（如 `node content.mjs filter --help`）。
 */

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';

const HOME = os.homedir();
const SCRIPT = path.basename(process.argv[1] || 'content.mjs');
const EXAMPLE_NAME = 'config.example.json';

// ── 路径解析（全部可移植，不写死用户目录）────────────────────────────────

/** 展开 ~ 与 ~user 之外的前导 ~/ 。 */
function expandHome(p) {
  if (typeof p !== 'string' || p.length === 0) return p;
  if (p === '~') return HOME;
  if (p.startsWith('~/') || p.startsWith('~\\')) return path.join(HOME, p.slice(2));
  return p;
}

/** 默认数据目录：先环境变量，再 ~/.config/dangerous-content。 */
function defaultDataDir() {
  return expandHome(process.env.DANGEROUS_CONTENT_DATA_DIR || path.join(HOME, '.config', 'dangerous-content'));
}

/** config.json 路径：环境变量 DANGEROUS_CONTENT_CONFIG > data_dir/config.json。 */
function resolveConfigPath() {
  if (process.env.DANGEROUS_CONTENT_CONFIG) return expandHome(process.env.DANGEROUS_CONTENT_CONFIG);
  return path.join(defaultDataDir(), 'config.json');
}

/** 数据目录：环境变量 > config.data_dir > 默认目录。 */
function resolveDataDir() {
  if (process.env.DANGEROUS_CONTENT_DATA_DIR) return expandHome(process.env.DANGEROUS_CONTENT_DATA_DIR);
  const cfg = readJSON(resolveConfigPath(), null);
  if (cfg && typeof cfg.data_dir === 'string' && cfg.data_dir) return expandHome(cfg.data_dir);
  return defaultDataDir();
}

/** token 文件路径：环境变量 DANGEROUS_AI_TOKEN_FILE > config.token_file > 默认路径。 */
function resolveTokenFilePath() {
  if (process.env.DANGEROUS_AI_TOKEN_FILE) return expandHome(process.env.DANGEROUS_AI_TOKEN_FILE);
  const cfg = readJSON(resolveConfigPath(), null);
  if (cfg && typeof cfg.token_file === 'string' && cfg.token_file) return expandHome(cfg.token_file);
  return path.join(HOME, '.config', 'dangerous-ai', 'token');
}

/** 读 token：环境变量 DANGEROUS_AI_TOKEN 优先，其次 token 文件。只返回给调用方用于 Authorization，绝不打印。 */
function readToken() {
  const envToken = process.env.DANGEROUS_AI_TOKEN;
  if (envToken && envToken.trim()) return envToken.trim();
  try {
    return fs.readFileSync(resolveTokenFilePath(), 'utf8').trim();
  } catch {
    return '';
  }
}

// ── 基础工具 ────────────────────────────────────────────────────────────

function readJSON(file, fallback) {
  try {
    return JSON.parse(fs.readFileSync(file, 'utf8'));
  } catch {
    return fallback;
  }
}

function writeJSON(file, obj) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  fs.writeFileSync(file, JSON.stringify(obj, null, 2) + '\n', { mode: 0o600 });
  try { fs.chmodSync(file, 0o600); } catch { /* 如已有正确权限则忽略 */ }
}

/**
 * 逐行读 JSONL，跳过空行与坏行；坏行计入返回值的 bad 列表。
 * opts.softMissing=true 时，文件不存在返回空集（用于 stats / manifest 基线等「没有就算 0」的场景）。
 */
function readJSONL(file, opts = {}) {
  const rows = [];
  const bad = [];
  if (!file || file === '-') {
    return { rows, bad };
  }
  let text;
  try {
    text = fs.readFileSync(file, 'utf8');
  } catch (e) {
    if (opts.softMissing && e.code === 'ENOENT') return { rows, bad };
    die('无法读取文件：' + file + '（' + e.message + '）');
  }
  const lines = String(text).split(/\r?\n/);
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].trim();
    if (!line) continue;
    try {
      rows.push(JSON.parse(line));
    } catch (e) {
      bad.push({ line: i + 1, error: e.message });
    }
  }
  return { rows, bad };
}

/** 追加一行 JSON 到 JSONL（append+fsync 语义：追加即写盘）。 */
function appendJSONL(file, obj) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  fs.appendFileSync(file, JSON.stringify(obj) + '\n', { mode: 0o600 });
}

function out(v) {
  process.stdout.write(JSON.stringify(v, null, 2) + '\n');
}

function die(message, extra = {}) {
  out({ ok: false, error: { message, ...extra } });
  process.exit(1);
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/** 解析 --key value / --flag / 位置参数。value 以 -- 开头时视为布尔真。 */
function parseArgs(list) {
  const flags = {};
  const pos = [];
  for (let i = 0; i < list.length; i++) {
    const a = list[i];
    if (a.startsWith('--')) {
      const key = a.slice(2);
      const value = (i + 1 < list.length && !list[i + 1].startsWith('--')) ? list[++i] : true;
      flags[key] = value;
    } else {
      pos.push(a);
    }
  }
  return { flags, pos };
}

/** 递归统计目录占用字节数。 */
function dirSizeBytes(dir) {
  let total = 0;
  if (!fs.existsSync(dir)) return 0;
  const walk = (d) => {
    let entries = [];
    try { entries = fs.readdirSync(d, { withFileTypes: true }); } catch { return; }
    for (const e of entries) {
      const full = path.join(d, e.name);
      try {
        if (e.isDirectory()) walk(full);
        else if (e.isFile()) total += fs.statSync(full).size;
      } catch { /* 跳过不可读项 */ }
    }
  };
  walk(dir);
  return total;
}

function humanBytes(n) {
  if (!Number.isFinite(n) || n < 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(i === 0 ? 0 : 1) + ' ' + units[i];
}

// ── 广告过滤：归一化 + L1 结构规则 + L2 硬词（L3 交给 agent）────────────

/** 归一化：NFKC + 去零宽 + 去标点/符号/空白 + 小写（对齐 sensitive/normalize_map.go 语义）。 */
function normalizeText(text) {
  return String(text || '')
    .normalize('NFKC')
    .replace(/[\u200B-\u200D\uFEFF\u2060]/g, '')
    .toLowerCase()
    .replace(/[\s\p{P}\p{S}]/gu, '');
}

/** 内置广告种子词（代表性子集；config 的 ad_filter.seed_terms_path 可覆盖/扩充）。 */
const SEED_HARD = [
  '加微信领福利', '加微信', '扫码领', '代理加盟', '刷单返现', '转发有奖', '限时秒杀',
  '点击链接领取', '广告链接', '推广链接', '钓鱼短链', '批量私信', '刷单', '返现',
  '领福利', '秒杀返场', '招募代理', '日入过万', '点击领取', '领取红包', '免费领',
];
const SEED_SOFT = ['商机合作', '详情私聊', '私聊', '合作', '详情咨询'];

/** 读外部词库文件（每行一词，# 开头为注释）；返回 {hard, soft}，文件不存在时返回内置种子。 */
function loadSeedTerms(cfg) {
  const result = { hard: [...SEED_HARD], soft: [...SEED_SOFT], source: 'builtin' };
  const p = cfg?.ad_filter?.seed_terms_path;
  if (!p) return result;
  const full = path.isAbsolute(expandHome(p)) ? expandHome(p) : path.join(path.dirname(resolveConfigPath()), p);
  let text;
  try {
    text = fs.readFileSync(full, 'utf8');
  } catch {
    return result;
  }
  const hard = [];
  const soft = [];
  let section = 'hard';
  for (const raw of String(text).split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    if (/^\[soft\]/i.test(line)) { section = 'soft'; continue; }
    if (/^\[hard\]/i.test(line)) { section = 'hard'; continue; }
    (section === 'soft' ? soft : hard).push(normalizeText(line));
  }
  if (hard.length || soft.length) {
    result.hard = hard.length ? hard : result.hard;
    result.soft = soft.length ? soft : result.soft;
    result.source = full;
  }
  return result;
}

/** L1 结构性硬规则。输入 payload，返回 {decision, reason_code, evidence, trimmed_text?}。 */
function l1Check(payload, cfg) {
  const text = String(payload.content || payload.text || '');
  const isRetweet = payload.is_retweet === true;
  const rt = payload.retweeted_status || null;
  const images = Array.isArray(payload.images) ? payload.images : [];
  const now = Date.now();

  // L1-1 / L1-2：转发识别
  if (isRetweet) {
    const ownComment = extractOwnComment(text);
    const retweetBody = rt ? String(rt.content || rt.text || '') : '';
    // 转发链：正文与转发体合计出现 ≥2 个转发标记
    const markers = (text.match(/(转发\/\/|RT\s@|转发微博)/g) || []).length
      + (retweetBody.match(/(转发\/\/|RT\s@|转发微博)/g) || []).length;
    if (markers >= 2) {
      return { decision: 'drop', reason_code: 'L1_REPOST_CHAIN', evidence: '转发标记数=' + markers };
    }
    if (!ownComment) {
      return { decision: 'drop', reason_code: 'L1_PURE_REPOST', evidence: '纯转发无本人原创评论' };
    }
    // 带评论转发：保留本人原创，丢弃被转发正文与配图（记录，不丢弃）
    return {
      decision: 'trimmed',
      reason_code: 'L1_REPOST_TRIMMED',
      evidence: '保留本人原创评论，丢弃被转发正文与配图',
      trimmed_text: ownComment,
    };
  }

  // L1-5：同名污染（名相似但 uid 不匹配）
  const nameMap = cfg?.scrape?.target_account_names || {};
  for (const [name, uid] of Object.entries(nameMap)) {
    if (name && String(payload.author || '') === name && String(payload.author_uid || '') !== String(uid)) {
      return { decision: 'drop', reason_code: 'L1_AUTHOR_MISMATCH', evidence: '作者名=' + name + ' 但 uid 不匹配白名单 uid=' + uid };
    }
  }

  // L1-6：发布时间异常
  const pub = payload.publish_time ? Date.parse(payload.publish_time) : NaN;
  const lower = cfg?.scrape?.time_lower_bound ? Date.parse(cfg.scrape.time_lower_bound) : NaN;
  let timeAnomaly = false;
  let timeReason = '';
  if (!payload.publish_time || Number.isNaN(pub)) {
    timeAnomaly = true;
    timeReason = '发布时间缺失或格式非法';
  } else if (pub > now + 5 * 60 * 1000) {
    timeAnomaly = true;
    timeReason = '发布时间晚于抓取时刻 5 分钟以上';
  } else if (!Number.isNaN(lower) && pub < lower) {
    timeAnomaly = true;
    timeReason = '发布时间早于配置下界';
  }
  if (timeAnomaly && !payload.publish_time && images.length === 0) {
    return { decision: 'drop', reason_code: 'L1_TIME_ANOMALY', evidence: timeReason + ' 且无配图' };
  }
  // 时间异常但非「缺失且无图」→ 标疑转 L3，后面统一处理

  // L1-9：纯导流短链（短链 + ≤4 引导词，无实质内容）
  if (isBareLink(text)) {
    return { decision: 'drop', reason_code: 'L1_BARE_LINK', evidence: '正文仅为短链+引导词：' + text.slice(0, 80) };
  }

  // L1-7：空内容（裁剪后 chars==0 且 images==0；或仅话题/表情）
  const trimmed = String(payload._l1_trimmed_text || text);
  const meaningful = stripHashtagsAndEmoji(trimmed);
  if (meaningful.length === 0 && images.length === 0) {
    return { decision: 'drop', reason_code: 'L1_EMPTY', evidence: '裁剪后无有效正文且无配图' };
  }

  // L1-4：来源可信度（低可信标疑）
  const sourceType = String(payload.source_type || '');
  const trustedTypes = ['weibo_official', 'news_authorized'];
  const isTrustedAuthor = Array.isArray(cfg?.scrape?.official_uids)
    && cfg.scrape.official_uids.map(String).includes(String(payload.author_uid || ''));
  const isWhitelisted = Array.isArray(cfg?.scrape?.whitelist_uids)
    && cfg.scrape.whitelist_uids.map(String).includes(String(payload.author_uid || ''));
  const lowTrust = !isTrustedAuthor && !isWhitelisted && !trustedTypes.includes(sourceType);

  // L1-8：超长截断（记录，继续 L2/L3）
  const maxChars = Number(cfg?.scrape?.max_body_chars || 4000);
  const truncated = trimmed.length > maxChars;

  if (timeAnomaly || lowTrust || truncated) {
    const codes = [];
    if (timeAnomaly) codes.push('L1_TIME_ANOMALY');
    if (lowTrust) codes.push('L1_LOW_TRUST');
    if (truncated) codes.push('L1_TRUNCATED');
    return {
      decision: 'suspect_or_truncated',
      reason_code: codes.join('+'),
      evidence: [timeReason, lowTrust ? '低可信来源' : '', truncated ? '正文超长已标记' : ''].filter(Boolean).join('；'),
      low_trust: lowTrust,
      time_anomaly: timeAnomaly,
      truncated: truncated,
    };
  }

  return { decision: 'pass_to_l2', reason_code: 'L1_PASS', evidence: '' };
}

/** 从转发文本中抽取本人原创评论：去掉「转发微博」前缀与「//@…:」引用段。 */
function extractOwnComment(text) {
  let s = String(text || '').trim();
  s = s.replace(/^转发\s*微博[：:\s]*/i, '');
  // 形如「本人评论//@某人:被转发内容」→ 只取 //@ 之前
  const cut = s.indexOf('//@');
  if (cut >= 0) s = s.slice(0, cut);
  s = s.replace(/^RT\s@\S+[：:\s]*/i, '');
  return s.trim();
}

/** 去掉话题标签与纯表情后是否还有有效字符。 */
function stripHashtagsAndEmoji(s) {
  return String(s || '')
    .replace(/#[^#]+#/g, '')
    .replace(/\[[^\]]{1,8}\]/g, '')
    .replace(/[\p{Extended_Pictographic}\uFE0F\u200D]/gu, '')
    .replace(/[\s\p{P}\p{S}]/gu, '')
    .trim();
}

/** 纯导流短链判定：正文去掉短链/外链与少量引导词后几乎无内容。 */
function isBareLink(text) {
  const s = String(text || '').trim();
  if (!s) return false;
  const linkRe = /https?:\/\/\S+|t\.cn\/\S+|\S+\.cn\/\S+/g;
  const withoutLinks = s.replace(linkRe, '').trim();
  const guideWords = ['戳', '点', '看', '速看', '领', '领取', '快看', '详情', '点击查看', '猛戳', '速领'];
  let rest = withoutLinks;
  for (const w of guideWords) rest = rest.split(w).join('');
  rest = rest.replace(/[\s\p{P}\p{S}]/gu, '').trim();
  return rest.length === 0;
}

/** L2 硬词快筛。输入归一化文本与 cfg，返回 {decision, reason_code, evidence, hard_word_hit, contact_pattern}。 */
function l2Check(normText, rawText, cfg, seeds) {
  // L2-1：高置信硬词
  for (const term of seeds.hard) {
    if (term && normText.includes(term)) {
      return {
        decision: 'drop',
        reason_code: 'L2_HARD_HIT:' + term,
        evidence: '命中硬词「' + term + '」；归一化片段=' + normText.slice(0, 120),
        hard_word_hit: term,
      };
    }
  }
  // L2-2：弱词命中（标疑转 L3）
  const softHits = seeds.soft.filter((t) => t && normText.includes(t));
  // L2-3：链接密度
  const linkCount = (String(rawText).match(/https?:\/\/\S+|t\.cn\/\S+/g) || []).length;
  const linkThreshold = Number(cfg?.ad_filter?.link_density_threshold || 2);
  const linkDense = linkCount >= linkThreshold;
  if (linkDense) {
    return {
      decision: 'drop',
      reason_code: 'L2_LINK_DENSE',
      evidence: '链接数=' + linkCount + '（阈值 ' + linkThreshold + '）',
      hard_word_hit: '',
      contact_pattern: false,
    };
  }
  // L2-4：联系方式模式（正则来自配置，数据在配置不写死进程序）
  const patterns = Array.isArray(cfg?.ad_filter?.contact_patterns) ? cfg.ad_filter.contact_patterns : [];
  let contactHit = '';
  for (const p of patterns) {
    try {
      if (new RegExp(p).test(String(rawText))) { contactHit = p; break; }
    } catch { /* 非法正则跳过，不因此误伤 */ }
  }
  if (softHits.length || contactHit) {
    return {
      decision: 'suspect_to_l3',
      reason_code: softHits.length ? 'L2_SOFT_HIT' : 'L2_CONTACT',
      evidence: [softHits.length ? '弱词命中=[' + softHits.join(',') + ']' : '', contactHit ? '联系方式模式=' + contactHit : ''].filter(Boolean).join('；'),
      hard_word_hit: softHits[0] || '',
      contact_pattern: Boolean(contactHit),
    };
  }
  return {
    decision: 'pass_to_l3',
    reason_code: 'L2_PASS',
    evidence: '',
    hard_word_hit: '',
    contact_pattern: false,
  };
}

/** 对单条 payload 跑 L1+L2，返回带 _filter 标注的结果。 */
function annotateFilter(payload, cfg, seeds) {
  const l1 = l1Check(payload, cfg);
  const filter = {
    external_id: String(payload.external_id || payload.id || ''),
    layer: 'L1',
    decision: 'pending_L3',
    reason_code: '',
    evidence: '',
    needs_l3: false,
    low_trust: false,
    hard_word_hit: '',
    contact_pattern: false,
  };

  // L1 终止性判定
  if (l1.decision === 'drop') {
    filter.decision = 'drop';
    filter.reason_code = l1.reason_code;
    filter.evidence = l1.evidence;
    return { ...payload, _filter: filter };
  }
  let textForL2 = String(payload.content || payload.text || '');
  if (l1.decision === 'trimmed') {
    textForL2 = l1.trimmed_text;
    filter.reason_code = l1.reason_code;
    filter.evidence = l1.evidence;
    // 保留裁剪后的文本，避免被转发广告正文与配图继续流入 L2/L3/入库
    payload = { ...payload, content: textForL2, images: [], retweeted_status: null };
  } else if (l1.decision === 'suspect_or_truncated') {
    filter.low_trust = Boolean(l1.low_trust);
    filter.reason_code = l1.reason_code;
    filter.evidence = l1.evidence;
  }

  // L2 快筛
  const norm = normalizeText(textForL2);
  const l2 = l2Check(norm, textForL2, cfg, seeds);
  filter.layer = 'L2';
  filter.hard_word_hit = l2.hard_word_hit || '';
  filter.contact_pattern = Boolean(l2.contact_pattern);
  if (l2.decision === 'drop') {
    filter.decision = 'drop';
    filter.reason_code = l2.reason_code;
    filter.evidence = l2.evidence;
    return { ...payload, _filter: filter };
  }
  if (l2.decision === 'suspect_to_l3' || filter.low_trust) {
    filter.decision = 'suspect';
    if (l2.reason_code !== 'L2_PASS') filter.reason_code = filter.reason_code + '+' + l2.reason_code;
    filter.evidence = [filter.evidence, l2.evidence].filter(Boolean).join('；');
  }
  // 需要 agent 做 L3（suspect 与 pass 都要 L3；suspect 提高警戒）
  filter.decision = filter.decision === 'suspect' ? 'suspect' : 'pending_L3';
  filter.needs_l3 = true;
  filter.reason_code = filter.reason_code || l2.reason_code;
  filter.evidence = filter.evidence || l2.evidence;
  return { ...payload, _filter: filter };
}

// ── 服务端 API 调用（Bearer token 只进 header，绝不打印）─────────────────

/** 调服务端 API；opts.raw=true 时不加 /api/v1 前缀。4xx 不重试，5xx 退避重试。 */
async function api(method, p, body, opts = {}) {
  const cfg = readJSON(resolveConfigPath(), null);
  if (!cfg || !cfg.base_url) die('未配置 base_url，请先运行 init 或检查 config.json');
  const base = String(cfg.base_url).replace(/\/+$/, '');
  const url = base + (opts.raw ? '' : '/api/v1') + p;
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const t = readToken();
  if (t) headers.Authorization = 'Bearer ' + t;

  const attempts = opts.retries === undefined ? 3 : opts.retries;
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
      lastErr = Object.assign(new Error('网络请求失败：' + e.message), { code: 'network_error' });
      if (attempt < attempts) { await sleep(500 * (attempt + 1)); continue; }
      break;
    }
    const text = await res.text();
    let data;
    try { data = text ? JSON.parse(text) : {}; } catch { data = { raw: text.slice(0, 500) }; }
    if (!res.ok) {
      const err = Object.assign(new Error(data?.error?.message || ('HTTP ' + res.status)), {
        status: res.status,
        code: data?.error?.code,
        data,
      });
      if (res.status >= 500 && attempt < attempts) { lastErr = err; await sleep(500 * (attempt + 1)); continue; }
      throw err;
    }
    return data;
  }
  throw lastErr || new Error('请求失败');
}

// ── 子命令实现 ──────────────────────────────────────────────────────────

const HELPS = {
  doctor: 'doctor [--ping]  — 自检：config / Node 版本 / token / data_dir 可写 / base_url 可达（--ping 可选）。逐项输出 ✓/✗，不打印 token。',
  init: 'init [--config <path>] [--force]  — 从 config.example.json 生成 config.json；默认写到 data_dir/config.json。--force 覆盖已有文件。',
  dedup: 'dedup --in <jsonl> [--out <jsonl>] [--stats <json>]  — 按 external_id/content_hash/图片 sha256 三重去重，输出去重 JSONL + 统计。--in 省略读 stdin；--out 省略写 stdout。',
  filter: 'filter --in <jsonl> [--out <jsonl>]  — 对 SourcePayload 做 L1 结构 + L2 硬词快筛，输出带 _filter 标注（needs_l3=true 交给 agent 做 L3）。--in 省略读 stdin；--out 省略写 stdout。',
  manifest: 'manifest --in <jsonl> [--out <manifest.jsonl>] [--images-dir <dir>]  — 把判定通过（ad_filter.decision=keep）的场景记忆单元写入本地 manifest.jsonl，图片内容寻址落盘，幂等。',
  stats: 'stats [--data-dir <dir>]  — 统计本地图文库条数、图片数、占用空间、pending 待补抓数。',
  'upload-image': 'upload-image --file <path> [--blob-id <id>] [--dry-run]  — 上传图片到服务端（需服务端 §6 permanent 改造就绪）。--dry-run 只校验不上传。',
  'ingest-text': 'ingest-text --input <jsonl|json> [--dry-run]  — 把场景描述写入服务端 learning API（source=scrape，带 external_id）。--dry-run 只校验不 POST。',
  help: 'help [命令]  — 查看全部命令或某个命令的用法。',
};

function cmdHelp(flags, pos) {
  const only = pos[0];
  if (only && HELPS[only]) {
    out({ ok: true, skill: 'dangerous-content', usage: 'node ' + SCRIPT + ' ' + HELPS[only] });
    return;
  }
  out({
    ok: true,
    skill: 'dangerous-content',
    note: '辅助脚本：真实抓取靠 browser MCP（人在环），L3 判定/结构化靠 agent 自身。',
    usage: 'node ' + SCRIPT + ' <命令> [参数]（每个命令都支持 --help）',
    commands: HELPS,
  });
}

/** doctor：逐项自检，输出 ✓/✗；token 只判断存在性，不打印内容。 */
async function cmdDoctor(flags) {
  const checks = [];
  const add = (name, ok, detail) => checks.push({ name, ok: Boolean(ok), detail: String(detail || '') });

  // Node 版本
  const major = Number(process.versions.node.split('.')[0]);
  add('node>=22', major >= 22, process.version);

  // 配置文件存在性
  const cfgPath = resolveConfigPath();
  const cfg = readJSON(cfgPath, null);
  add('config.json', Boolean(cfg), cfg ? cfgPath : '缺失：' + cfgPath + '（先运行 init）');

  // base_url 配置合法性
  const baseUrl = cfg && typeof cfg.base_url === 'string' ? cfg.base_url : '';
  const baseOk = /^https?:\/\//i.test(baseUrl) && !baseUrl.includes('your-dangerous-server');
  add('base_url', baseOk, baseOk ? baseUrl : '未配置或仍是示例占位值：' + (baseUrl || '(空)'));

  // token 存在性（不打印内容）
  const envToken = Boolean(process.env.DANGEROUS_AI_TOKEN && process.env.DANGEROUS_AI_TOKEN.trim());
  let tokenFileOk = false;
  let tokenDetail = '';
  if (envToken) {
    tokenFileOk = true;
    tokenDetail = '来自环境变量 DANGEROUS_AI_TOKEN（值不打印）';
  } else {
    const tf = resolveTokenFilePath();
    try {
      const stat = fs.statSync(tf);
      tokenFileOk = stat.size > 0;
      tokenDetail = tokenFileOk ? '文件存在且非空（值不打印）：' + tf : '文件为空：' + tf;
    } catch {
      tokenDetail = '文件不存在：' + tf;
    }
  }
  add('token', tokenFileOk, tokenDetail);

  // data_dir 可写
  const dataDir = resolveDataDir();
  let dirOk = false;
  let dirDetail = '';
  try {
    fs.mkdirSync(dataDir, { recursive: true, mode: 0o700 });
    const probe = path.join(dataDir, '.doctor-write-test');
    fs.writeFileSync(probe, 'ok', { mode: 0o600 });
    fs.unlinkSync(probe);
    dirOk = true;
    dirDetail = dataDir;
  } catch (e) {
    dirDetail = '不可写：' + dataDir + '（' + e.message + '）';
  }
  add('data_dir 可写', dirOk, dirDetail);

  // base_url 可达（可选 ping）
  if (flags.ping === true || flags.ping === 'true') {
    let pingOk = false;
    let pingDetail = '未执行';
    if (baseOk) {
      try {
        const t = readToken();
        const headers = { Accept: 'application/json' };
        if (t) headers.Authorization = 'Bearer ' + t;
        const res = await fetch(String(baseUrl).replace(/\/+$/, '') + '/api/healthz', {
          headers,
          signal: AbortSignal.timeout(5000),
        });
        pingOk = res.ok;
        pingDetail = 'HTTP ' + res.status;
      } catch (e) {
        pingDetail = '不可达：' + e.message;
      }
    } else {
      pingDetail = 'base_url 未配置，跳过 ping';
    }
    add('base_url 可达', pingOk, pingDetail);
  }

  const allOk = checks.every((c) => c.ok);
  out({
    ok: allOk,
    skill: 'dangerous-content',
    checks: checks.map((c) => ({ ...c, mark: c.ok ? '✓' : '✗' })),
    next: allOk ? '自检通过：连接 browser MCP + 登录，然后跑工作流 A（首次全量）。' : '请先修复 ✗ 项再开始抓取。',
  });
  if (!allOk) process.exitCode = 1;
}

/** init：从 config.example.json 复制生成 config.json。 */
function cmdInit(flags) {
  const target = flags.config ? expandHome(String(flags.config)) : path.join(resolveDataDir(), 'config.json');
  if (fs.existsSync(target) && flags.force !== true && flags.force !== 'true') {
    die('config.json 已存在：' + target + '（要覆盖请加 --force）');
  }
  // 候选源：脚本所在目录的上级（skill 根）→ 当前工作目录。
  // 用 fileURLToPath 而非 URL.pathname：后者对含中文/空格的目录会返回 URL 编码串，导致找不到模板。
  const scriptDir = path.dirname(fileURLToPath(import.meta.url));
  const candidates = [
    path.join(scriptDir, '..', EXAMPLE_NAME),
    path.join(process.cwd(), EXAMPLE_NAME),
  ];
  let src = '';
  for (const c of candidates) {
    if (fs.existsSync(c)) { src = c; break; }
  }
  if (!src) die('找不到模板 ' + EXAMPLE_NAME + '（应位于 skill 根目录）');
  fs.mkdirSync(path.dirname(target), { recursive: true, mode: 0o700 });
  fs.copyFileSync(src, target);
  try { fs.chmodSync(target, 0o600); } catch { /* 忽略 */ }
  out({
    ok: true,
    message: '已生成 ' + target + '（示例值占位，请改为你自己的 base_url / bot_id / 目标 / token_file 等）。',
    next_steps: [
      '编辑 ' + target + ' 填写真实配置',
      'node ' + SCRIPT + ' doctor --ping   # 自检',
      '连接 browser MCP + 登录后再跑工作流 A',
    ],
  });
}

/** 读取 --in 指定的 JSONL（或 stdin）。 */
async function readInputJSONL(flags, label) {
  const inFile = flags.in ? String(flags.in) : '-';
  if (inFile === '-') {
    const chunks = [];
    for await (const c of process.stdin) chunks.push(c);
    const text = Buffer.concat(chunks).toString('utf8').trim();
    const rows = [];
    const bad = [];
    const lines = text ? text.split(/\r?\n/) : [];
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i].trim();
      if (!line) continue;
      try { rows.push(JSON.parse(line)); } catch (e) { bad.push({ line: i + 1, error: e.message }); }
    }
    return { rows, bad };
  }
  return readJSONL(inFile);
}

/** 写输出：--out 指定则写文件，否则写 stdout（JSONL）。 */
function writeOutputJSONL(flags, rows) {
  const text = rows.map((r) => JSON.stringify(r)).join('\n') + (rows.length ? '\n' : '');
  if (flags.out && flags.out !== '-') {
    fs.mkdirSync(path.dirname(String(flags.out)), { recursive: true, mode: 0o700 });
    fs.writeFileSync(String(flags.out), text, { mode: 0o600 });
    return { written_to: String(flags.out) };
  }
  process.stdout.write(text);
  return { written_to: 'stdout' };
}

/** dedup：external_id / content_hash / 图片 sha256 三重去重。 */
async function cmdDedup(flags) {
  const { rows, bad } = await readInputJSONL(flags, 'dedup');
  const seenExternal = new Set();
  const seenContent = new Set();
  const seenImage = new Set();
  const kept = [];
  const stats = {
    input: rows.length,
    kept: 0,
    dropped_external_id: 0,
    dropped_content_hash: 0,
    dropped_image_sha256: 0,
    bad_lines: bad.length,
  };
  for (const row of rows) {
    const ext = String(row.external_id || row.id || '');
    const contentHash = String(row.content_hash || '');
    const imageShas = (Array.isArray(row.images) ? row.images : [])
      .map((im) => String(im.sha256 || im.stored_sha256 || ''))
      .filter(Boolean);
    if (ext && seenExternal.has(ext)) { stats.dropped_external_id++; continue; }
    if (contentHash && seenContent.has(contentHash)) { stats.dropped_content_hash++; continue; }
    let imageDup = false;
    for (const sha of imageShas) { if (seenImage.has(sha)) { imageDup = true; break; } }
    if (imageDup) { stats.dropped_image_sha256++; continue; }
    if (ext) seenExternal.add(ext);
    if (contentHash) seenContent.add(contentHash);
    for (const sha of imageShas) seenImage.add(sha);
    kept.push(row);
  }
  stats.kept = kept.length;
  const dest = writeOutputJSONL(flags, kept);
  const result = { ok: true, command: 'dedup', stats, ...dest };
  if (flags.stats && flags.stats !== true) {
    const statFile = expandHome(String(flags.stats));
    writeJSON(statFile, { command: 'dedup', stats, at: new Date().toISOString() });
    result.stats_file = statFile;
  }
  // stdout 已经是 JSONL 时把统计写 stderr，避免污染数据
  if (dest.written_to === 'stdout') {
    process.stderr.write(JSON.stringify({ ok: true, command: 'dedup', stats }) + '\n');
  } else {
    out(result);
  }
}

/** filter：L1 + L2 快筛，输出带 _filter 标注的 JSONL。 */
async function cmdFilter(flags) {
  const { rows, bad } = await readInputJSONL(flags, 'filter');
  const cfg = readJSON(resolveConfigPath(), {});
  const seeds = loadSeedTerms(cfg);
  const annotated = rows.map((row) => annotateFilter(row, cfg, seeds));
  const stats = {
    input: rows.length,
    bad_lines: bad.length,
    drop: annotated.filter((r) => r._filter.decision === 'drop').length,
    suspect: annotated.filter((r) => r._filter.decision === 'suspect').length,
    pending_L3: annotated.filter((r) => r._filter.decision === 'pending_L3').length,
    seed_source: seeds.source,
  };
  const dest = writeOutputJSONL(flags, annotated);
  const result = {
    ok: true,
    command: 'filter',
    note: '脚本只做 L1+L2。needs_l3=true 的条目请由 agent 本人做 L3 语义判定（ad.verdict.v1），脚本不替你判。',
    stats,
    ...dest,
  };
  if (dest.written_to === 'stdout') {
    process.stderr.write(JSON.stringify({ ok: true, command: 'filter', stats }) + '\n');
  } else {
    out(result);
  }
}

/** manifest：把 keep 单元写入本地 manifest.jsonl，图片内容寻址落盘，幂等。 */
async function cmdManifest(flags) {
  const { rows, bad } = await readInputJSONL(flags, 'manifest');
  const dataDir = resolveDataDir();
  const manifestPath = flags.out && flags.out !== '-'
    ? String(flags.out)
    : path.join(dataDir, 'manifest.jsonl');
  const imagesDir = flags['images-dir']
    ? expandHome(String(flags['images-dir']))
    : path.join(dataDir, 'images');

  // 已有 manifest 作为幂等基线
  const existing = readJSONL(manifestPath, { softMissing: true }).rows;
  const seenKeys = new Set();
  for (const m of existing) {
    const key = String(m._key || m?.post?.external_id || m?.ad_filter?.external_id || m?.external_id || '');
    if (key) seenKeys.add(key);
  }

  const stats = { input: rows.length, added: 0, skipped_duplicate: 0, skipped_not_keep: 0, images_written: 0, bad_lines: bad.length };
  for (const row of rows) {
    const adf = row.ad_filter || row._filter || {};
    const decision = String(adf.decision || '');
    const externalId = String(row?.post?.external_id || adf.external_id || row.external_id || row.id || '');
    if (decision !== 'keep') { stats.skipped_not_keep++; continue; }
    const key = externalId;
    if (key && seenKeys.has(key)) { stats.skipped_duplicate++; continue; }
    if (key) seenKeys.add(key);

    // 图片内容寻址落盘（本地缓存；真正入库经 upload-image 到服务端）
    const images = Array.isArray(row.images) ? row.images : [];
    for (const im of images) {
      const sha = String(im.sha256 || im.stored_sha256 || '');
      const local = im.local_path ? (path.isAbsolute(im.local_path) ? im.local_path : path.join(dataDir, im.local_path)) : '';
      if (sha && local && fs.existsSync(local)) {
        const destDir = path.join(imagesDir, sha.slice(0, 2));
        const dest = path.join(destDir, sha + path.extname(local));
        if (!fs.existsSync(dest)) {
          fs.mkdirSync(destDir, { recursive: true, mode: 0o700 });
          fs.copyFileSync(local, dest);
          stats.images_written++;
        }
      }
    }

    const record = { ...row, _key: key, _manifest_at: new Date().toISOString() };
    appendJSONL(manifestPath, record);
    stats.added++;
  }
  out({ ok: true, command: 'manifest', manifest: manifestPath, images_dir: imagesDir, stats });
}

/** stats：本地图文库条数、图片数、占用空间、pending 数。 */
function cmdStats(flags) {
  const dataDir = flags['data-dir'] ? expandHome(String(flags['data-dir'])) : resolveDataDir();
  const manifestPath = path.join(dataDir, 'manifest.jsonl');
  const imagesDir = path.join(dataDir, 'images');
  const manifest = readJSONL(manifestPath, { softMissing: true }).rows;
  let imageCount = 0;
  let pendingCount = 0;
  for (const m of manifest) {
    const images = Array.isArray(m.images) ? m.images : [];
    imageCount += images.length;
    pendingCount += images.filter((im) => String(im.state || '') === 'pending').length;
  }
  // 也统计 pending.jsonl（若有）
  const pendingFile = path.join(dataDir, 'pending.jsonl');
  const extraPending = readJSONL(pendingFile, { softMissing: true }).rows.length;
  let diskFiles = 0;
  if (fs.existsSync(imagesDir)) {
    const walk = (d) => {
      for (const e of fs.readdirSync(d, { withFileTypes: true })) {
        const full = path.join(d, e.name);
        if (e.isDirectory()) walk(full);
        else if (e.isFile()) diskFiles++;
      }
    };
    walk(imagesDir);
  }
  out({
    ok: true,
    command: 'stats',
    data_dir: dataDir,
    units: manifest.length,
    images_linked: imageCount,
    images_on_disk: diskFiles,
    disk_usage_bytes: dirSizeBytes(dataDir),
    disk_usage_human: humanBytes(dirSizeBytes(dataDir)),
    pending_images: pendingCount,
    pending_queue_entries: extraPending,
  });
}

/** 检查服务端 §6 改造是否就绪；未就绪时优雅报错。 */
function requireRetrofit(cfg) {
  if (cfg?.ingest?.server_v4_retrofit_done === true) return;
  die('需先完成服务端改造 §6：ingest.server_v4_retrofit_done 当前不是 true。'
    + '请按 references/ingest-api.md §5 完成迁移/接口/联邦改造并核对守卫后再设为 true。');
}

/** upload-image：上传图片到服务端（表单 multipart）。--dry-run 只校验。 */
async function cmdUploadImage(flags) {
  const cfg = readJSON(resolveConfigPath(), null);
  if (!cfg) die('未找到 config.json，请先运行 init');
  const file = flags.file && flags.file !== true ? expandHome(String(flags.file)) : '';
  if (!file || !fs.existsSync(file)) die('请用 --file <path> 指定存在的图片文件');
  const sha = crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex');
  const dryRun = flags['dry-run'] === true || flags['dry-run'] === 'true';
  if (dryRun) {
    out({ ok: true, command: 'upload-image', dry_run: true, file, sha256: sha, byte_size: fs.statSync(file).size, note: 'dry-run：未发起网络请求' });
    return;
  }
  requireRetrofit(cfg);
  const baseUrl = String(cfg.base_url).replace(/\/+$/, '');
  const form = new FormData();
  const bytes = fs.readFileSync(file);
  form.append('image', new Blob([bytes], { type: 'application/octet-stream' }), path.basename(file));
  form.append('permanent', String(cfg?.ingest?.image_permanent !== false));
  form.append('expires_at', String(cfg?.ingest?.image_expires_at || '9999-12-31T23:59:59+00:00'));
  if (flags['blob-id'] && flags['blob-id'] !== true) form.append('blob_id', String(flags['blob-id']));
  const t = readToken();
  const headers = {};
  if (t) headers.Authorization = 'Bearer ' + t;
  let res;
  try {
    res = await fetch(baseUrl + '/api/v1/images', { method: 'POST', headers, body: form });
  } catch (e) {
    die('图片上传网络失败：' + e.message);
  }
  const text = await res.text();
  let data;
  try { data = text ? JSON.parse(text) : {}; } catch { data = { raw: text.slice(0, 500) }; }
  if (!res.ok) die('图片上传失败：HTTP ' + res.status, { status: res.status, data });
  // 不回显 token；两摘要只回显 sha256（原图），stored_sha256 由服务端落盘后返回
  out({ ok: true, command: 'upload-image', sha256: sha, blob_id: data?.blob_id || data?.id || '', response: data });
}

/** ingest-text：把场景描述写入服务端 learning API（source=scrape，带 external_id）。--dry-run 只校验。 */
async function cmdIngestText(flags) {
  const cfg = readJSON(resolveConfigPath(), null);
  if (!cfg) die('未找到 config.json，请先运行 init');
  const input = flags.input && flags.input !== true ? String(flags.input) : '';
  if (!input) die('请用 --input <jsonl|json> 指定场景描述文件');
  let rows = [];
  if (/\.jsonl$/i.test(input)) {
    rows = readJSONL(expandHome(input)).rows;
  } else {
    const one = readJSON(expandHome(input), null);
    if (Array.isArray(one)) rows = one;
    else if (one) rows = [one];
  }
  if (!rows.length) die('输入文件中没有可入库的条目');
  const dryRun = flags['dry-run'] === true || flags['dry-run'] === 'true';
  const prepared = rows.map((r) => ({
    external_id: String(r?.post?.external_id || r?.ad_filter?.external_id || r.external_id || r.id || ''),
    source: 'scrape',
    kind: String(r?.item?.kind || 'episode'),
    scope: String(r?.item?.scope || 'bot'),
    body: String(r?.item?.body || r.body || ''),
    body_chars: Number(r?.item?.body_chars || (r?.item?.body || r.body || '').length),
  }));
  const invalid = prepared.filter((p) => !p.external_id || !p.body || p.body_chars < 1 || p.body_chars > 4000);
  if (invalid.length) {
    out({ ok: false, command: 'ingest-text', error: { message: '存在非法条目（缺 external_id / body，或 body_chars 不在 1..4000）', count: invalid.length }, invalid_sample: invalid.slice(0, 3) });
    process.exit(1);
  }
  if (dryRun) {
    out({ ok: true, command: 'ingest-text', dry_run: true, count: prepared.length, note: 'dry-run：未发起网络请求', sample: prepared[0] });
    return;
  }
  requireRetrofit(cfg);
  const botId = encodeURIComponent(String(cfg.bot_id || '0'));
  const results = [];
  for (const p of prepared) {
    try {
      const data = await api('POST', '/admin/bots/' + botId + '/learning', p);
      results.push({ external_id: p.external_id, ok: true, item_id: data?.item_id || data?.id || '', deduped: Boolean(data?.deduped) });
    } catch (e) {
      results.push({ external_id: p.external_id, ok: false, status: e.status || 0, code: e.code || '', message: e.message });
    }
  }
  out({ ok: results.every((r) => r.ok), command: 'ingest-text', total: results.length, succeeded: results.filter((r) => r.ok).length, failed: results.filter((r) => !r.ok).length, results });
}

// ── 入口分发 ────────────────────────────────────────────────────────────

const argv = process.argv.slice(2);
const cmd = argv[0] || 'help';
const { flags, pos } = parseArgs(argv.slice(1));

const table = {
  doctor: cmdDoctor,
  init: cmdInit,
  dedup: cmdDedup,
  filter: cmdFilter,
  manifest: cmdManifest,
  stats: cmdStats,
  'upload-image': cmdUploadImage,
  'ingest-text': cmdIngestText,
  help: cmdHelp,
};

(async () => {
  // 每个子命令都支持 --help
  if (flags.help === true || flags.help === 'true' || cmd === 'help' || cmd === '--help' || cmd === '-h') {
    cmdHelp({}, [cmd === 'help' ? '' : cmd].filter(Boolean));
    return;
  }
  const fn = table[cmd];
  if (!fn) die('未知命令：' + cmd + '（执行 help 查看全部命令）');
  try {
    await fn(flags, pos);
  } catch (e) {
    die(e?.message || String(e), { code: e?.code, status: e?.status });
  }
})();
