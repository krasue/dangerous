// 链接协议白名单（v0.38.5）。
//
// 为什么必须有这一层：Markdown 正文是**用户可写**的内容，而 `<a href>` 是唯一
// 一处把用户输入的字符串原样交给浏览器的位置。`[点我](javascript:alert(1))`
// 在改动前是可以直接执行的；而公众号文章会被复制到每一台节点的每一个读者面前，
// 于是「一个节点上写一篇这样的文章」等于给全网投毒。React 不会替你挡
// `javascript:`（它只挡字符串拼接进 innerHTML 那条路），必须自己判。
//
// 为什么不是「只放行绝对 http(s) URL」：正文里大量用站内相对路径
// （`/api/v1/images/...`、`#某一段`、`../docs/x`），全砍掉等于让站内链接失效。
// 无 scheme 的字符串在浏览器里就是相对 URL，跳不出当前源，本身不构成 XSS。
//
// 兼容性铁律（iOS 11 / Chromium 66 / 微信 X5）：
// 只用 indexOf / slice / toLowerCase / charCodeAt / charAt，不碰
// String.replaceAll、Array.prototype.at、Object.hasOwn、structuredClone、
// crypto.randomUUID、AbortSignal.timeout —— 这些都在
// server/internal/httpapi/browser_compat_test.go 的禁用清单里。

/** 允许出现在 href 里的 scheme（全小写，不含冒号）。 */
const ALLOWED_SCHEMES = ['http', 'https', 'mailto'];

/** ASCII 空格与控制字符判定（0x00–0x20 与 DEL）。 */
function isBlankCode(c: number): boolean {
  return c <= 0x20 || c === 0x7f;
}

/**
 * 剥掉首尾空白与 C0 控制字符。
 *
 * 不能只用 `trim()`：
 *   - `trim()` 会连 Unicode 空白（如 U+00A0、U+3000）一起剥，那些字符在 URL 里
 *     并不是空白，剥掉会改变链接本身；
 *   - 而浏览器解析 URL 前真正会剥的是 ASCII 空白 / 控制字符 ——
 *     `"\tjavascript:alert(1)"` 在 Chrome 里就是 `javascript:alert(1)`。
 * 所以这里按浏览器的口径手工剥，判据与浏览器一致。
 */
function trimAscii(raw: string): string {
  let start = 0;
  while (start < raw.length && isBlankCode(raw.charCodeAt(start))) start += 1;
  let end = raw.length;
  while (end > start && isBlankCode(raw.charCodeAt(end - 1))) end -= 1;
  return raw.slice(start, end);
}

/**
 * 返回可以安全写进 `href` 的字符串；不安全时返回 `null`（调用方必须退化成纯文本）。
 *
 * 规则：
 *   - 无 scheme → 放行（相对路径 `/api/v1/x`、锚点 `#a`、`../x`、`?q=1`）；
 *   - scheme 是 http / https / mailto（大小写不敏感）→ 放行；
 *   - 其余一律拒绝：`javascript:`、`data:`、`vbscript:`、`file:` 等等；
 *   - 协议相对地址（`//evil.com`、`\\evil.com`、`/\evil.com`、`\/evil.com`）
 *     也拒绝 —— 它继承当前 scheme，等于一条不受白名单约束的外链，而它与站内
 *     绝对路径只差一个字符。
 */
export function safeHref(raw: string): string | null {
  const s = trimAscii(raw || '');
  if (!s) {
    // 空 href 会让点击跳到当前页顶部，视觉上像「链接坏了」。当成不安全处理，
    // 调用方渲染成纯文本，内容不丢。
    return null;
  }

  // 协议相对：浏览器会拼上当前 scheme。`//evil.com` 与站内路径 `/api/x`
  // 只差一个字符，误判的代价是把读者送去任意站点，所以直接拒。
  //
  // 四种组合都要判：WHATWG 的 special scheme（http/https/ws/wss/ftp/file）里
  // 反斜杠与正斜杠**等价**，所以 `/\evil.com` 与 `\/evil.com` 在真浏览器里
  // 都会被解析成 `https://evil.com/` —— 只看「同字符组合」等于留了两个缺口。
  const first = s.charAt(0);
  const second = s.charAt(1);
  const firstSlash = first === '/' || first === '\\';
  const secondSlash = second === '/' || second === '\\';
  if (firstSlash && secondSlash) return null;

  const colon = s.indexOf(':');
  if (colon < 0) {
    // 整个字符串里没有冒号 → 不可能是 `scheme:` 形式 → 相对 URL，放行。
    return s;
  }

  // 冒号之前出现了路径分隔符，说明这个冒号属于路径/查询串，不是 scheme：
  //   `/api/v1/a:b`、`./x:y`、`?q=1:2`、`#a:b`
  // 只在「冒号是最早出现的分隔符」时才按 scheme 处理。
  const marks = [s.indexOf('/'), s.indexOf('?'), s.indexOf('#')];
  let earliest = -1;
  for (let i = 0; i < marks.length; i += 1) {
    const m = marks[i];
    if (m < 0) continue;
    if (earliest < 0 || m < earliest) earliest = m;
  }
  if (earliest >= 0 && earliest < colon) return s;

  const scheme = s.slice(0, colon).toLowerCase();
  for (let i = 0; i < ALLOWED_SCHEMES.length; i += 1) {
    if (scheme === ALLOWED_SCHEMES[i]) return s;
  }
  return null;
}

export default safeHref;
