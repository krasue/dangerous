/**
 * 语音消息气泡（ARCH-AV §4.1 `VoiceMessage.tsx`）。
 *
 * 形态按 PRD §8.3：宽度随时长增长、波形分段点亮、`N″`、未播红点、
 * 过期灰块「语音已过期」（复用 `ImageMessage` 的过期视觉语言）。
 *
 * 🔴 它**不**自己放音：播放的唯一入口是 `voicePlayer`（全站单例），
 * 否则「连点三条只有一条在播」这条验收就只能靠调用方自觉。
 */
import { useEffect, useState } from 'react';
import { voicePlayer } from './player';
import type { PlayerState } from './player';

// ── 语音气泡几何开始（本段是纯 TS，web/scripts/av-voice.selftest.ts 会原样抽取它来测） ──

/** 气泡最短宽度（px）：比它短的话，`0.6″` 会和波形挤在一起。 */
const BUBBLE_MIN_W = 80;
/** 最长宽度：再长就吃掉了整行，看不出"这是一条语音"的形态。 */
const BUBBLE_MAX_W = 200;
/** 时长映射上限（秒）：超过 60s 不再增长（服务端本来也只有 60s 上限）。 */
const BUBBLE_FULL_S = 60;

/** 时长 → 气泡宽度：`80 + min(d,60)/60*120`，上限 200。 */
export function voiceBubbleWidth(durationMs: number): number {
  const d = typeof durationMs === 'number' && isFinite(durationMs) && durationMs > 0 ? durationMs : 0;
  const sec = Math.min(d / 1000, BUBBLE_FULL_S);
  const w = BUBBLE_MIN_W + (sec / BUBBLE_FULL_S) * (BUBBLE_MAX_W - BUBBLE_MIN_W);
  return Math.round(Math.max(BUBBLE_MIN_W, Math.min(w, BUBBLE_MAX_W)));
}

/** 时长文案：`12″`。不足 1 秒按 1 秒显示（0″ 会让人以为录失败了）。 */
export function formatVoiceDuration(durationMs: number): string {
  const d = typeof durationMs === 'number' && isFinite(durationMs) ? durationMs : 0;
  const sec = Math.max(1, Math.round(d / 1000));
  return `${sec}″`;
}

/**
 * 波形高度（0.25–1 之间，共 `bars` 根）。
 *
 * 用 blob_id 做**确定性**伪随机：同一台设备上每次渲染波纹一致（否则滚动
 * 一遍就换一个样子，用户会以为内容变了），但不同语音看起来不一样。
 * 不用 `Math.random()`，也不用任何加密 API（`crypto.randomUUID` 在这类老内核上不存在）。
 */
export function voiceWaveform(blobId: string, bars: number = 18): number[] {
  const n = Math.max(4, Math.min(bars, 40));
  let seed = 0;
  for (let i = 0; i < blobId.length; i += 1) {
    seed = (seed * 31 + blobId.charCodeAt(i)) >>> 0;
  }
  const out: number[] = [];
  for (let i = 0; i < n; i += 1) {
    seed = (seed * 1103515245 + 12345) >>> 0;
    // 取中间位，避免低位周期性太明显（同一段里出现重复的锯齿）。
    const r = ((seed >>> 8) % 1000) / 1000;
    out.push(0.25 + r * 0.75);
  }
  return out;
}

// ── 语音气泡几何结束 ──

export interface VoiceMessageProps {
  blobId: string;
  /** 消息自带的时长（服务端字段）。播放后以音频真实时长为准。 */
  durationMs: number;
  /** 我方发出的气泡（右对齐，配色不同）。 */
  mine?: boolean;
  /** 是否已播过（未播显示红点）。 */
  played?: boolean;
  onPlayed?: () => void;
}

export function VoiceMessage({ blobId, durationMs, mine, played, onPlayed }: VoiceMessageProps) {
  const [pstate, setPstate] = useState<PlayerState>(() => voicePlayer.get());
  const [localPlayed, setLocalPlayed] = useState(() => !!played);

  useEffect(() => voicePlayer.subscribe(setPstate), []);

  const active = pstate.blobId === blobId;
  const playing = active && pstate.playing;
  const effectiveDuration = active && pstate.durationMs > 0 ? pstate.durationMs : durationMs;
  const progress = active && effectiveDuration > 0 ? Math.min(1, pstate.positionMs / effectiveDuration) : 0;
  const expired = active && pstate.expired;

  const width = voiceBubbleWidth(effectiveDuration);
  const bars = voiceWaveform(blobId, 18);
  const lit = Math.round(bars.length * progress);

  if (expired) {
    return (
      <div className="av-voice av-voice-expired" style={{ width: `${width}px` }} title="语音已过期">
        <span className="av-voice-expired-text">语音已过期</span>
      </div>
    );
  }

  return (
    <button
      type="button"
      className={`av-voice${mine ? ' av-voice-mine' : ''}${playing ? ' is-playing' : ''}`}
      style={{ width: `${width}px` }}
      aria-label={playing ? '暂停语音' : '播放语音'}
      onClick={() => {
        void voicePlayer.play(blobId, durationMs);
        if (!localPlayed) {
          setLocalPlayed(true);
          onPlayed?.();
        }
      }}
    >
      <span className="av-voice-icon" aria-hidden="true">
        {playing ? '❚❚' : '▶'}
      </span>
      <span className="av-voice-wave" aria-hidden="true">
        {bars.map((h, i) => (
          <i
            key={i}
            className={i < lit ? 'on' : ''}
            style={{ height: `${Math.round(h * 100)}%` }}
          />
        ))}
      </span>
      <span className="av-voice-dur">{formatVoiceDuration(effectiveDuration)}</span>
      {!localPlayed && !playing ? <i className="av-voice-dot" aria-label="未播放" /> : null}
    </button>
  );
}
