// 客户端「发现新版本」的启动提示（v0.46.0，PRD P0-3 / P1-1 / §6 / §9.4）。
//
// 只在**新壳**里工作：读 `getClientInfo()` 拿本机 versionCode，读服务端 `latest.json`
// 拿最新 versionCode，比它大就弹一次。判据（今天弹过没有、本次会话弹过没有）全在
// `app-update.ts` 的 `shouldPromptClientUpdate()` 里，本文件只负责「读事实 → 排版 → 按钮」。
//
// 🔴 三条不能改的约束：
//   1. **不阻塞**：弹窗可以「稍后」，点了就当次关掉；不拦任何页面、不改布局高度。
//   2. **不重复打扰**：本次会话不再弹 + 同一自然日内不再弹（跨天后首次启动可再弹一次）；
//      同一 versionCode 的系统通知只发一次（那条在原生侧）。
//   3. **portal 到 document.body** —— 这一条由 ConfirmDialog 保证：`.ptr-body` 带
//      `will-change: transform`，会给后代 `position: fixed` 建包含块，
//      裸覆盖层会退化成「只盖住半屏」。所以这里复用 ConfirmDialog，不自己写遮罩。
//
// 弹窗里的第一个按钮是「稍后」、第二个是「下载并安装」，与 PRD §9.4 的顺序一致
// （ConfirmDialog 的取消在左、确认在右，正好对上）。
import { useEffect, useState } from 'react';
import { ConfirmDialog } from './ConfirmDialog';
import {
  browserLocalStorage,
  browserSessionStorage,
  clientVersionCodeOf,
  formatApproxSize,
  loadLatestRelease,
  markSessionSnoozed,
  normalizeUpdateState,
  shouldPromptClientUpdate,
  updateButtonLabel,
  updateStateHint,
  writeSnooze,
} from '../app-update';
import type { ClientUpdatePhase, LatestRelease } from '../app-update';
import { nativeGetUpdateStateRaw, nativeStartUpdate, onUpdate } from '../native';
import { readClientInfo } from '../install';

/** 弹窗标题里的版本号：`发现新版本 v0.46.0`（versionName 本身不带 v）。 */
export function clientUpdateTitle(release: LatestRelease | null): string {
  const name = release !== null && release.versionName !== '' ? release.versionName : '';
  return name === '' ? '发现新版本' : '发现新版本 v' + name;
}

/**
 * 弹窗正文：`约 12 MB，建议在 Wi-Fi 下更新。`
 * 服务端没给体积时就只说后半句 —— 不要编一个数字。
 */
export function clientUpdateBody(release: LatestRelease | null): string {
  const size = release !== null ? formatApproxSize(release.sizeBytes) : '';
  return size === '' ? '建议在 Wi-Fi 下更新。' : size + '，建议在 Wi-Fi 下更新。';
}

/**
 * 挂在 MainShell 里的「启动检查 + 弹窗」。浏览器 / 老壳上它什么都不渲染、什么都不请求
 * （`readClientInfo()` 为 null 或 `canSelfUpdate` 为 false 时直接返回）。
 */
export function ClientUpdatePrompt() {
  const [release, setRelease] = useState<LatestRelease | null>(null);
  const [open, setOpen] = useState(false);
  const [phase, setPhase] = useState<ClientUpdatePhase>('idle');
  const [percent, setPercent] = useState(0);

  useEffect(() => {
    const info = readClientInfo();
    // 老壳没有 getClientInfo；新壳但能力不齐（canSelfUpdate=false）也不该弹 ——
    // 那种情况页面上给的是「更新到新版本 / 去下载」，走浏览器下载。
    if (info === null || !info.canSelfUpdate) return;

    let alive = true;

    // 先挂订阅再取状态：原生可能在 await 期间就推一条过来，先取后挂会丢掉那一条。
    const off = onUpdate((payload: unknown) => {
      const state = normalizeUpdateState(payload);
      if (!alive) return;
      setPhase(state.phase);
      setPercent(state.percent);
    });

    const boot = nativeGetUpdateStateRaw();
    if (boot !== null) {
      const state = normalizeUpdateState(boot);
      setPhase(state.phase);
      setPercent(state.percent);
    }

    void (async () => {
      const rel = await loadLatestRelease();
      if (!alive || rel === null) return;
      setRelease(rel);

      const localVersionCode = clientVersionCodeOf(info);
      const now = Date.now();
      const should = shouldPromptClientUpdate({
        release: rel,
        localVersionCode,
        now,
        local: browserLocalStorage(),
        session: browserSessionStorage(),
      });
      if (should) setOpen(true);
    })();

    return () => {
      alive = false;
      off();
    };
  }, []);

  /** 「稍后」：本次会话不再弹 + 同一自然日内不再弹（PRD §6）。入口行上的红字仍在。 */
  function handleLater() {
    const now = Date.now();
    markSessionSnoozed(browserSessionStorage());
    if (release !== null) writeSnooze(browserLocalStorage(), release.versionCode, now);
    setOpen(false);
  }

  /** 「下载并安装」：交给原生（幂等：没下过就下、暂停过就续、下好了就直接装）。 */
  function handleInstall() {
    if (!nativeStartUpdate()) {
      // 桥不可用（理论上判过 canSelfUpdate 就不会走到这里）：关掉弹窗，
      // 让用户去「我 → 检查更新」看真实状态，而不是给他一个点了没反应的按钮。
      setOpen(false);
      return;
    }
    // 已经下好（校验通过）时点这一下是「唤起安装器」，按钮该变成「正在安装…」；
    // 其余情况才是真的开始/继续下载。写反了会让用户以为又要重下一遍。
    if (phase === 'downloaded') {
      setPhase('installing');
      return;
    }
    if (phase !== 'downloading' && phase !== 'verifying') {
      setPhase('downloading');
      setPercent(0);
    }
  }

  // 正在下载 / 已下载 / 待安装时，第二个按钮的文案跟着状态走（PRD §9.2 同一套文案）。
  const confirmText = phase === 'available' || phase === 'idle' || phase === 'upToDate'
    ? '下载并安装'
    : updateButtonLabel(phase, percent);
  const hint = updateStateHint(phase, percent);

  return (
    <ConfirmDialog
      open={open}
      title={clientUpdateTitle(release)}
      message={clientUpdateBody(release)}
      cancelText="稍后"
      confirmText={confirmText}
      onCancel={handleLater}
      onConfirm={handleInstall}
    >
      {open && hint !== '' && <div className="dialog-hint">{hint}</div>}
    </ConfirmDialog>
  );
}

export default ClientUpdatePrompt;
