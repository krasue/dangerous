// 能力流水线（web/src/av/pipeline.ts）的自测：不引入任何 npm 依赖、不进 vite build。
//
// 被测对象是**真源码**（`../src/av/pipeline.ts`），不是抄一份副本。
//
// 为什么放在 web/scripts/ 而不是 web/src/：
//   · tsconfig 的 include 只有 ["src", "vite.config.ts"]，放这里才不会被
//     `noUnusedLocals` / `types: ["vite/client"]` 约束到（本文件用了 process）；
//   · server/internal/httpapi/browser_compat_test.go 会遍历 web/src 查禁用 API，
//     自测脚本不该被卷进那条契约；
//   · 它在 src 之外，vite 的产物里永远不会有它。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/av-pipeline.selftest.ts
//
// 失败退出码 1，可以直接挂 CI。

// ── 先造一个可切换的 UA，再动态 import ───────────────────────
//
// `pipeline.ts` 走 `isWeChat()` 读 `navigator.userAgent`。ESM 的 import 是
// 提升的（先于模块体执行），所以要改 UA 就必须用动态 import —— 否则永远是
// Node 自己的 UA，微信那一整组用例会静默变成"非微信"而全部通过（假绿）。

const WECHAT_IOS_UA =
  'Mozilla/5.0 (iPhone; CPU iPhone OS 16_5 like Mac OS X) AppleWebKit/605.1.15 ' +
  '(KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.40(0x18002832) NetType/WIFI Language/zh_CN';
const CHROME_UA =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 ' +
  '(KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36';

function setUA(ua: string): void {
  // Node ≥21 的 `globalThis.navigator` 是**只读 getter**（`Cannot set property`），
  // 直接赋值会抛 TypeError。必须用 defineProperty 覆盖（本脚本是 ESM，可以）。
  Object.defineProperty(globalThis, 'navigator', {
    value: { userAgent: ua, maxTouchPoints: 0 },
    configurable: true,
    writable: true,
  });
}

setUA(CHROME_UA);

// ── 把被测源码铺到临时目录再 import ─────────────────────────
//
// 两个原因，缺一不可：
//   1. Node 的 ESM 解析**要求显式扩展名**，而 `src/av/*.ts` 是按 bundler 规则
//      写的无扩展名 import（`from './wechat'`）。直接在原地 import 会
//      `ERR_MODULE_NOT_FOUND`。
//   2. 我们要测**真源码**，不能抄副本 —— 所以只做一件事：把 `from './x'`
//      改写成 `from './x.ts'`，代码一个字都不动。
// 这是仓库里既有的做法（见 scripts/article-blocks.selftest.ts）。
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const SRC = new URL('../src/av/', import.meta.url);
const FILES = ['wechat.ts', 'media.ts', 'probe.ts', 'pipeline.ts'] as const;

function stageSources(): string {
  const dir = mkdtempSync(join(tmpdir(), 'av-pipe-'));
  for (const f of FILES) {
    const src = readFileSync(new URL(f, SRC), 'utf8');
    const rewired = src.replace(/from '(\.\/[A-Za-z0-9_-]+)'/g, "from '$1.ts'");
    writeFileSync(join(dir, f), rewired);
  }
  return dir;
}

const staged = stageSources();
process.on('exit', () => {
  rmSync(staged, { recursive: true, force: true });
});

function importStaged(name: string): Promise<Record<string, never>> {
  return import(pathToFileURL(join(staged, name)).href) as Promise<Record<string, never>>;
}

const pipeline = (await importStaged('pipeline.ts')) as unknown as typeof import('../src/av/pipeline.ts');
const wechat = (await importStaged('wechat.ts')) as unknown as typeof import('../src/av/wechat.ts');
const { runPipeline, sameCapabilitySet, AV_CONFIG_DEFAULT } = pipeline;
type Facts = import('../src/av/probe.ts').Facts;
type DimFacts = import('../src/av/probe.ts').DimFacts;
type AvConfig = import('../src/av/pipeline.ts').AvConfig;

// ── 断言 ────────────────────────────────────────────────────

let passed = 0;
const failures: string[] = [];

