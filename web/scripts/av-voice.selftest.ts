// 语音消息的纯逻辑自测（气泡几何 + 容器探测）：零依赖、不进 vite build。
//
// 被测对象是**真源码**：
//   · `web/src/av/VoiceMessage.tsx` 里「语音气泡几何开始 … 结束」之间那段纯 TS
//     （`.tsx` 里没法被 Node 直接 import，所以按既有的 article-blocks 做法原样抽出来）；
//   · `web/src/av/media.ts::pickAudioMime`（容器优先级）。
//
// 为什么这两件必须钉：容器优先级写错只有特定机型「发不出语音」；
// 气泡宽度写错则会让 3 秒和 60 秒看起来一样长（PRD 的验收就是拿这两条比的）。
//
// 跑法（Node ≥ 22.6）：
//   node --experimental-strip-types web/scripts/av-voice.selftest.ts

import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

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

// ── 铺源码 ──────────────────────────────────────────────────
const SRC = new URL('../src/av/', import.meta.url);
const staged = mkdtempSync(join(tmpdir(), 'av-voice-'));
process.on('exit', () => {
  rmSync(staged, { recursive: true, force: true });
});

// 1) media.ts（无内部依赖，但统一走扩展名改写以防将来加了 import）
writeFileSync(
  join(staged, 'media.ts'),
  readFileSync(new URL('media.ts', SRC), 'utf8').replace(/from '(\.\/[A-Za-z0-9_-]+)'/g, "from '$1.ts'"),
);

// 2) VoiceMessage.tsx 里的纯 TS 块
const vmSrc = readFileSync(new URL('VoiceMessage.tsx', SRC), 'utf8');
const START = '// ── 语音气泡几何开始';
const END = '// ── 语音气泡几何结束';
const from = vmSrc.indexOf(START);
const to = vmSrc.indexOf(END);
if (from < 0 || to <= from) {
  console.error('在 VoiceMessage.tsx 里找不到「语音气泡几何开始/结束」两个锚点，自测无法运行。');
  process.exit(1);
}
const geometry = vmSrc.slice(from, to);
writeFileSync(join(staged, 'voiceGeometry.ts'), geometry);

const media = (await import(pathToFileURL(join(staged, 'media.ts')).href)) as unknown as typeof import(
  '../src/av/media.ts'
);
const geo = (await import(pathToFileURL(join(staged, 'voiceGeometry.ts')).href)) as unknown as {
  voiceBubbleWidth: (d: number) => number;
  formatVoiceDuration: (d: number) => string;
  voiceWaveform: (id: string, bars?: number) => number[];
};

const { pickAudioMime } = media;
const { voiceBubbleWidth, formatVoiceDuration, voiceWaveform } = geo;

// ── 1. 容器探测的优先级 ────────────────────────────────────
{
  eq('1.1 全支持时选 webm/opus（体积最小）', pickAudioMime(() => true), 'audio/webm;codecs=opus');
  eq(
    '1.2 没有 opus 但支持裸 webm',
    pickAudioMime((m) => m !== 'audio/webm;codecs=opus'),
    'audio/webm',
  );
  eq(
    '1.3 iOS 只支持 mp4 时选 mp4',
    pickAudioMime((m) => m === 'audio/mp4'),
    'audio/mp4',
  );
  eq('1.4 一个都不支持 → null（codec_unsupported）', pickAudioMime(() => false), null);
  // 反例：写死 webm 的实现会在 iOS 上返回 webm（而 iOS 根本录不出来）。
  check(
    '1.5 🔴 不许写死 webm',
    pickAudioMime((m) => m === 'audio/mp4') !== 'audio/webm;codecs=opus',
    '仅支持 mp4 的环境拿到了 webm —— 这台机器会"上传成功但播放不了"',
  );
}

// ── 2. 气泡宽度 ────────────────────────────────────────────
{
  eq('2.1 0ms → 最短 80', voiceBubbleWidth(0), 80);
  eq('2.2 负数按 0 处理', voiceBubbleWidth(-100), 80);
  eq('2.3 60s → 上限 200', voiceBubbleWidth(60_000), 200);
  eq('2.4 超过 60s 不再增长', voiceBubbleWidth(120_000), 200);
  check('2.5 10s 明显宽于 3s', voiceBubbleWidth(10_000) - voiceBubbleWidth(3_000) >= 14,
    `10s=${voiceBubbleWidth(10_000)} 3s=${voiceBubbleWidth(3_000)}`);
  check('2.6 1s 在 80–200 之间', voiceBubbleWidth(1_000) > 80 && voiceBubbleWidth(1_000) <= 200,
    String(voiceBubbleWidth(1_000)));
  // 单调：时长增加宽度不减小（映射写反了就靠这条抓）。
  let mono = true;
  let prev = 0;
  for (let ms = 0; ms <= 60_000; ms += 1_000) {
    const w = voiceBubbleWidth(ms);
    if (w < prev) mono = false;
    prev = w;
  }
  check('2.7 宽度随时长单调不减', mono, '映射不是单调的');
}

// ── 3. 时长文案 ────────────────────────────────────────────
{
  eq('3.1 0ms 显示 1″（不是 0″）', formatVoiceDuration(0), '1″');
  eq('3.2 10.4s → 10″', formatVoiceDuration(10_400), '10″');
  eq('3.3 59.6s → 60″', formatVoiceDuration(59_600), '60″');
  eq('3.4 NaN 也显示 1″', formatVoiceDuration(NaN), '1″');
}

// ── 4. 波形 ────────────────────────────────────────────────
{
  const a = voiceWaveform('blob_aaa');
  const b = voiceWaveform('blob_aaa');
  const c = voiceWaveform('blob_bbb');
  eq('4.1 同一 blob_id 波形稳定（滚动重渲染不换样子）', a.join(','), b.join(','));
  check('4.2 不同 blob_id 波形不同', a.join(',') !== c.join(','), '两条语音的波形一样');
  eq('4.3 默认 18 根', a.length, 18);
  check('4.4 高度都在 0.25–1 之间', a.every((h) => h >= 0.25 && h <= 1), a.join(','));
  eq('4.5 根数有下限', voiceWaveform('x', 1).length, 4);
  eq('4.6 根数有上限', voiceWaveform('x', 999).length, 40);
}

// ── 结果 ────────────────────────────────────────────────────
if (failures.length > 0) {
  console.error(`av-voice 自测失败 ${failures.length} 条 / 共 ${passed + failures.length} 条：`);
  for (const f of failures) console.error('  · ' + f);
  process.exit(1);
}
console.log(`av-voice 自测通过：${passed} 条断言`);
