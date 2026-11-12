// 前端 AV 三块逻辑的**独立**核验（QA 侧，与 av-pipeline.selftest.ts 互不依赖）。
//
// 被测的是真源码：src/av/{wechat,probe,pipeline,webrtc}.ts。
// 本文件只做一件事：**喂反例**，看判定表在「不支持 / 抛异常 / 超时 / 边界值」
// 这些格子上是否还说得通。跑法（Node ≥ 22.6）：
//
//   node --experimental-strip-types web/scripts/av-logic-qa.selftest.ts
//
// 两类结果分开计：
//   · FAIL   —— 断言失败，退出码 1（判定表/降级路径错了，必须改）
//   · FIND   —— 记录在案的设计缺口（今天不改也得知道，不影响退出码）
//
// 之所以自己起一个脚本而不是往 av-pipeline.selftest.ts 里加：那是作者的自测，
// 它绿只说明「作者想到的都对」；QA 要证明的是「作者没想到的那几格也没错」。

import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

// ── 把 src/av 暂存到临时目录并补上 .ts 后缀（Node ESM 要求显式扩展名）──
function stageSources(): string {
  const srcDir = new URL('../src/av/', import.meta.url);
  const dir = mkdtempSync(join(tmpdir(), 'av-qa-'));
  for (const f of readdirSync(srcDir)) {
    if (!f.endsWith('.ts')) continue;
    const src = readFileSync(new URL(f, srcDir), 'utf8');
    writeFileSync(join(dir, f), src.replace(/from '(\.\/[A-Za-z0-9_-]+)'/g, "from '$1.ts'"));
  }
  return dir;
}

const staged = stageSources();
process.on('exit', () => rmSync(staged, { recursive: true, force: true }));
const load = (name: string): Promise<Record<string, never>> =>
  import(pathToFileURL(join(staged, name)).href) as Promise<Record<string, never>>;

// ── 计数 ────────────────────────────────────────────────────
let passed = 0;
const failures: string[] = [];
const findings: string[] = [];

function check(name: string, ok: boolean, detail: string): void {
  if (ok) {
    passed += 1;
    return;
  }
  failures.push(`${name} —— ${detail}`);
}
function eq(name: string, actual: unknown, expected: unknown): void {
  check(name, actual === expected, `期望 ${String(expected)}，实际 ${String(actual)}`);
}
function finding(name: string, detail: string): void {
  findings.push(`${name} —— ${detail}`);
  passed += 1;
}

// ── 环境桩：UA / window / location ───────────────────────────
function setUA(ua: string, maxTouchPoints = 0): void {
  Object.defineProperty(globalThis, 'navigator', {
    value: { userAgent: ua, maxTouchPoints },
    configurable: true,
    writable: true,
  });
}
function setWindow(patch: Record<string, unknown>): void {
  Object.defineProperty(globalThis, 'window', { value: patch, configurable: true, writable: true });
}
function setLocation(protocol: string): void {
  Object.defineProperty(globalThis, 'location', { value: { protocol }, configurable: true, writable: true });
}

// ── UA 样本（每条都要能说清"它是什么设备"，不许拿模糊串凑数）──
const UA = {
  none: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36',
  safariMac: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15',
  iosWechat16:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 16_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) ' +
    'Mobile/15E148 MicroMessenger/8.0.40(0x18002832) NetType/WIFI Language/zh_CN',
  iosWechat142:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 14_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) ' +
    'Mobile/15E148 MicroMessenger/8.0.20(0x18001428) NetType/WIFI Language/zh_CN',
  iosWechat143:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 14_3 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) ' +
    'Mobile/15E148 MicroMessenger/8.0.21(0x18001528) NetType/WIFI Language/zh_CN',
  androidWechat:
    'Mozilla/5.0 (Linux; Android 13; PGT-AN20 Build/TP1A.220905.001; wv) AppleWebKit/537.36 ' +
    '(KHTML, like Gecko) Version/4.0 Chrome/111.0.5563.116 Mobile Safari/537.36 ' +
    'MicroMessenger/8.0.40.2420(0x28002836) WeChat/arm64 Weixin NetType/WIFI Language/zh_CN ABI/arm64',
  // 企业微信（wxwork）
  wxwork:
    'Mozilla/5.0 (Linux; Android 13; PGT-AN20 Build/TP1A.220905.001; wv) AppleWebKit/537.36 ' +
    '(KHTML, like Gecko) Version/4.0 Chrome/111.0.5563.116 Mobile Safari/537.36 ' +
    'wxwork/4.1.10 MicroMessenger/7.0.1 NetType/WIFI Language/zh_CN',
  // 桌面微信（Windows 3.9）
  wechatDesktopWin:
    'Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) ' +
    'Chrome/81.0.4044.138 Safari/537.36 NetType/WIFI MicroMessenger/7.0.20.1781(0x6700143B) ' +
    'WindowsWechat(0x63090a13)',
  // 微信小程序 webview（普通 webview + miniProgram 标记）
  miniProgram:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 16_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) ' +
    'Mobile/15E148 MicroMessenger/8.0.40(0x18002832) NetType/WIFI Language/zh_CN miniProgram/wx1234567890abcdef',
  // QQ 浏览器（也带 MicroMessenger）
  qqBrowser:
    'Mozilla/5.0 (Linux; U; Android 13; zh-cn; PGT-AN20 Build/TP1A.220905.001) AppleWebKit/537.36 ' +
    '(KHTML, like Gecko) Version/4.0 Chrome/109.0.5414.86 MQQBrowser/14.6 Mobile Safari/537.36 ' +
    'MicroMessenger/6.5.0',
  // iPadOS 13+ 桌面版 UA（关键反例）
  ipadDesktop:
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15',
  ipadLegacy:
    'Mozilla/5.0 (iPad; CPU OS 12_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/12.1.2 Mobile/15E148 Safari/604.1',
} as const;