function check(name: string, ok: boolean, detail: string): void {
  if (ok) {
    passed += 1;
    return;
  }
  failures.push(`${name}：${detail}`);
}

function eq(name: string, actual: unknown, expected: unknown): void {
  check(name, actual === expected, `期望 ${String(expected)}，实际 ${String(actual)}`);
}

// ── 事实构造 ────────────────────────────────────────────────

/** 一台"什么都正常"的桌面浏览器：安全上下文、API 齐全、麦克风与摄像头都在。 */
function okDim(at: number, over: Partial<DimFacts> = {}): DimFacts {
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
    observedAt: at,
    ...over,
  };
}

function facts(over: { voiceMsg?: Partial<DimFacts>; voiceCall?: Partial<DimFacts>; videoCall?: Partial<DimFacts> } = {},
  at = 1_700_000_000_000): Facts {
  return {
    voiceMsg: okDim(at, over.voiceMsg),
    voiceCall: okDim(at, over.voiceCall),
    videoCall: okDim(at, over.videoCall),
  };
}

function config(over: Partial<AvConfig> = {}): AvConfig {
  return { ...AV_CONFIG_DEFAULT, ...over };
}

// ── 用例组 1：单维度定码（10 级优先级）───────────────────────

{
  setUA(CHROME_UA);
  const out = runPipeline(facts(), config());
  eq('1.1 正常浏览器 voiceMsg', out.voiceMsg.reasonCode, 'ok');
  eq('1.2 正常浏览器 voiceCall', out.voiceCall.reasonCode, 'ok');
  eq('1.3 正常浏览器 videoCall', out.videoCall.reasonCode, 'ok');
  eq('1.4 ok 的 kind', out.voiceCall.kind, 'ok');
  eq('1.5 ok 不隐藏', out.voiceCall.hidden, false);
  eq('1.6 ok 无 contextDetail', out.voiceCall.contextDetail, null);
}

{
  // iOS 14.2：通话两维度 no + os_too_old，语音消息仍 ok（MediaRecorder 能用）。
  //
  // 🔴 三个维度**都**要带上 `osTooOld`：`probeA()` 是把 OS 版本当成全局事实
  // 写进三份事实里的（见 probe.ts），只给通话两维度赋 true 的话，
  // 「pipeline 把 os_too_old 用到了 voiceMsg 上」这个错误**测不出来**
  // （变异验证过：那样写，把 os_too_old 的判断改成不分维度，用例仍然全绿）。
  const out = runPipeline(
    facts({ voiceMsg: { osTooOld: true }, voiceCall: { osTooOld: true }, videoCall: { osTooOld: true } }),
    config(),
  );
  eq('2.1 iOS14.2 voiceCall', out.voiceCall.reasonCode, 'os_too_old');
  eq('2.2 iOS14.2 voiceCall kind', out.voiceCall.kind, 'no');
  eq('2.3 iOS14.2 videoCall', out.videoCall.reasonCode, 'os_too_old');
  eq('2.4 🔴 iOS14.2 voiceMsg 必须仍可用', out.voiceMsg.reasonCode, 'ok');
  eq('2.5 os_too_old 类目', out.voiceCall.category, 'env');
}

{
  // 安全上下文三态：https 但证书不受信 ≠ 浏览器不支持。
  const cert = runPipeline(facts({ voiceMsg: { secure: 'cert_untrusted' }, voiceCall: { secure: 'cert_untrusted' }, videoCall: { secure: 'cert_untrusted' } }), config());
  eq('3.1 证书不受信 → insecure_context', cert.voiceCall.reasonCode, 'insecure_context');
  eq('3.2 证书不受信 contextDetail', cert.voiceCall.contextDetail, 'cert_untrusted');
  eq('3.3 🔴 证书问题不得误报成 unsupported_api', cert.voiceCall.reasonCode === 'unsupported_api', false);
  eq('3.4 insecure_context 隐藏', cert.voiceCall.hidden, true);
  eq('3.5 insecure_context 类目', cert.voiceCall.category, 'env');

  const http = runPipeline(facts({ voiceCall: { secure: 'insecure_http' } }), config());
  eq('3.6 http → contextDetail', http.voiceCall.contextDetail, 'insecure_http');
}

