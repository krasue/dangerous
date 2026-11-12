/**
 * 语音消息录制（PRD §6.1 P0-03 / ARCH-AV §4.1 `recorder.ts`）。
 *
 * 三件事必须在这里兜住，别指望调用方：
 *   1. **MIME 运行时探测**：Safari 只出 `audio/mp4`，Chromium 系出
 *      `audio/webm;codecs=opus`。写死任一种都会让另一半平台「上传成功但播放不了」。
 *      两种都不支持 → 抛可读错误，UI 降级为纯文字（`codec_unsupported`）。
 *   2. **60s 上限 + 58s 起提示**：上限是产品约束（PRD），提示是给用户的收尾时间。
 *   3. **切后台丢弃**：移动端切后台会掐断麦克风，录出来的是残片。宁可丢弃并
 *      明确告知，也不要发一条 3 秒的残音让用户以为自己没说话。
 *
 * 🔴 录制**必须**走 `canaryMic` / `acquireMic` 之外的第三条路径吗？不需要 ——
 * 它复用 `acquireMic()` 拿流（语音消息与通话的采音需求相同），但录制结束后
 * 通过 `releaseMedia()` 释放：这里借用同一个出口，避免出现第二个 `track.stop()`。
 */
import { toApiError, uploadXHR } from '../api';
import { acquireMic, MediaError, newMediaSession, pickAudioMime, releaseMedia } from './media';
import type { MediaSession } from './media';

/** 60 秒上限（PRD 硬约束：超过就自动停并发出去，不是弹窗让用户决定）。 */
export const VOICE_MAX_MS = 60_000;
/** 58 秒起提示剩余秒数。 */
export const VOICE_WARN_MS = 58_000;


function recorderSupported(mime: string): boolean {
  if (typeof window === 'undefined' || typeof window.MediaRecorder === 'undefined') return false;
  const MR = window.MediaRecorder;
  if (typeof MR.isTypeSupported !== 'function') return true;
  try {
    return MR.isTypeSupported(mime);
  } catch {
    return false;
  }
}

export interface VoiceClip {
  blob: Blob;
  mime: string;
  /** 客户端测得的时长（服务端只做范围校验，是权威之外的参考值）。 */
  durationMs: number;
}

/** 录制失败的可读原因（UI 据此决定文案；不要靠 message 字符串匹配）。 */
export type VoiceRecordError = 'codec_unsupported' | 'perm_denied_mic' | 'no_mic_device' | 'device_busy' | 'unknown';

export class VoiceRecorderError extends Error {
  code: VoiceRecordError;
  constructor(code: VoiceRecordError, message: string) {
    super(message);
    this.name = 'VoiceRecorderError';
    this.code = code;
  }
}

/**
 * 一次录音的句柄。
 *
 * 生命周期：`start()` → (`cancel()` | `stop()`)，两个出口都会停流并释放媒体。
 * **切后台也会自动 cancel()**（见 `onBackground`）。
 */
export class VoiceRecorder {
  private session: MediaSession = newMediaSession();
  private rec: MediaRecorder | null = null;
  private chunks: BlobPart[] = [];
  private startedAt = 0;
  private mime = '';
  private tick: number | undefined;
  private warnFired = false;
  private cancelled = false;
  private stopResolve: ((clip: VoiceClip | null) => void) | null = null;

  /** 每 100ms 回调一次已录时长，以及是否进入 58s 提示区。 */
  onProgress: ((elapsedMs: number, warn: boolean) => void) | null = null;
  /** 切后台导致丢弃时回调（UI 需要明确告知，不能静默）。 */
  onDiscarded: ((why: 'background' | 'error') => void) | null = null;
  /**
   * **录满 60 秒自动收尾**时拿到音频（PRD §6.1 P0-03：不是弹窗问用户，是直接发）。
   *
   * 🔴 必须有这个出口，不能只靠 `stop()` 的返回值：60s 到点是**录制器自己**
   * 发现并停的，那次 `stop()` 没有任何调用方 await，clip 会在 `finish()` 里
   * 被造出来又丢掉 —— 丢掉的恰好是**最长、最想发**的那一条。
   * 调用方（`VoiceRecorderBar`）把它接到自己的 `onRecorded` 上即可。
   *
   * ⚠️ **这条路径没有自测覆盖**，而且是故意的：它依赖浏览器 `MediaRecorder`
   * 的真实计时与 `ondataavailable` 时序，而 `scripts/*.selftest.ts` 跑在 Node 里
   * （没有 MediaRecorder、没有麦克风）。`test:av` 的 361 条**不包含**这条路径 ——
   * 别因为全绿就以为它被测过。验证方式只有一种：在真机上按住说到 60 秒不松手，
   * 看语音有没有自己发出去。
   */
  onAutoStop: ((clip: VoiceClip | null) => void) | null = null;