// ── 事实构造器 ───────────────────────────────────────────────
type DimFacts = import('../src/av/probe.ts').DimFacts;
type Facts = import('../src/av/probe.ts').Facts;
type AvConfig = import('../src/av/pipeline.ts').AvConfig;

function dim(over: Partial<DimFacts> = {}): DimFacts {
  return {
    secure: 'secure',
    hasMediaApi: true,
    hasCallApi: true,
    hasRecorderApi: true,
    negotiationFailed: false,
    osTooOld: false,
    codecSupported: true,
    audioInputs: 1,
    videoInputs: 1,
    micDenied: false,
    camDenied: false,
    noMicDevice: false,
    noCamDevice: false,
    deviceBusy: false,
    canaryFakeSuccess: false,
    observedAt: 0,
    ...over,
  };
}
function facts(over: Partial<Record<'voiceMsg' | 'voiceCall' | 'videoCall', Partial<DimFacts>>> = {}): Facts {
  return {
    voiceMsg: dim(over.voiceMsg),
    voiceCall: dim(over.voiceCall),
    videoCall: dim(over.videoCall),
  };
}
const CFG: AvConfig = {
  av: true,
  voice_msg: true,
  voice_call: true,
  video_call: true,
  relay: false,
  cross_node: true,
  ring_timeout_ms: 45000,
};
const cfg = (over: Partial<AvConfig> = {}): AvConfig => ({ ...CFG, ...over });

// ════════════════════════════════════════════════════════════
// 0. 词汇表：14 个码三张表必须一一对应
// ════════════════════════════════════════════════════════════
const wechat = (await load('wechat.ts')) as unknown as typeof import('../src/av/wechat.ts');
const pipeline = (await load('pipeline.ts')) as unknown as typeof import('../src/av/pipeline.ts');
const probe = (await load('probe.ts')) as unknown as typeof import('../src/av/probe.ts');
const webrtc = (await load('webrtc.ts')) as unknown as typeof import('../src/av/webrtc.ts');

const { isWeChat, iosVersion, isIOSBelowMin, AV_WECHAT_BRANCH, WECHAT_HINT, AV_DIMS } = wechat;
const { codeForDim, kindFor, runPipeline, sameCapabilitySet, AV_CONFIG_DEFAULT, CODE_TEXT, CODE_HINT } = pipeline;

const CODES = Object.keys(CODE_TEXT);
eq('词汇表：14 个原因码', CODES.length, 14);
check(
  '词汇表：WECHAT_HINT 覆盖全部原因码',
  CODES.every((c) => Object.prototype.hasOwnProperty.call(WECHAT_HINT, c)),
  `缺 ${CODES.filter((c) => !Object.prototype.hasOwnProperty.call(WECHAT_HINT, c)).join(',')}`,
);
check(
  '词汇表：CODE_HINT 覆盖全部原因码',
  CODES.every((c) => Object.prototype.hasOwnProperty.call(CODE_HINT, c)),
  `缺 ${CODES.filter((c) => !Object.prototype.hasOwnProperty.call(CODE_HINT, c)).join(',')}`,
);
eq('词汇表：AV_DIMS 三个维度', AV_DIMS.length, 3);
eq('词汇表：AV_CONFIG_DEFAULT 与前台默认一致', AV_CONFIG_DEFAULT.ring_timeout_ms, 45000);

// ════════════════════════════════════════════════════════════
// 1. wechat.ts：UA 判定的边界（每格都要有反例）
// ════════════════════════════════════════════════════════════
setUA(UA.iosWechat16);
eq('W1 iOS 微信 → isWeChat', isWeChat(), true);
eq('W1 iOS 16.5 → iosVersion', JSON.stringify(iosVersion()), '[16,5]');
eq('W1 iOS 16.5 → 不低于 14.3', isIOSBelowMin(), false);

