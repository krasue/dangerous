/**
 * 能力的**唯一入口**（ARCH-AV §2.8.4）。
 *
 * 五个必须做到的点（每一条都对应一次真实的返工）：
 *  1. `Facts` 是可写的 `FactsStore`，不是组件的 `useState` 初值；
 *  2. 三个重跑触发点：挂载 `probeA` / `probeB` 回来 / 首次点视频实测失败；
 *     每个触发点都**整条重跑** ②→③→④，不许只改视频维度（否则 ④ 会拿旧语音结论
 *     校验，产出非法 `degrade`）；
 *  3. 入口按钮与探测页订阅**同一份输出**，不允许各算一遍；
 *  4. 事实带 `observedAt`，旧结果不覆盖新结论；
 *  5. 输出逐字段相等时跳过 setState，不做无意义重渲染。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { FactsStore, probeA, probeB, probeDevices, probeNegotiation } from './probe';
import type { DimFacts, Facts } from './probe';
import { AV_CONFIG_DEFAULT, runPipeline, sameCapabilitySet } from './pipeline';
import type { AvCapabilitySet, AvConfig } from './pipeline';
import { getAvConfig } from './signal';
import type { AvConfigResponse } from './signal';

// ── 按 origin 的本地缓存（sessionStorage）─────────────────────
//
// 🔴 必须按 `location.origin` 分键：D11 的结论是「不同 origin 的能力结论
// 不可复用」——同一个手机在 http:// 与 https:// 下 isSecureContext 就不同，
// 复用会让「换了域名之后按钮还是灰的」，而且用户清不掉。

const CANARY_TTL_MS = 24 * 60 * 60 * 1000;
const VIDEO_PROBE_TTL_MS = 24 * 60 * 60 * 1000;

interface CanaryCache {
  at: number;
  micDenied: boolean;
  noMicDevice: boolean;
  deviceBusy: boolean;
  canaryFakeSuccess: boolean;
}

interface VideoProbeCache {
  at: number;
  camDenied: boolean;
}

function originKey(): string {
  if (typeof location === 'undefined') return 'unknown';
  return location.origin || 'unknown';
}

function canaryKey(): string {
  return `dangerous.av.canary.${originKey()}`;
}

function videoProbeKey(): string {
  return `dangerous.av.videoprobe.${originKey()}`;
}

function readJson<T>(key: string): T | null {
  try {
    const raw = sessionStorage.getItem(key);
    if (!raw) return null;
    return JSON.parse(raw) as T;
  } catch {
    // 隐私模式 / 存储被禁 → 当作没有缓存。**绝不**让缓存层抛出去打断能力判定。
    return null;
  }
}

function writeJson(key: string, value: unknown): void {
  try {
    sessionStorage.setItem(key, JSON.stringify(value));
  } catch {
    /* 同上：存不下就算了，能力判定不依赖缓存 */
  }
}

function loadCanary(): CanaryCache | null {
  const c = readJson<CanaryCache>(canaryKey());
  if (!c || typeof c.at !== 'number') return null;
  if (Date.now() - c.at > CANARY_TTL_MS) return null;
  return c;
}

function loadVideoProbe(): VideoProbeCache | null {
  const c = readJson<VideoProbeCache>(videoProbeKey());
  if (!c || typeof c.at !== 'number') return null;
  if (Date.now() - c.at > VIDEO_PROBE_TTL_MS) return null;
  return c;
}

/**
 * 把「上次实测的摄像头被拒」写成视频维度的初始事实。
 *
 * 🔴 只缓存 `camDenied`（它映射成 `degrade`，**始终可点**，点了会重新实测），
 * **不**缓存 `no_cam_device`：那会映射成红色禁用，等于「因为上次枚举到 0 个摄像头
 * 就永久禁用视频」——而枚举为空 ≠ 设备不存在（iOS 未授权时就是空表）。
 */