  /** 开始录制。失败抛 `VoiceRecorderError`（调用方负责提示，且**不**要发任何请求）。 */
  async start(): Promise<void> {
    const mime = pickAudioMime(recorderSupported);
    if (!mime) {
      throw new VoiceRecorderError('codec_unsupported', '当前浏览器不支持可用的录音格式，只能发文字');
    }
    this.mime = mime;
    this.chunks = [];
    this.cancelled = false;
    this.warnFired = false;

    try {
      await acquireMic(this.session);
    } catch (err) {
      releaseMedia(this.session, 'voice-start-failed');
      const code: VoiceRecordError = err instanceof MediaError ? (err.code as VoiceRecordError) : 'unknown';
      throw new VoiceRecorderError(code, err instanceof Error ? err.message : '麦克风不可用');
    }

    const stream = this.session.mic;
    if (!stream) {
      releaseMedia(this.session, 'voice-no-stream');
      throw new VoiceRecorderError('unknown', '没有拿到麦克风流');
    }

    try {
      this.rec = new window.MediaRecorder(stream, { mimeType: mime });
    } catch {
      releaseMedia(this.session, 'voice-recorder-ctor');
      throw new VoiceRecorderError('codec_unsupported', '无法创建录音器');
    }

    this.rec.ondataavailable = (ev) => {
      if (ev.data && ev.data.size > 0) this.chunks.push(ev.data);
    };
    // MediaRecorder 是**异步** stop：`onstop` 触发时 buffer 才齐。
    this.rec.onstop = () => this.handleStopped();
    this.rec.onerror = () => {
      this.cancelled = true;
      this.onDiscarded?.('error');
      this.finish(null);
    };

    // 每 100ms 一片：太碎会增加开销，太粗会让「松手后等 1 秒才出结果」。
    this.rec.start(100);
    this.startedAt = Date.now();
    this.tick = window.setInterval(() => {
      const ms = this.elapsedMs();
      if (!this.warnFired && ms >= VOICE_WARN_MS) this.warnFired = true;
      this.onProgress?.(ms, this.warnFired);
      // 60s 到点自动停**并发出去**（不是弹窗问用户）—— 上限是产品约束，不是建议。
      //
      // 🔴 先 `clearInterval` 再 `stop()`：`stop()` 的收尾是异步的（等 `onstop`），
      // 这中间还会跑过至少一个 tick，第二个 `stop()` 会把 `stopResolve` 覆盖掉，
      // 于是第一个 promise **永不 resolve** —— 越界自动发送立刻退化成「静默丢音频」。
      if (ms >= VOICE_MAX_MS) {
        if (this.tick !== undefined) {
          window.clearInterval(this.tick);
          this.tick = undefined;
        }
        void this.stop().then((clip) => this.onAutoStop?.(clip));
      }
    }, 100);

    // 切后台丢弃：移动端切后台会掐麦克风，录出来的是残片。
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', this.onBackground);
    }
  }

  private onBackground = (): void => {
    if (typeof document !== 'undefined' && document.visibilityState === 'hidden' && this.rec) {
      this.cancel();
      this.onDiscarded?.('background');
    }
  };

  elapsedMs(): number {
    if (!this.startedAt) return 0;
    return Math.min(Date.now() - this.startedAt, VOICE_MAX_MS);
  }

  /** 结束并取回音频。取消过 / 空音频 → `null`。 */
  stop(): Promise<VoiceClip | null> {
    if (!this.rec) return Promise.resolve(null);
    return new Promise<VoiceClip | null>((resolve) => {
      this.stopResolve = resolve;
      try {
        this.rec?.requestData();
        this.rec?.stop();
      } catch {
        this.finish(null);
      }
    }).then((clip) => clip);
  }

  /** 取消：**不产生任何上传请求**（上滑取消的验收就靠这条）。 */
  cancel(): void {
    this.cancelled = true;
    try {
      this.rec?.stop();
    } catch {
      /* 已经停了 */
    }
    this.finish(null);
  }

  /** 收尾：停流、清定时器、解绑监听。幂等。 */
  private finish(clip: VoiceClip | null): void {
    if (this.tick !== undefined) {
      window.clearInterval(this.tick);
      this.tick = undefined;
    }
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', this.onBackground);
    }
    const rec = this.rec;
    this.rec = null;
    if (rec) {
      rec.ondataavailable = null;
      rec.onerror = null;
    }

    let out = clip;
    if (!this.cancelled && out === null && this.chunks.length > 0) {
      const blob = new Blob(this.chunks, { type: this.mime });
      out = { blob, mime: this.mime, durationMs: this.elapsedMs() };
    }
    this.chunks = [];
    // 🔴 唯一出口：录音结束（成功、取消、切后台、出错）都必须经过它。
    releaseMedia(this.session, 'voice-finish');
    this.startedAt = 0;
    const resolve = this.stopResolve;
    this.stopResolve = null;
    if (resolve) resolve(out);
  }

  /** `MediaRecorder.stop()` 之后由浏览器异步触发 —— 在这里把 buffer 交出去。 */
  private handleStopped(): void {
    this.finish(null);
  }
}

/** 上传一条语音，返回 blob_id（服务端复用图片密文管线，播放走 `/images/{blob_id}`）。 */
export interface UploadVoiceResult {
  blobId: string;
  mime: string;
  byteSize: number;
  expiresAt: string;
}

export async function uploadVoice(
  clip: VoiceClip,
  target: { conversationType: 'direct' | 'room'; peerId?: number; roomId?: number },
  onProgress?: (ratio: number) => void,
): Promise<UploadVoiceResult> {
  const form = new FormData();
  // 文件名只是给服务端嗅探用的：真实容器由服务端按魔数判定，不信这个名字。
  const name = clip.mime.indexOf('mp4') >= 0 ? 'voice.m4a' : 'voice.webm';
  form.append('file', clip.blob, name);
  form.append('conversation_type', target.conversationType);
  if (target.conversationType === 'direct' && target.peerId) form.append('peer_id', String(target.peerId));
  if (target.conversationType === 'room' && target.roomId) form.append('room_id', String(target.roomId));
  form.append('duration_ms', String(Math.max(1, Math.round(clip.durationMs))));

  const res = await uploadXHR(
    '/voices',
    form,
    onProgress
      ? (p) => {
          onProgress(p.total > 0 ? p.loaded / p.total : 0);
        }
      : undefined,
  );
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { blob_id: string; mime: string; byte_size: number; expires_at: string };
  return {
    blobId: body.blob_id,
    mime: body.mime || clip.mime,
    byteSize: typeof body.byte_size === 'number' ? body.byte_size : clip.blob.size,
    expiresAt: body.expires_at || '',
  };
}