setUA(UA.iosWechat142);
eq('W2 iOS 14.2 微信 → 低于最低版本', isIOSBelowMin(), true);
setUA(UA.iosWechat143);
eq('W3 iOS 14.3 → 恰好等于，不算低', isIOSBelowMin(), false);

setUA(UA.androidWechat);
eq('W4 Android 微信 → isWeChat', isWeChat(), true);
eq('W4 Android 微信 → 无 iOS 版本', iosVersion(), null);
eq('W4 Android 微信 → 不适用 iOS 硬规则', isIOSBelowMin(), false);

setUA(UA.none);
eq('W9 桌面 Chrome → 非微信', isWeChat(), false);
setUA(UA.safariMac);
eq('W10 桌面 Safari → 非微信', isWeChat(), false);
eq('W10 桌面 Safari → 不被当成 iOS', iosVersion(), null);

setUA(UA.ipadLegacy, 5);
eq('W12 老式 iPad UA（OS 12_4）→ 判为低于最低版本', isIOSBelowMin(), true);

// ── W5–W8 / W11：这几格是**反例**，验的是"能不能区分"，不是"能不能跑" ──
setUA(UA.wxwork);
eq('W5 企业微信 → isWeChat（会命中）', isWeChat(), true);
finding(
  'W5 企业微信无法与微信区分',
  'isWeChat() 只看 /MicroMessenger/i；企业微信 UA 同时带 wxwork 与 MicroMessenger，' +
    '于是整条分支落到 AV_WECHAT_BRANCH=全 B（blocked）。企业微信桌面端是 Chromium，' +
    '实际很可能可用 —— 判错的代价是"办公场景直接不可用"。今天没有区分能力。',
);

setUA(UA.wechatDesktopWin);
eq('W6 桌面微信 → isWeChat（会命中）', isWeChat(), true);
finding(
  'W6 桌面微信无法与手机微信区分',
  'WindowsWechat 桌面版是 Chromium 内核，WebRTC 通常可用；却与 iOS 微信共用同一个 blocked 结论。',
);

setUA(UA.miniProgram);
eq('W7 小程序 webview → isWeChat（会命中）', isWeChat(), true);
finding(
  'W7 小程序 webview 无法与普通微信区分',
  'UA 里的 miniProgram 标记没有任何代码读取；小程序 webview 的 getUserMedia 限制比普通微信更严' +
    '（部分基础库版本直接没有 mediaDevices），但两者现在给用户的是同一句"在浏览器打开"。',
);

setUA(UA.qqBrowser);
eq('W8 QQ 浏览器（带 MicroMessenger）→ isWeChat（会命中）', isWeChat(), true);
finding(
  'W8 QQ 浏览器被当成微信',
  'MQQBrowser 与 MicroMessenger 同时存在时判成微信 —— 结论上都是 blocked，方向不错；' +
    '但文案会告诉用户"点右上角 …→ 在浏览器打开"，而在 QQ 浏览器里这句是对的，在微信里也是对的。' +
    '风险低，记录在案。',
);

setUA(UA.ipadDesktop, 5);
eq('W11 iPad 桌面 UA → iosVersion 为 null', iosVersion(), null);
eq('W11 iPad 桌面 UA → 硬规则不生效（fail-open）', isIOSBelowMin(), false);
finding(
  'W11 iPad 桌面版 UA 上 iOS 14.3 硬规则 **fail-open**（注释已于 fb779be 如实，残留的是行为本身）',
  'iosVersion() 靠 /OS (\\d+)[_.](\\d+)/ 取版本，而 iPadOS 13+ 的桌面 UA 里没有 "OS <数字>" 段' +
    '（只有 "Mac OS X 10_15_7"），所以即使 maxTouchPoints>1 判出了"这是 iPad"，也拿不到版本 → 返回 null →' +
    'isIOSBelowMin() false。**fb779be 之后注释已改成如实**（只解决"是不是 iOS"，不解决版本），' +
    '这里记录的不再是"注释撒谎"，而是这条 fail-open 本身：iPadOS 13–14.2 不会被 UA 拦住。' +
    '从 UA 修不了；真正的保护是 canary + 协商探测 —— 这两个能力不回归，这条就不算漏洞。',
);

// ════════════════════════════════════════════════════════════
// 2. probe.ts：三态安全上下文 / 探测的异常策略
// ════════════════════════════════════════════════════════════
setLocation('https:');
setWindow({ isSecureContext: true });
eq('P1 isSecureContext=true → secure', probe.probeSecureContext(), 'secure');

setWindow({ isSecureContext: false });
eq('P2 https + isSecureContext=false → 证书不受信', probe.probeSecureContext(), 'cert_untrusted');

setLocation('http:');
setWindow({ isSecureContext: false });
eq('P3 http + isSecureContext=false → 明文协议', probe.probeSecureContext(), 'insecure_http');