{
  // API 缺失 / 协商失败 / 编码：各自的**影响范围**必须精确。
  const noPC = runPipeline(facts({ voiceCall: { hasCallApi: false }, videoCall: { hasCallApi: false } }), config());
  eq('4.1 无 RTCPeerConnection → unsupported_api', noPC.voiceCall.reasonCode, 'unsupported_api');
  eq('4.2 🔴 无 RTCPeerConnection 不影响语音消息', noPC.voiceMsg.reasonCode, 'ok');

  const noRec = runPipeline(facts({ voiceMsg: { hasRecorderApi: false } }), config());
  eq('4.3 无 MediaRecorder → voiceMsg unsupported_api', noRec.voiceMsg.reasonCode, 'unsupported_api');
  eq('4.4 🔴 无 MediaRecorder 不影响通话', noRec.voiceCall.reasonCode, 'ok');

  const neg = runPipeline(facts({ voiceCall: { negotiationFailed: true }, videoCall: { negotiationFailed: true } }), config());
  eq('4.5 createOffer 失败 → negotiation_unavailable', neg.voiceCall.reasonCode, 'negotiation_unavailable');
  eq('4.6 🔴 协商失败不影响语音消息', neg.voiceMsg.reasonCode, 'ok');

  const codec = runPipeline(facts({ voiceMsg: { codecSupported: false } }), config());
  eq('4.7 编码不支持 → voiceMsg codec_unsupported', codec.voiceMsg.reasonCode, 'codec_unsupported');
  eq('4.8 🔴 编码不支持不影响通话', codec.voiceCall.reasonCode, 'ok');
}

{
  // 设备侧：占用可重试、实证无设备、枚举为空一律乐观放行。
  const busy = runPipeline(facts({ voiceCall: { deviceBusy: true }, voiceMsg: { deviceBusy: true } }), config());
  eq('5.1 设备占用 → device_busy', busy.voiceCall.reasonCode, 'device_busy');
  eq('5.2 🔴 device_busy 是 retry 不是红禁用', busy.voiceCall.kind, 'retry');

  const noCam = runPipeline(facts({ videoCall: { videoInputs: 0, audioInputs: 2 } }), config());
  eq('5.3 有麦无摄像头 → no_cam_device', noCam.videoCall.reasonCode, 'no_cam_device');
  eq('5.4 no_cam_device 是 no', noCam.videoCall.kind, 'no');

  const emptyEnum = runPipeline(facts({ videoCall: { videoInputs: null, audioInputs: null } }), config());
  eq('5.5 🔴 枚举为空 = 未知，必须乐观放行', emptyEnum.videoCall.reasonCode, 'ok');

  const micGone = runPipeline(facts({ voiceCall: { audioInputs: 0, videoInputs: 1 } }), config());
  eq('5.6 🔴 只有视频输入不能推出"没麦克风"，乐观放行', micGone.voiceCall.reasonCode, 'ok');

  const fake = runPipeline(facts({ voiceCall: { canaryFakeSuccess: true } }), config());
  eq('5.7 canary 假成功 → canary_fake_success', fake.voiceCall.reasonCode, 'canary_fake_success');
}

// ── 用例组 2：④ 跨维度校验（degrade 合法性，PRD §9.3.2 四组）────

