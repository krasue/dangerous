// 「用户手填的服务器地址」的准入判据（纯函数，零依赖）。
//
// 为什么单独一个文件，而不是塞进 nodes.ts：
//   1. 这套判据有两份实现 —— 一份在这里（登录页），一份在 web/index.html 的
//      内联 ES5 里（bundle 加载不出来时的救援页）。两份必须有测试交叉比对，
//      而内联脚本只能在「没有任何 import」的模块上比对；
//   2. 它不依赖 DOM、不依赖 localStorage、不依赖 fetch —— 一个纯字符串函数，
//      放独立文件后自测可以直接跑，不用为了 import 一个函数把整个 nodes.ts
//      （以及它引的 federation.ts）拖进 Node。
//
// 🔴 改这里的任何一条规则，都必须同步改 web/index.html 里的
//    `dangerousNormalizeOrigin`，并跑 web/scripts/rescue-inline.selftest.ts。
//
// 规则来源（PRD-nodes-v1.0 §2.2(a)，四条规定都是"写死、不许宽松"）：
//   - 只接受**纯 origin**：带路径的地址会让后续所有 `/api/v1/...` 请求拼到路径
//     后面，用户看到的是「登录失败」，根因却在地址栏，几乎不可能自己看出来；
//   - 公网必须 https：明文 http 会把 Bearer token 和密码暴露在链路上；
//   - 内网允许 http：家里/公司自建是这个项目的正常用法，禁掉等于把主要用法掐死；
//   - userinfo（`https://real.com@evil.com`）一律拒：真实主机在 @ 后面，
//     而人眼只看得到 @ 前面 —— 这是最经典的钓鱼写法之一。

/** http / https 的默认端口（写 `:443` 与不写是同一个 origin，归一化掉才不会重复出现）。 */
const DEFAULT_PORTS: Record<string, number> = { http: 80, https: 443 };

/**
 * 这个主机名是不是「内网 / 本机」——只有它们允许用明文 http。
 *
 * 覆盖 localhost、整个 127/8 环回、10/8、192.168/16、172.16/12（172.16–31）。
 * 不做 DNS 解析：用户填的是字符串，解析结果还可能变（DNS rebinding），
 * 拿字面量判断至少是确定性的。
 */
export function isPrivateHost(host: string): boolean {
  const h = host.toLowerCase();
  if (h.charAt(0) === '[') {
    return h === '[::1]';
  }
  if (h === 'localhost' || h === '127.0.0.1') {
    return true;
  }
  if (/^127\./.test(h)) {
    return true;
  }
  if (/^10\./.test(h)) {
    return true;
  }
  if (/^192\.168\./.test(h)) {
    return true;
  }
  if (/^172\.(1[6-9]|2[0-9]|3[01])\./.test(h)) {
    return true;
  }
  return false;
}

/**
 * 把一个「用户填的服务器地址」归一化成纯 origin；不合法返回 null。
 *
 * 归一化规则：scheme 与 host 转小写、省略默认端口、去掉唯一允许的尾斜杠。
 * 与 nodes.ts 的 `normalizeOrigin` 区别：那个是给清单里**已经可信**的 api 用的
 * （只去尾斜杠），这个是对**用户输入**做严格准入 —— 两者不能合并，
 * 合并会把严格检查漏到清单路径上（清单里的地址允许带路径吗？不允许，但那是
 * 服务端校验的事，客户端不该在这里替它兜）。
 */