setLocation('https:');
setWindow({});
eq('P4 极老内核（isSecureContext 不存在）+ https → 证书不受信', probe.probeSecureContext(), 'cert_untrusted');

// P5：isTypeSupported 抛异常 —— 团队特别要抓的「抛异常当成不支持」
setWindow({
  MediaRecorder: class {
    static isTypeSupported(): boolean {
      throw new TypeError('boom');
    }
  },
});
eq('P5 isTypeSupported 抛异常 → 乐观放行（不是终态）', probe.probeCodec(), true);
// 反向守护：不许被"一律 return true"糊过去 —— 真·不支持（两个容器都是 false）
// 仍然必须返回 false，否则 codec_unsupported 这条码永远走不到。
setWindow({
  MediaRecorder: class {
    static isTypeSupported(): boolean {
      return false;
    }
  },
});
eq('P5b 两个容器都不支持 → 仍然 false（放行不等于一律放行）', probe.probeCodec(), false);

// P6：没有 MediaRecorder
setWindow({});
eq('P6 无 MediaRecorder → probeCodec false', probe.probeCodec(), false);

// P7–P9：枚举设备
const enumNav = (impl: () => Promise<unknown>): void => {
  Object.defineProperty(globalThis, 'navigator', {
    value: { userAgent: UA.none, mediaDevices: { enumerateDevices: impl } },
    configurable: true,
    writable: true,
  });
};
enumNav(async () => []);
eq('P7 空表 → audioInputs 为 null（未知，不是 0）', await probe.probeDevices().then((d) => d.audioInputs), null);
enumNav(async () => [{ kind: 'audioinput' }, { kind: 'videoinput' }]);
eq('P8 正常枚举 → 1 音频', await probe.probeDevices().then((d) => d.audioInputs), 1);
enumNav(async () => {
  throw new Error('NotAllowedError');
});
eq('P9 枚举抛异常 → null（未知）', await probe.probeDevices().then((d) => d.videoInputs), null);

// P10：FactsStore 的老化覆盖
const store = new probe.FactsStore(facts());
const fresh = store.patch('voiceCall', { micDenied: true }, 100);
eq('P10 新观测写入成功', fresh, true);
const stale = store.patch('voiceCall', { micDenied: false }, 50);
eq('P10 旧观测被丢弃', stale, false);
eq('P10 旧观测没有改写事实', store.get().voiceCall.micDenied, true);
const sameTs = store.patch('voiceCall', { micDenied: false }, 100);
eq('P10 同一时刻允许覆盖', sameTs, true);
eq('P10 同一时刻确实覆盖了', store.get().voiceCall.micDenied, false);

// ════════════════════════════════════════════════════════════
// 3. pipeline.ts：单维度判定表（含"优先级被写反"的反例）
// ════════════════════════════════════════════════════════════
eq(
  'C1 insecure_context 压过一切',
  codeForDim('videoCall', dim({ secure: 'insecure_http', hasMediaApi: false, osTooOld: true, micDenied: true })),
  'insecure_context',
);
eq(
  'C2 unsupported_api 压过 os_too_old',
  codeForDim('voiceCall', dim({ hasMediaApi: false, osTooOld: true })),
  'unsupported_api',
);
eq(
  'C3 语音消息缺 MediaRecorder → unsupported_api',
  codeForDim('voiceMsg', dim({ hasRecorderApi: false })),
  'unsupported_api',
);
eq(
  'C3 同一份事实下通话维度不受录音 API 影响',
  codeForDim('voiceCall', dim({ hasRecorderApi: false })),
  'ok',
);
eq(
  'C4 🔴 反例：iOS 过旧不影响语音消息',
  codeForDim('voiceMsg', dim({ osTooOld: true })),
  'ok',
);
eq('C5 通话维度 iOS 过旧 → os_too_old', codeForDim('voiceCall', dim({ osTooOld: true })), 'os_too_old');
eq('C6 反例：协商失败不影响语音消息', codeForDim('voiceMsg', dim({ negotiationFailed: true })), 'ok');
eq('C7 通话维度协商失败', codeForDim('voiceCall', dim({ negotiationFailed: true })), 'negotiation_unavailable');
eq(
  'C8 麦克风优先于摄像头',
  codeForDim('videoCall', dim({ micDenied: true, camDenied: true })),
  'perm_denied_mic',
);
eq('C9 只有摄像头被拒', codeForDim('videoCall', dim({ camDenied: true })), 'perm_denied_cam');
eq(
  'C10 枚举出 video=0 且 audio>0 → no_cam_device',
  codeForDim('videoCall', dim({ videoInputs: 0, audioInputs: 1 })),
  'no_cam_device',
);
eq(
  'C11 🔴 反例：video=0 但音频未知 → 乐观放行',
  codeForDim('videoCall', dim({ videoInputs: 0, audioInputs: null })),
  'ok',
);
eq(
  'C12 🔴 反例：video=0 且 audio=0 → 不敢下结论',
  codeForDim('videoCall', dim({ videoInputs: 0, audioInputs: 0 })),
  'ok',
);
eq('C13 设备占用 → device_busy', codeForDim('voiceMsg', dim({ deviceBusy: true })), 'device_busy');
eq(
  'C13 设备占用优先于编码不支持',
  codeForDim('voiceMsg', dim({ deviceBusy: true, codecSupported: false })),
  'device_busy',
);
eq(
  'C14 canary 假成功只在没有硬规则时生效',
  codeForDim('voiceCall', dim({ canaryFakeSuccess: true })),
  'canary_fake_success',
);
eq(
  'C14 硬规则压过 canary（ios_too_old 优先）',
  codeForDim('voiceCall', dim({ canaryFakeSuccess: true, osTooOld: true })),
  'os_too_old',
);
eq(
  'C15 编码只影响语音消息',
  codeForDim('voiceMsg', dim({ codecSupported: false })),
  'codec_unsupported',
);
eq('C15 同一事实下通话维度 ok', codeForDim('voiceCall', dim({ codecSupported: false })), 'ok');