function seedVideoProbe(facts: Facts, now: number): void {
  const c = loadVideoProbe();
  if (!c) return;
  facts.videoCall = { ...facts.videoCall, camDenied: c.camDenied, observedAt: Math.min(c.at, now) };
}

function toAvConfig(r: AvConfigResponse): AvConfig {
  return {
    av: r.av,
    voice_msg: r.voice_msg,
    voice_call: r.voice_call,
    video_call: r.video_call,
    relay: r.relay,
    cross_node: r.cross_node,
    ring_timeout_ms: r.ring_timeout_ms,
  };
}

/** `useAvCapability()` 的返回值：就是 `AvCapabilitySet`，外加两个实测入口。 */
export interface AvCapabilityHandle extends AvCapabilitySet {
  /** 当前事实快照（探测页展示原值用，入口按钮不需要）。 */
  facts: Facts;
  /**
   * 首次点视频、实测返回 `NotAllowedError` / `NotFoundError` 时调用
   * （§2.8.4 的第 3 个触发点）—— 这是 WebKit 上 `perm_denied_cam` 的**唯一**
   * 到手时机：Safari 没实现 `permissions.query({name:'camera'})`，未授权时
   * `enumerateDevices()` 又是空表，所以渲染入口那一刻根本拿不到这个事实。
   *
   * 传 `null` 表示实测成功（顺手把缓存里的「被拒」擦掉）。
   */
  noteVideoProbe: (failure: 'perm_denied_cam' | 'no_cam_device' | 'device_busy' | null) => void;
}

/**
 * 能力模型 hook。
 *
 * 它会在挂载时跑 `probeA()` + 两个零副作用补丁（`enumerateDevices` / `createOffer`），
 * **不会**跑 canary（那会弹权限框）。canary 只能由用户点「开始检测」触发。
 */
