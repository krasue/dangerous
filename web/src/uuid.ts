/**
 * 客户端 ID 生成（兼容层）。
 *
 * `crypto.randomUUID()` 只在「安全上下文 + 较新内核」中存在：
 *   - Safari / iOS 需要 15.4 以上（iOS 14 及以下没有）
 *   - Chrome / 安卓 WebView 需要 92 以上
 *   - 微信 X5、部分国产浏览器长期停在更老的 Chromium
 * 直接调用会抛 `crypto.randomUUID is not a function`。而发送文本、发送图片
 * 都要先生成 client_msg_id（服务端用于幂等去重），于是整个发送按钮一起失效——
 * 这正是 v0.9.4 要修的手机端故障。
 *
 * 三级降级，任何一级可用即可：
 *   1. crypto.randomUUID（原生，最快）
 *   2. crypto.getRandomValues 手搓 UUID v4（iOS 6+ / Android 4.4+ 都有 WebCrypto）
 *   3. 时间戳 + Math.random（连 WebCrypto 都没有的极老内核，仍能保证单机唯一）
 *
 * 服务端只校验「非空且 ≤128 字符」，不要求 RFC 4122 格式；前两级产出标准 v4，
 * 第三级只是形状相似，用于极端兜底。
 */

/** 两位十六进制补零。不用 padStart，避免依赖 ES2017 内置方法。 */
function hex2(n: number): string {
  const s = n.toString(16);
  return s.length === 1 ? '0' + s : s;
}

function fromRandomValues(): string | null {
  // 老内核里 crypto 可能不存在，也可能存在但没有 getRandomValues。
  if (typeof crypto === 'undefined' || typeof crypto.getRandomValues !== 'function') {
    return null;
  }
  const b = new Uint8Array(16);
  try {
    crypto.getRandomValues(b);
  } catch {
    return null;
  }
  // RFC 4122 v4：第 7 字节高 4 位为版本号 0100，第 9 字节高 2 位为变体 10。
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  let out = '';
  for (let i = 0; i < 16; i += 1) {
    if (i === 4 || i === 6 || i === 8 || i === 10) out += '-';
    out += hex2(b[i]);
  }
  return out;
}

function fallbackId(): string {
  // 最后一次兜底：同一毫秒内也尽量不撞。前缀带时间戳，便于排查顺序。
  const rnd = () => Math.floor(Math.random() * 0x10000).toString(16);
  return (
    Date.now().toString(16) +
    '-' +
    rnd() +
    '-4' +
    rnd().slice(-3) +
    '-a' +
    rnd().slice(-3) +
    '-' +
    rnd() +
    rnd() +
    rnd()
  );
}

/** 生成一个客户端唯一 ID，永不抛错。 */
export function newId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    try {
      return crypto.randomUUID();
    } catch {
      /* 某些内核在非安全上下文抛 SecurityError，继续降级 */
    }
  }
  return fromRandomValues() ?? fallbackId();
}

/**
 * 生成较短的消息 ID（32 位 hex，无连字符）。
 * 用于不值得走完整 UUID 的场合；同样带三级降级。
 */
export function newShortId(): string {
  return newId().replace(/-/g, '').slice(0, 32);
}