export function normalizeServerOrigin(raw: string): string | null {
  const s = String(raw === null || raw === undefined ? '' : raw).replace(/^\s+|\s+$/g, '');
  if (s === '') {
    return null;
  }
  const m = /^([A-Za-z][A-Za-z0-9+.-]*):\/\/([^/?#]*)([\s\S]*)$/.exec(s);
  if (!m) {
    return null;
  }
  const scheme = m[1].toLowerCase();
  if (scheme !== 'http' && scheme !== 'https') {
    return null;
  }
  // 只允许空尾串或单个 "/"：路径、query、hash 一律拒（它们会让 API 404）。
  const tail = m[3];
  if (tail !== '' && tail !== '/') {
    return null;
  }
  const hostport = m[2];
  if (hostport === '') {
    return null;
  }
  // userinfo 一律拒（见文件头）。
  if (hostport.indexOf('@') >= 0) {
    return null;
  }

  let host = '';
  let port = '';
  let hasPort = false;
  if (hostport.charAt(0) === '[') {
    // IPv6 字面量：[::1] / [::1]:8080
    const close = hostport.indexOf(']');
    if (close < 0) {
      return null;
    }
    host = hostport.substring(0, close + 1);
    const rest = hostport.substring(close + 1);
    if (rest !== '') {
      if (rest.charAt(0) !== ':') {
        return null;
      }
      port = rest.substring(1);
      hasPort = true;
    }
  } else {
    const colon = hostport.indexOf(':');
    if (colon >= 0) {
      host = hostport.substring(0, colon);
      port = hostport.substring(colon + 1);
      hasPort = true;
      // 域名的 host 里不可能再有冒号；有就是畸形输入。
      if (port.indexOf(':') >= 0) {
        return null;
      }
    } else {
      host = hostport;
    }
  }
  if (host === '') {
    return null;
  }

  if (host.charAt(0) === '[') {
    if (!/^\[[0-9A-Fa-f:.]+\]$/.test(host)) {
      return null;
    }
  } else if (!/^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$/.test(host)) {
    // 单段（localhost）、域名、IPv4 都能过；空格 / 下划线 / 中文域名一律拒
    // （中文域名交给浏览器的 punycode 转换，用户手填的场景不值得为它放宽）。
    return null;
  }

  let portNum = 0;
  // 带冒号却写不出端口（`https://a.com:`）视为畸形：浏览器会容忍，
  // 但这种输入 99% 是笔误，与其猜用户想填什么，不如让他重新填一次。
  if (hasPort) {
    if (!/^[0-9]{1,5}$/.test(port)) {
      return null;
    }
    portNum = parseInt(port, 10);
    if (!(portNum >= 1 && portNum <= 65535)) {
      return null;
    }
  }

  if (scheme === 'http' && !isPrivateHost(host)) {
    return null;
  }

  let out = scheme + '://' + host.toLowerCase();
  if (portNum !== 0 && portNum !== DEFAULT_PORTS[scheme]) {
    out += ':' + portNum;
  }
  return out;
}

export interface OriginCheck {
  ok: boolean;
  /** 归一化后的纯 origin（ok 为 false 时是空串）。 */
  origin: string;
  /** 给用户看的一句话原因（ok 为 true 时是空串）。 */
  error: string;
}

/**
 * 校验用户填的地址，并给出**具体**的拒绝理由。
 *
 * 为什么不直接返回 boolean：`https://a.com/x` 与 `http://a.com` 被拒的原因是
 * 两件完全不同的事，提示必须分开写，否则用户只会反复重试同一个地址。
 */
export function parseServerOrigin(raw: string): OriginCheck {
  const origin = normalizeServerOrigin(raw);
  if (origin) {
    return { ok: true, origin, error: '' };
  }
  const s = String(raw === null || raw === undefined ? '' : raw).replace(/^\s+|\s+$/g, '');
  if (s === '') {
    return { ok: false, origin: '', error: '请填写服务器地址' };
  }
  const m = /^([A-Za-z][A-Za-z0-9+.-]*):\/\/([^/?#]*)([\s\S]*)$/.exec(s);
  if (!m) {
    return { ok: false, origin: '', error: '地址要以 https:// 开头，例如 https://example.com' };
  }
  const scheme = m[1].toLowerCase();
  if (scheme !== 'https' && scheme !== 'http') {
    return { ok: false, origin: '', error: '只支持 http / https 地址' };
  }
  const tail = m[3];
  if (tail !== '' && tail !== '/') {
    return { ok: false, origin: '', error: '只填到域名或 IP，不要带路径、参数或 #' };
  }
  if (scheme === 'http') {
    return {
      ok: false,
      origin: '',
      error: '公网地址必须用 https（明文 http 会让登录凭证暴露在链路上）；内网地址可用 http',
    };
  }
  return { ok: false, origin: '', error: '地址格式不对，示例：https://example.com' };
}