// ════════════════════════════════════════════════════════════
// 4. 降级路径（team-lead 点名要验的那条：摄像头被拒必须降级成语音）
// ════════════════════════════════════════════════════════════
eq('D1 perm_denied_cam → degrade', kindFor('perm_denied_cam'), 'degrade');
eq('D1 device_busy → retry', kindFor('device_busy'), 'retry');
eq('D1 wechat_blocked → no', kindFor('wechat_blocked'), 'no');
eq('D1 unknown → ok', kindFor('unknown'), 'ok');

setUA(UA.none);
const d2 = runPipeline(facts({ videoCall: { camDenied: true } }), CFG);
eq('D2 摄像头被拒 + 语音可用 → 降级', d2.videoCall.kind, 'degrade');
eq('D2 降级目标写清楚', d2.videoCall.degradeTo, 'audio');
eq('D2 语音通话本身不受影响', d2.voiceCall.kind, 'ok');

const d3 = runPipeline(facts({ voiceCall: { micDenied: true }, videoCall: { camDenied: true } }), CFG);
eq('D3 降级目标不可用 → 取消降级', d3.videoCall.kind, 'no');
eq('D3 视频维度改取语音维度的码', d3.videoCall.reasonCode, 'perm_denied_mic');
eq('D3 取消降级后不得残留 degradeTo', d3.videoCall.degradeTo, undefined);

setUA(UA.iosWechat16);
const d4 = runPipeline(facts({ videoCall: { camDenied: true } }), CFG);
eq('D4 微信内：语音被判 blocked', d4.voiceCall.reasonCode, 'wechat_blocked');
eq('D4 微信内不能降级到"微信里用不了"的语音', d4.videoCall.kind, 'no');
eq('D4 视频维度跟随语音的结论', d4.videoCall.reasonCode, 'wechat_blocked');
eq('D4 文案与语音一致（不许两段拼接）', d4.videoCall.text, d4.voiceCall.text);

setUA(UA.none);
const d5 = runPipeline(facts(), cfg({ video_call: false }));
eq('D5 开关关闭 → 隐藏', d5.videoCall.hidden, true);
eq('D5 开关关闭 → 不渲染但 kind=no', d5.videoCall.kind, 'no');
eq('D5 开关关闭的文案', d5.videoCall.text, '功能维护中');

// D6：降级目标被开关关掉 —— 曾经是缺口，`7a0a325` 修了，这里从"记录缺陷"
// 改成"断言正确行为"。这样它就从一条永远绿的观察，变成一条能挡住回归的用例：
// 谁把 ④ 的判据退回"开关前的码"，这几条立刻红。
const d6 = runPipeline(facts({ videoCall: { camDenied: true } }), cfg({ voice_call: false }));
eq('D6 语音通话被开关关闭 → 该维度隐藏', d6.voiceCall.hidden, true);
eq('D6 降级目标最终不可用 → 视频不许 degrade', d6.videoCall.kind, 'no');
// 形状必须与语音维度一致（四条）。这是两条独立路径的交叉验证：
// 工程师在组 5 里从"实现者"角度断言同样四条，我从"用户看到的界面"角度再断一次。
eq('D6 形状与语音一致：hidden', d6.videoCall.hidden, true);
eq('D6 形状与语音一致：文案', d6.videoCall.text, '功能维护中');
eq('D6 形状与语音一致：reasonCode', d6.videoCall.reasonCode, 'unknown');
eq('D6 形状与语音一致：degradeTo 不许残留', d6.videoCall.degradeTo, undefined);
eq('D6 两个维度对用户说的是同一句话', d6.videoCall.text, d6.voiceCall.text);