{
  setUA(CHROME_UA);
  // ④ 正向：摄像头被拒 + 麦克风正常 → degrade（必须保住）。
  const positive = runPipeline(facts({ videoCall: { camDenied: true } }), config());
  eq('6.1 摄像头被拒 + 麦克风正常 → perm_denied_cam', positive.videoCall.reasonCode, 'perm_denied_cam');
  eq('6.2 🔴 必须保住 degrade', positive.videoCall.kind, 'degrade');
  eq('6.3 degrade 的降级目标', positive.videoCall.degradeTo, 'audio');

  // ② 摄像头被拒 + 麦克风也被拒 → 取语音的码，no。
  const bothDenied = runPipeline(facts({ voiceCall: { micDenied: true }, videoCall: { camDenied: true } }), config());
  eq('6.4 摄像头+麦克风都被拒 → perm_denied_mic', bothDenied.videoCall.reasonCode, 'perm_denied_mic');
  eq('6.5 🔴 不得出现琥珀降级', bothDenied.videoCall.kind, 'no');
  eq('6.6 不得残留 degradeTo', bothDenied.videoCall.degradeTo, undefined);

  // ③ 摄像头被拒 + iOS 14.2 → os_too_old（②步就命中，轮不到 degrade）。
  const oldOS = runPipeline(facts({ voiceCall: { osTooOld: true }, videoCall: { camDenied: true, osTooOld: true } }), config());
  eq('6.7 摄像头被拒 + iOS14.2 → os_too_old', oldOS.videoCall.reasonCode, 'os_too_old');
  eq('6.8 且是 no', oldOS.videoCall.kind, 'no');
}

{
  // ① 摄像头被拒 + 微信 B：③ 让语音通话变成 wechat_blocked，
  //    ④ 因此取消 degrade 资格 —— 结果必须是 wechat_blocked / no。
  setUA(WECHAT_IOS_UA);
  const out = runPipeline(facts({ videoCall: { camDenied: true } }), config());
  eq('7.1 微信 B：voiceCall → wechat_blocked', out.voiceCall.reasonCode, 'wechat_blocked');
  eq('7.2 微信 B：videoCall 也是 wechat_blocked', out.videoCall.reasonCode, 'wechat_blocked');
  eq('7.3 🔴 微信 B 下不得出现琥珀降级', out.videoCall.kind, 'no');
  check('7.4 微信 B 文案含行动建议', /浏览器打开/.test(out.videoCall.text), out.videoCall.text);
  eq('7.5 微信 B：voiceMsg 也被拦', out.voiceMsg.reasonCode, 'wechat_blocked');
  setUA(CHROME_UA);
}

{
  // ③ 微信判定叠加**只**改 ok / unknown：底层更上游的码必须保留。
  setUA(WECHAT_IOS_UA);
  const oldOS = runPipeline(facts({ voiceCall: { osTooOld: true }, videoCall: { osTooOld: true } }), config());
  eq('8.1 🔴 微信 + iOS14.2 的正确答案是 os_too_old', oldOS.voiceCall.reasonCode, 'os_too_old');
  eq('8.2 不是 wechat_blocked', oldOS.voiceCall.reasonCode === 'wechat_blocked', false);

  const denied = runPipeline(facts({ voiceCall: { micDenied: true } }), config());
  eq('8.3 微信 + 麦克风被拒 → 保留 perm_denied_mic', denied.voiceCall.reasonCode, 'perm_denied_mic');
  check('8.4 文案叠加：换成微信里可行的路径', /右上角/.test(denied.voiceCall.text), denied.voiceCall.text);
  setUA(CHROME_UA);
}

{
  // 改写 A/B 常量 → 结论必须恢复（证明"只改一处即生效"）。
  const saved = { ...wechat.AV_WECHAT_BRANCH };
  setUA(WECHAT_IOS_UA);
  wechat.AV_WECHAT_BRANCH.voiceCall = 'A';
  wechat.AV_WECHAT_BRANCH.videoCall = 'A';
  wechat.AV_WECHAT_BRANCH.voiceMsg = 'A';
  const out = runPipeline(facts(), config());
  eq('9.1 常量改 A 后 voiceCall 恢复 ok', out.voiceCall.reasonCode, 'ok');
  eq('9.2 常量改 A 后 videoCall 恢复 ok', out.videoCall.reasonCode, 'ok');
  eq('9.3 常量改 A 后 voiceMsg 恢复 ok', out.voiceMsg.reasonCode, 'ok');
  Object.assign(wechat.AV_WECHAT_BRANCH, saved);
  setUA(CHROME_UA);
}

// ── 用例组 3：可重跑（这是本设计最容易被写成"一次跑完"的地方）──