export function useAvCapability(): AvCapabilityHandle {
  const storeRef = useRef<FactsStore | null>(null);
  if (!storeRef.current) {
    const now = Date.now();
    const facts = probeA(now);
    seedVideoProbe(facts, now);
    storeRef.current = new FactsStore(facts);
  }
  const store = storeRef.current;

  const configRef = useRef<AvConfig>(AV_CONFIG_DEFAULT);
  const canaryStateRef = useRef<'idle' | 'running' | 'done'>('idle');
  const capsRef = useRef<AvCapabilitySet | null>(null);
  // `runCanary` 与 `recompute` 互相需要：recompute 要把「重试」入口交出去，
  // runCanary 跑完要重跑整条流水线。用一个 ref 打断这个循环，同时保证
  // pipeline 拿到的是**同一个**函数引用（否则每次渲染都"输出变了"）。
  const runCanaryRef = useRef<() => Promise<void>>(async () => {});
  const callCanary = useCallback(() => runCanaryRef.current(), []);

  const [caps, setCaps] = useState<AvCapabilitySet>(() =>
    runPipeline(store.get(), AV_CONFIG_DEFAULT, { canaryState: 'idle' }),
  );
  const [facts, setFacts] = useState<Facts>(() => store.get());

  /** 整条重跑 ②→③→④；逐字段相等则跳过 setState。 */
  const recompute = useCallback(() => {
    const next = runPipeline(storeRef.current!.get(), configRef.current, {
      canaryState: canaryStateRef.current,
      rerunCanary: callCanary,
    });
    setFacts(storeRef.current!.get());
    const prev = capsRef.current;
    if (prev && sameCapabilitySet(prev, next)) return;
    capsRef.current = next;
    setCaps(next);
  }, [callCanary]);

  const runCanary = useCallback(async () => {
    if (canaryStateRef.current === 'running') return;
    canaryStateRef.current = 'running';
    recompute();
    const r = await probeB();
    storeRef.current!.patchAll({
      micDenied: r.micDenied,
      noMicDevice: r.noMicDevice,
      deviceBusy: r.deviceBusy,
      canaryFakeSuccess: r.canaryFakeSuccess,
    });
    writeJson(canaryKey(), {
      at: Date.now(),
      micDenied: r.micDenied,
      noMicDevice: r.noMicDevice,
      deviceBusy: r.deviceBusy,
      canaryFakeSuccess: r.canaryFakeSuccess,
    } satisfies CanaryCache);
    canaryStateRef.current = 'done';
    recompute();
  }, [recompute]);

  useEffect(() => {
    runCanaryRef.current = runCanary;
  }, [runCanary]);

  const noteVideoProbe = useCallback(
    (failure: 'perm_denied_cam' | 'no_cam_device' | 'device_busy' | null) => {
      const now = Date.now();
      const patch: Partial<DimFacts> =
        failure === 'perm_denied_cam'
          ? { camDenied: true }
          : failure === 'no_cam_device'
            ? { noCamDevice: true }
            : failure === 'device_busy'
              ? { deviceBusy: true }
              : { camDenied: false, noCamDevice: false };
      storeRef.current!.patch('videoCall', patch, now);
      if (failure === 'perm_denied_cam') {
        writeJson(videoProbeKey(), { at: now, camDenied: true } satisfies VideoProbeCache);
      } else if (failure === null) {
        writeJson(videoProbeKey(), { at: now, camDenied: false } satisfies VideoProbeCache);
      }
      recompute();
    },
    [recompute],
  );

  useEffect(() => {
    const s = storeRef.current!;

    // 缓存里的 canary 结论：**只**作为已知事实的补丁，且带原始时间戳 ——
    // 一旦本次真跑出更新的结论，`observedAt` 守卫会让这条旧值自动失效。
    const cachedCanary = loadCanary();
    if (cachedCanary) {
      s.patchAll(
        {
          micDenied: cachedCanary.micDenied,
          noMicDevice: cachedCanary.noMicDevice,
          deviceBusy: cachedCanary.deviceBusy,
          canaryFakeSuccess: cachedCanary.canaryFakeSuccess,
        },
        cachedCanary.at,
      );
    }

    const unsub = s.subscribe(() => recompute());
    recompute();

    // 触发点 ①：挂载时的两个**零副作用**补丁（都不弹权限框）。
    void probeDevices().then((c) => {
      s.patchAll({ audioInputs: c.audioInputs, videoInputs: c.videoInputs });
    });
    void probeNegotiation().then((ok) => {
      if (!ok) s.patchAll({ negotiationFailed: true });
    });

    // 服务端开关：拿不到就按默认（全开）渲染 —— 灰掉一个其实可用的功能，
    // 比多显示一个随后报错的按钮更糟（前者用户根本没机会试）。
    void getAvConfig()
      .then((cfg) => {
        configRef.current = toAvConfig(cfg);
        recompute();
      })
      .catch(() => {
        configRef.current = AV_CONFIG_DEFAULT;
        recompute();
      });

    // TODO(真机矩阵跑完再定)：是否在挂载时 `if (await micAlreadyGranted()) void runCanary()`。
    // 现在**不做**，两个原因都不是"怕麻烦"：
    //   1. 已授权时 canary 不弹窗，但它会**打开麦克风 500ms**。用户没有任何意图时
    //      亮一下麦克风指示灯，对一个以隐私为定位的产品是负面体验；
    //   2. `permissions.query({name:'microphone'})` 在内核间差异很大（Safari 直接抛），
    //      在真机矩阵（微信 iOS / 微信 Android / Safari / Chrome Android）跑完之前
    //      开这条自动路径，等于拿用户的真实环境做实验。
    // 打开方式：在 MainLayout 的挂载 effect 里调 `void autoCanaryIfGranted()`，
    // 复用 `micAlreadyGranted()`（probe.ts 已提供，返回 false 时**不会**产生弹窗）。

    return unsub;
    // 只在挂载时接一次；`recompute` 是稳定引用（useCallback 空依赖）。
  }, [recompute]);

  return useMemo(
    () => ({ ...caps, facts, noteVideoProbe }),
    [caps, facts, noteVideoProbe],
  );
}