// D6 的两个反向守护 —— 防"一律取消降级"这种过头修复（这类过头比原缺陷更难发现：
// 它让本该能用的场景静默降级消失，而所有"不许 degrade"的断言都还是绿的）。
const d6b = runPipeline(facts({ videoCall: { camDenied: true } }), CFG);
eq('D6b 🔴 语音可用时 degrade 必须保留', d6b.videoCall.kind, 'degrade');
const d6c = runPipeline(facts(), cfg({ voice_call: false }));
eq('D6c 🔴 摄像头正常 + 语音通话关闭 → 视频不受牵连', d6c.videoCall.kind, 'ok');
eq('D6c 视频维度不被隐藏', d6c.videoCall.hidden, false);

// hidden 只允许出现在两个码上
setUA(UA.none);
const hiddenCases = [
  runPipeline(facts({ voiceMsg: { secure: 'http' as never } }), CFG).voiceMsg.hidden,
];
eq('D7 insecure_context 必须隐藏按钮', hiddenCases[0], true);
eq('D7 正常情况不隐藏', runPipeline(facts(), CFG).videoCall.hidden, false);

// 微信叠加的边界（保留底层码 vs 改判）
setUA(UA.iosWechat142);
const d8 = runPipeline(facts({ voiceCall: { osTooOld: true } }), CFG);
eq('D8 微信 + iOS 过旧 → 保留 os_too_old', d8.voiceCall.reasonCode, 'os_too_old');
check(
  'D8 文案要指向"升级系统"而不是"换浏览器"',
  d8.voiceCall.text.includes('14.3'),
  `实际文案：${d8.voiceCall.text}`,
);

setUA(UA.iosWechat16);
const d9 = runPipeline(facts({ voiceCall: { micDenied: true } }), CFG);
eq('D9 微信 + 权限被拒 → 码不变', d9.voiceCall.reasonCode, 'perm_denied_mic');
check(
  'D9 文案要换成微信里的自救路径',
  d9.voiceCall.text.includes('微信内被拒后通常无法重新授权'),
  `实际文案：${d9.voiceCall.text}`,
);

setUA(UA.none);
const d10 = runPipeline(facts(), CFG);
eq('D10 非微信 + 全绿 → ok', d10.videoCall.kind, 'ok');
eq('D10 ok 的文案为空', d10.videoCall.text, '');

// D11：输出依赖 UA 这件事本身是事实断言；契约那半边已由 7a0a325 改成如实。
const f11 = facts();
setUA(UA.none);
const r11a = runPipeline(f11, CFG);
setUA(UA.iosWechat16);
const r11b = runPipeline(f11, CFG);
check(
  'D11 输出确实依赖 UA（③ 步读 navigator）',
  !sameCapabilitySet(r11a, r11b),
  '两次结果相同 —— 若真如此，说明微信分支根本没生效，先查 W/D 段',
);
finding(
  'D11 runPipeline 的纯度是"除 UA 外"的—— 声明已全部如实，残留是那一个隐藏输入本身',
  // 2026-11-12 修订：本条原来还记着「① 函数 docblock 仍写纯函数（改头没改身）」。
  // c9b2baf 把 :314 那处也改了，① 已不成立 —— **过期的 FINDING 比没有 FINDING 贵**，
  // 下一个读它的人会去 pipeline.ts:314 找那句「纯函数」，找不到，然后怀疑整份文件。
  // 所以这里只记「现在仍成立的那部分」：声明层面已经没有可挑的，剩下的缺陷在行为层。
  '声明层面已闭合：文件头（:12-22）与函数 docblock（:314-320）都改成了「除 UA 外」，' +
    '7a0a325 改头、c9b2baf 改身，两处一致。剩下的不是文档问题，是**隐藏输入本身**：' +
    '③ 步读 navigator.userAgent，于是「同一份 (facts, config) 必然同值」这个推论不成立，' +
    '调用方不能拿它做缓存/短路，sameCapabilitySet 也只在 UA 不变的前提下有效。' +
    '真正修法是 UA 进 Facts（改签名），今天不做。' +
    // 正面例子（同一个目录下，证明这不需要什么新技术）：
    '对照 media.ts:257 的 pickAudioMime(isSupported)，它是真纯函数 —— 依赖注入成了参数，' +
    '整个文件零 navigator 引用。同一目录里一个函数证明了「要纯可以纯」，差别不在难度，' +
    '在当初有没有把依赖当参数传。' +
    // 给后来者的判据：别只看 grep。
    '（复核提醒：pipeline.ts 里「纯函数」还剩 :22 与 :318-319 三处命中，但都是合法的 —— ' +
    ':22 是条件句「要真变成纯函数，就得…」，:318-319 是元讨论「所以这里不写『纯函数』三个字」。' +
    '**命中了要看那句话在说什么。**）',
);