{
  // 同一份输入跑两次 → 输出逐字段相等。
  // 注意措辞：这叫**幂等**，不叫纯函数 —— `runPipeline` 在 ③ 步读
  // `navigator.userAgent`，严格意义上不是纯的。它能重跑，靠的是「UA 在
  // 同一会话内是常量」，不是靠「函数不读外部状态」。这条差别写在
  // pipeline.ts 的函数 docblock 里，别在这里用「纯函数」把例外抹掉。
  const f = facts();
  const a = runPipeline(f, config());
  const b = runPipeline(f, config());
  eq('10.1 幂等：两次输出相同', sameCapabilitySet(a, b), true);

  // 不得修改入参（否则"重跑"会读到被上一次污染的 facts）。
  const before = JSON.stringify(f);
  runPipeline(f, config());
  eq('10.2 不修改入参 facts', JSON.stringify(f), before);
}

{
  // WebKit 场景：初始 ok（乐观放行）→ 首次点视频实测被拒 → 视频维度变 degrade，
  // 且**语音维度不受影响**（整条重跑，但视频的码不能污染别人）。
  const f = facts();
  const first = runPipeline(f, config());
  eq('11.1 首次渲染 videoCall 乐观 ok', first.videoCall.kind, 'ok');

  f.videoCall = { ...f.videoCall, camDenied: true, observedAt: f.videoCall.observedAt + 1 };
  const after = runPipeline(f, config());
  eq('11.2 实测被拒后 videoCall → degrade', after.videoCall.kind, 'degrade');
  eq('11.3 语音维度不受影响', after.voiceCall.kind, 'ok');
}

{
  // degrade 合法性**不能靠旧值**：先让视频拿到 degrade（当时语音 ok），
  // 再把语音改成 micDenied 并整条重跑 → 视频必须变成 no。
  const f = facts({ videoCall: { camDenied: true } });
  const step1 = runPipeline(f, config());
  eq('12.1 第一次：degrade', step1.videoCall.kind, 'degrade');

  f.voiceCall = { ...f.voiceCall, micDenied: true, observedAt: f.voiceCall.observedAt + 1 };
  const step2 = runPipeline(f, config());
  eq('12.2 🔴 重跑后必须取消 degrade', step2.videoCall.kind, 'no');
  eq('12.3 且取语音的码', step2.videoCall.reasonCode, 'perm_denied_mic');
}

{
  // ③ 必须在 ④ 之前：语音维度被微信 A/B 拦掉之后，视频的 degrade 也必须失效。
  // （如果实现成"先校验再叠加"，这里会得到一个非法的琥珀降级。）
  setUA(WECHAT_IOS_UA);
  const f = facts({ videoCall: { camDenied: true } });
  const out = runPipeline(f, config());
  eq('13.1 微信 B 下视频不得是 degrade', out.videoCall.kind === 'degrade', false);
  eq('13.2 视频取语音维度的码', out.videoCall.reasonCode, 'wechat_blocked');
  setUA(CHROME_UA);
}

// ── 用例组 4：功能开关（不是原因码）─────────────────────────

{
  const off = runPipeline(facts(), config({ video_call: false }));
  eq('14.1 开关关闭 → 隐藏', off.videoCall.hidden, true);
  eq('14.2 开关关闭文案', off.videoCall.text, '功能维护中');
  eq('14.3 🔴 开关不进原因码，仍是 unknown', off.videoCall.reasonCode, 'unknown');
  eq('14.4 其它维度不受影响', off.voiceCall.hidden, false);

  const allOff = runPipeline(facts(), config({ av: false }));
  eq('14.5 av=false 全隐藏', allOff.voiceMsg.hidden && allOff.voiceCall.hidden && allOff.videoCall.hidden, true);
  eq('14.6 av=false 不影响探测结果字段的存在', typeof allOff.voiceCall.reason, 'string');
}

// ── 用例组 5：④ 的判据是「降级目标**最终**可用」（QA 的 D6）──────
//
// 这一组守的是一个自相矛盾的组合：`voice_call=false` 时语音维度已经
// hidden（「功能维护中」），而视频维度还在说「将以语音方式接通」。
// 根因是 ④ 读的是**开关前**的语音码，而 applySwitches 在 ④ 之后才跑。
//
// 15.6 / 15.7 是反向守护：改 ④ 时最容易犯的两种过头都在这两条上 ——
// 「一律取消降级」和「语音关了就把视频也关掉」。

