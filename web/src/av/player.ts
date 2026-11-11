/**
 * 语音播放的单例（ARCH-AV §4.1 `player.ts`）。
 *
 * 🔴 存在的唯一理由：**任何时刻只有一条在播**。验收标准是「连点三条 →
 * 任何时刻只有一条在播」，而这不是靠调用方自觉 —— 全站只有一个 `<audio>`
 * 元素，`play()` 里先 `pause()` 掉上一条，物理上不可能重叠。
 *
 * 第二个责任是**过期降级**：`/images/{blob_id}` 过了 TTL 会 410，
 * 这时必须明确告诉用户「语音已过期」，而不是一直转圈或静默失败。
 */
import { apiBlob, ApiError } from '../api';

export interface PlayerState {
  blobId: string | null;
  playing: boolean;
  positionMs: number;
  durationMs: number;
  /** 拉取失败（含 410 过期）。UI 据此显示占位而不是播放按钮。 */
  error: boolean;
  /** 410：已过期（与「网络失败」分开，文案不同）。 */
  expired: boolean;
}

const IDLE: PlayerState = {
  blobId: null,
  playing: false,
  positionMs: 0,
  durationMs: 0,
  error: false,
  expired: false,
};

/** objectURL 缓存上限：语音单条几十 KB，留 24 条足够一屏来回翻。 */
const MAX_CACHED = 24;

class VoicePlayer {
  private audio: HTMLAudioElement | null = null;
  private state: PlayerState = { ...IDLE };
  private listeners = new Set<(s: PlayerState) => void>();
  private urls = new Map<string, string>();
  private inflight = new Map<string, Promise<string>>();
  private raf: number | undefined;

  get(): PlayerState {
    return this.state;
  }

  subscribe(fn: (s: PlayerState) => void): () => void {
    this.listeners.add(fn);
    return () => {
      this.listeners.delete(fn);
    };
  }

  private emit(patch: Partial<PlayerState>): void {
    this.state = { ...this.state, ...patch };
    for (const fn of this.listeners) fn(this.state);
  }

  private element(): HTMLAudioElement {
    if (this.audio) return this.audio;
    const a = new Audio();
    a.preload = 'metadata';
    a.addEventListener('ended', () => {
      this.stopRaf();
      this.emit({ playing: false, positionMs: 0 });
    });
    a.addEventListener('error', () => {
      this.stopRaf();
      this.emit({ playing: false, error: true });
    });
    this.audio = a;
    return a;
  }

  private loadUrl(blobId: string): Promise<string> {
    const cached = this.urls.get(blobId);
    if (cached) return Promise.resolve(cached);
    const running = this.inflight.get(blobId);
    if (running) return running;
    const task = apiBlob(`/images/${blobId}`)
      .then((blob) => {
        const url = URL.createObjectURL(blob);
        this.remember(blobId, url);
        return url;
      })
      .finally(() => {
        this.inflight.delete(blobId);
      });
    this.inflight.set(blobId, task);
    return task;
  }

  private remember(blobId: string, url: string): void {
    this.urls.set(blobId, url);
    while (this.urls.size > MAX_CACHED) {
      const oldest = this.urls.keys().next().value;
      if (oldest === undefined) break;
      const stale = this.urls.get(oldest);
      this.urls.delete(oldest);
      if (stale) URL.revokeObjectURL(stale);
    }
  }

  /**
   * 播一条。同一条正在播 → 暂停（点击切换）。
   *
   * 先把上一条 `pause()` 掉再换 `src`：只换 src 在某些安卓 WebView 上
   * 会留一个幽灵音频继续出声（两条声音叠在一起，用户会以为软件疯了）。
   */
  async play(blobId: string, fallbackDurationMs: number = 0): Promise<void> {
    const a = this.element();
    if (this.state.blobId === blobId && this.state.playing) {
      this.pause();
      return;
    }
    a.pause();
    this.stopRaf();
    this.emit({
      blobId,
      playing: false,
      positionMs: 0,
      durationMs: fallbackDurationMs,
      error: false,
      expired: false,
    });

    let url: string;
    try {
      url = await this.loadUrl(blobId);
    } catch (err) {
      const expired = err instanceof ApiError && (err.code === 'gone' || err.code === 'not_found');
      this.emit({ error: true, expired });
      return;
    }

    // 拉取期间用户可能又点了别的：以最后一次点击为准。
    if (this.state.blobId !== blobId) return;

    a.src = url;
    try {
      await a.play();
    } catch {
      // 自动播放策略 / 解码失败：明确落到 error，别让按钮一直显示"播放中"。
      this.emit({ playing: false, error: true });
      return;
    }
    this.emit({ playing: true, durationMs: this.durationOf(a) || fallbackDurationMs });
    this.startRaf();
  }

  private durationOf(a: HTMLAudioElement): number {
    const d = a.duration;
    return typeof d === 'number' && isFinite(d) && d > 0 ? Math.round(d * 1000) : 0;
  }

  pause(): void {
    this.audio?.pause();
    this.stopRaf();
    this.emit({ playing: false });
  }

  /** 停止并回到开头（切会话 / 离开页面时调）。 */
  stop(): void {
    if (this.audio) {
      this.audio.pause();
      this.audio.removeAttribute('src');
      this.audio.load();
    }
    this.stopRaf();
    this.emit({ blobId: null, playing: false, positionMs: 0, durationMs: 0, error: false, expired: false });
  }

  private startRaf(): void {
    this.stopRaf();
    // 用 rAF 而不是 setInterval：后台标签页 rAF 会自动停，不白烧 CPU。
    const step = () => {
      const a = this.audio;
      if (!a) return;
      const pos = Math.round((a.currentTime || 0) * 1000);
      if (pos !== this.state.positionMs) this.emit({ positionMs: pos });
      if (!a.paused && !a.ended) this.raf = window.requestAnimationFrame(step);
    };
    this.raf = window.requestAnimationFrame(step);
  }

  private stopRaf(): void {
    if (this.raf !== undefined) {
      window.cancelAnimationFrame(this.raf);
      this.raf = undefined;
    }
  }
}

/** 全站唯一实例。 */
export const voicePlayer = new VoicePlayer();