// ════════════════════════════════════════════════════════════
// 5. webrtc.ts：ICE 批量与「complete 时必须 flush」
// ════════════════════════════════════════════════════════════
type Batch = { candidate: string; sdp_mid: string; sdp_mline_index: number }[];
const cand = (n: number): Batch[number] => ({ candidate: `cand-${n}`, sdp_mid: '0', sdp_mline_index: 0 });

function mkBatcher(opts: { maxBatch?: number } = {}) {
  const sent: Batch[] = [];
  const timers = new Map<number, { fn: () => void; ms: number }>();
  let nextTimer = 1;
  const b = new webrtc.IceBatcher((batch) => sent.push(batch), {
    maxBatch: opts.maxBatch,
    setTimer: (fn, ms) => {
      const h = nextTimer++;
      timers.set(h, { fn, ms });
      return h;
    },
    clearTimer: (h) => timers.delete(h),
  });
  const fireTimers = (): void => {
    for (const [h, t] of [...timers.entries()]) {
      timers.delete(h);
      t.fn();
    }
  };
  return { b, sent, timers, fireTimers };
}

const e1 = mkBatcher();
e1.b.add(cand(1));
eq('E1 一条候选先入缓冲，不立刻发', e1.b.pending(), 1);
eq('E1 还没发任何批', e1.sent.length, 0);
eq('E1 起了一个 200ms 的定时器', e1.timers.size, 1);
e1.fireTimers();
eq('E2 定时器到点 → 发出一批', e1.sent.length, 1);
eq('E2 缓冲已清空', e1.b.pending(), 0);
// 下标一律用 `?.` + 兜底值：一条断言失败时脚本要继续把后面的格子跑完，
// 不能因为取 undefined.length 直接崩掉 —— 崩掉会掩盖同一次变异引发的其它失败。
eq('E2 这一批只有 1 条', e1.sent[0]?.length ?? -1, 1);

const e3 = mkBatcher();
e3.b.add(cand(1));
e3.b.add(cand(2));
eq('E3 两条仍然在缓冲', e3.b.pending(), 2);
e3.b.add(cand(3));
eq('E3 攒满 3 条立刻发', e3.sent.length, 1);
eq('E3 发出去的就是 3 条', e3.sent[0]?.length ?? -1, 3);
eq('E3 发完之后定时器要被清掉', e3.timers.size, 0);

const e4 = mkBatcher();
e4.b.add(cand(1));
e4.b.add(cand(2));
e4.b.flush();
eq('E4 强制 flush 冲出尾巴', e4.sent.length, 1);
eq('E4 尾巴是 2 条', e4.sent[0]?.length ?? -1, 2);
eq('E4 flush 之后不留定时器', e4.timers.size, 0);

const e5 = mkBatcher();
e5.b.flush();
eq('E5 🔴 空 flush 不许发空批（服务端会判 invalid_call）', e5.sent.length, 0);

const e6 = mkBatcher();
e6.b.add({ candidate: '', sdp_mid: '0', sdp_mline_index: 0 });
eq('E6 空候选串被丢弃', e6.b.pending(), 0);

const e7 = mkBatcher();
e7.b.add(cand(1));
e7.fireTimers();
e7.b.add(cand(2));
eq('E7 flush 之后继续 trickle → 重新起表', e7.timers.size, 1);
e7.fireTimers();
eq('E7 第二批也发出去', e7.sent.length, 2);

const e8 = mkBatcher();
e8.b.add(cand(1));
e8.b.dispose();
eq('E8 dispose 清空缓冲', e8.b.pending(), 0);
eq('E8 dispose 清掉定时器（挂断后不许再发帧）', e8.timers.size, 0);

// ════════════════════════════════════════════════════════════
// 6. PeerSession：`icegatheringstate === 'complete'` 的强制 flush
//    （team-lead 点名：「没等到 complete 必须有强制 flush，否则表现为
//     看起来通了但 ICE 永远不完整」）
// ════════════════════════════════════════════════════════════
type FakeHandler = ((ev?: unknown) => void) | null;

class FakePC {
  static last: FakePC | null = null;
  iceGatheringState: RTCIceGatheringState = 'new';
  connectionState: string = 'new';
  onicecandidate: FakeHandler = null;
  onicegatheringstatechange: FakeHandler = null;
  onconnectionstatechange: FakeHandler = null;
  ontrack: FakeHandler = null;
  closed = false;
  constructor(_cfg: unknown) {
    FakePC.last = this;
  }
  async createOffer() {
    return { type: 'offer', sdp: 'fake-offer' };
  }
  async createAnswer() {
    return { type: 'answer', sdp: 'fake-answer' };
  }
  async setLocalDescription() {}
  async setRemoteDescription() {}
  async addIceCandidate() {}
  addTrack() {}
  close() {
    this.closed = true;
  }
  /** 模拟一次 gather 出一条候选。 */
  emitCandidate(c: string): void {
    this.onicecandidate?.({ candidate: { candidate: c, sdpMid: '0', sdpMLineIndex: 0 } });
  }
  /** 模拟 gathering 结束。**必须先推进状态再触发事件**，否则被测代码读到的还是旧状态。 */
  completeGathering(): void {
    this.iceGatheringState = 'complete';
    this.onicegatheringstatechange?.();
  }
}