{
  const scoped = runPipeline(facts({ videoCall: { camDenied: true } }), config({ voice_call: false }));
  eq('15.1 语音开关关闭 → 视频不得是 degrade', scoped.videoCall.kind === 'degrade', false);
  eq('15.2 与语音维度一致：也不渲染', scoped.videoCall.hidden, true);
  eq('15.3 不自造句子，沿用「功能维护中」', scoped.videoCall.text, '功能维护中');
  eq('15.4 对照：语音维度自己也是 hidden', scoped.voiceCall.hidden, true);
  eq('15.5 不得再声称要降级', scoped.videoCall.degradeTo, undefined);

  // 反向守护一：语音可用时必须**保留** degrade —— 否则「摄像头被拒仍能通话」
  // 这条产品行为会被悄悄砍掉（PRD §9.3.2 第 3 组）。
  const normal = runPipeline(facts({ videoCall: { camDenied: true } }), config());
  eq('15.6 语音可用时 degrade 必须保留', normal.videoCall.kind, 'degrade');

  // 反向守护二：摄像头正常时语音开关关不关都与视频无关 —— 视频通话不需要
  // 「语音通话」这个功能，它需要的是麦克风。只有**要降级**时才受牵连。
  const camOk = runPipeline(facts(), config({ voice_call: false }));
  eq('15.7 摄像头正常 + 语音关闭 → 视频不受牵连', camOk.videoCall.kind, 'ok');
}

// ── 用例组 6：probeCodec 的两个「不知道」必须同向（P1）──────────
//
// 这一格守的是形状而不是行为：`isTypeSupported` **不存在** 与 **抛异常**
// 是同一份不确定性（我们不知道这个内核支持什么），必须给同一个答案。
// 曾经的写法是一个乐观一个致命，而 `false` 一路走到 `codec_unsupported` ——
// 那是**终态、不重试**，用一次无证据的判断永久关掉语音消息。
//
// `probeCodec` 读 `window.MediaRecorder`，所以这里临时造一个假 window，
// 用完删掉（本组在文件末尾，不会影响前面的用例）。
{
  const probe = (await importStaged('probe.ts')) as unknown as typeof import('../src/av/probe.ts');
  const g = globalThis as unknown as { window?: unknown };

  // 1 极老实现：根本没有 isTypeSupported。
  g.window = { MediaRecorder: function FakeMR() {} };
  eq('16.1 缺 isTypeSupported → 乐观放行', probe.probeCodec(), true);

  // 2 有 isTypeSupported 但抛异常 —— 认知状态与 1 完全相同。
  g.window = {
    MediaRecorder: Object.assign(function FakeMR() {}, {
      isTypeSupported() { throw new Error('NotSupportedError'); },
    }),
  };
  eq('16.2 抛异常 → 必须同向乐观（不能终态关功能）', probe.probeCodec(), true);

  // 3 明确回答「都不支持」—— 这才是真结论，必须是 false。
  g.window = {
    MediaRecorder: Object.assign(function FakeMR() {}, { isTypeSupported: (): boolean => false }),
  };
  eq('16.3 明确的 false 仍是 false', probe.probeCodec(), false);

  // 4 Safari：只出 audio/mp4。
  g.window = {
    MediaRecorder: Object.assign(function FakeMR() {}, {
      isTypeSupported: (t: string): boolean => t === 'audio/mp4',
    }),
  };
  eq('16.4 只支持 audio/mp4（Safari）→ true', probe.probeCodec(), true);

  delete g.window;
}

// ── 结果 ────────────────────────────────────────────────────

if (failures.length > 0) {
  console.error(`av-pipeline 自测失败 ${failures.length} 条 / 共 ${passed + failures.length} 条：`);
  for (const f of failures) console.error('  · ' + f);
  process.exit(1);
}
console.log(`av-pipeline 自测通过：${passed} 条断言`);