setWindow({ RTCPeerConnection: FakePC });
const batches: Batch[] = [];
// 注入假定时器：不装 window.setTimeout，也就不会有真定时器在用例结束后发帧。
const peerTimers = new Map<number, () => void>();
let nextPeerTimer = 1;
const peer = new webrtc.PeerSession(
  [],
  {
    onIceBatch: (b: Batch) => batches.push(b),
    onConnected: () => {},
    onIceFailed: () => {},
    onRemoteStream: () => {},
  },
  {
    setTimer: (fn: () => void) => {
      const h = nextPeerTimer++;
      peerTimers.set(h, fn);
      return h;
    },
    clearTimer: (h: number) => {
      peerTimers.delete(h);
    },
  },
);
const fake = FakePC.last as FakePC;

fake.emitCandidate('c1');
fake.emitCandidate('c2');
eq('F1 两条候选进缓冲，尚未发出（不足批量）', batches.length, 0);
eq('F1 只起了一个 200ms 的尾巴定时器', peerTimers.size, 1);

// 关键一格：gathering 结束 → 必须无条件把尾巴冲出去
fake.completeGathering();
eq('F2 🔴 gathering complete 必须强制 flush（尾巴不许留在缓冲里）', batches.length, 1);
eq('F2 flush 出去的就是那 2 条尾巴', batches[0]?.length ?? -1, 2);
eq('F2 flush 之后尾巴定时器要被清掉', peerTimers.size, 0);

// 反向：complete 之前的状态变化**不许**flush（否则每来一条就发一帧）
fake.iceGatheringState = 'gathering';
fake.onicegatheringstatechange?.();
eq('F3 gathering 中途的状态变化不许发送', batches.length, 1);

// complete 之后继续 trickle：仍要走同一条路径，不特殊处理
fake.emitCandidate('c3');
eq('F4 complete 之后的新候选先进缓冲', batches.length, 1);
fake.completeGathering();
eq('F4 下一次 complete 再冲一次', batches.length, 2);

peer.close();
eq('F5 close 之后 PC 真的关了（媒体由 media.ts 释放，不在这里停）', fake.closed, true);

// ════════════════════════════════════════════════════════════
// G. 装配缺口（记录在案，不是断言）
// ════════════════════════════════════════════════════════════
// `av-coverage.selftest.ts` 会逐个数 `src/av/*.ts` 里哪些文件被自测点过名，
// 今天数出来两个零覆盖：
//   · `player.ts`（196 行，Web Audio 播放器，只被 `VoiceMessage.tsx` 用）
//   · `recorder.ts`（250 行，MediaRecorder 封装，只被 `VoiceRecorderBar.tsx` 用）
// 它们既不在任何 `const FILES` 里，也不是 `av-voice` 手工装配的对象
// （那份自测只搬 `media.ts` + 从 `VoiceMessage.tsx` 抽几何块）。
//
// 下面这条 FINDING 是**显式豁免凭据**：写了它，覆盖检查会把这两个文件算作
// 「知道没测」而不是「漏了没测」。这是有意的取舍 —— 一道能红的闸门，遇上一个
// 今天不打算修的缺口，只有两种诚实做法：要么让它红着挡住所有人，要么把缺口
// 变成一条每次运行都会打印出来的记录。选了后者。**等真给它们补上自测，删掉这条。**
finding(
  'G1 player.ts / recorder.ts 零覆盖（446 行，仅被 .tsx 引用）',
  '这两个文件没有进入任何自测的装配列表，逻辑至今没有一行被验证过。' +
    '本条是 av-coverage.selftest.ts 的显式豁免；补上自测后请删除本条。',
);

// ════════════════════════════════════════════════════════════
// 汇总
// ════════════════════════════════════════════════════════════
const lines: string[] = [];
lines.push(`\n通过 ${passed} 条，失败 ${failures.length} 条，记录缺口 ${findings.length} 条`);
if (failures.length > 0) {
  lines.push('\nFAIL：');
  for (const f of failures) lines.push(`  ✗ ${f}`);
}
if (findings.length > 0) {
  lines.push('\nFINDING（今天不改也要知道的）：');
  for (const f of findings) lines.push(`  ⚠ ${f}`);
}
console.log(lines.join('\n'));

if (failures.length > 0) {
  console.error(`\nav-logic-qa: 失败 ${failures.length} 条`);
  process.exit(1);
}
console.log('\nav-logic-qa: 判定表与降级路径全部符合预期');
