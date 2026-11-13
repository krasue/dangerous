// 检查更新页（v0.43.0 / v0.46.0）：从「我 → 检查更新」进入。
//
// 两件事分得很清楚，界面上也分两组显示：
//
//   1. **网页**版本（v0.43.0 起）：本机构建版本 vs 服务端 `/api/v1/version`。
//      更新方式只能是「催 Service Worker + 重载页面」（网页无法自我更新）。
//   2. **客户端**版本（v0.46.0 新增）：安卓壳的 versionCode vs 服务端 `latest.json`。
//      更新方式是「下载并安装 APK」—— 走原生桥，页面只呈现状态。
//
// 七态按钮（PRD §9.2，文案逐字在 app-update.ts 的 updateButtonLabel）：
//   检查中… / 已是最新 / 下载并安装 / 下载中 62% / 继续后台下载 /
//   下载失败，重试 / 安装包校验失败，重新下载 / 立即安装 / 未获取到版本信息
//
// 🔴 手动「检查更新」**永远立即给结果、不弹窗**（PRD §6）：用户点了就该在这一页看到
//    「已是最新」或具体错误，而不是一个遮住页面的对话框。因此本页不 import 弹窗组件。
//
// 🔴 这个页面任何一条路径都不能卡住用户：检查失败只影响本页的文案，
//    「立即更新」里每一步都自己兜底（SW update 超时 3 秒就往下走，
//    reload 抛错就恢复按钮）。服务端的 min_client 也只是一行提示。
import { useCallback, useEffect, useState } from 'react';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import {
  APP_VERSION,
  checkVersion,
  clearReloadAttempt,
  isBelowMinClient,
  readReloadAttemptedAt,
} from '../../version';
import type { VersionSnapshot } from '../../version';
// v0.44.0：「立即更新」的实现抽到 update-reload.ts —— 全局更新横幅点一下走的是
// 同一份代码。这里不再自己写 Service Worker 催更 + reload。
import { applyUpdateAndReload } from '../../update-reload';
// v0.46.0：客户端更新（原生壳那条路）。
import {
  clientVersionCodeOf,
  isClientUpdateAvailable,
  loadLatestRelease,
  normalizeUpdateState,
  updateButtonLabel,
  updateStateHint,
} from '../../app-update';
import type { ClientUpdatePhase, LatestRelease } from '../../app-update';
import { readClientInfo } from '../../install';
import { nativeCheckUpdate, nativeGetUpdateStateRaw, nativeStartUpdate, onUpdate } from '../../native';

type CheckStatus = 'checking' | 'done' | 'failed';

/**
 * 「原生侧已经有更靠后的进展」的那些状态。
 *
 * 为什么需要这一条：清单说「有新版本」，但用户可能上次已经在后台下好了（甚至正在装）。
 * 那种时候按钮该是「立即安装」，不该退回「下载并安装」—— 后者会让用户以为白下了一遍。
 * 反过来，原生侧只报 idle / unknown 时，一律以清单为准（清单才是权威版本来源）。
 */
const NATIVE_PROGRESS_PHASES: ClientUpdatePhase[] = [
  'downloading',
  'paused',
  'verifying',
  'downloaded',
  'installing',
  'failed',
  'verifyFailed',
];

export default function UpdatePage() {
  const nav = useSubNav();
  const [status, setStatus] = useState<CheckStatus>('checking');
  const [snapshot, setSnapshot] = useState<VersionSnapshot | null>(null);
  const [busy, setBusy] = useState(false);
  // 本次标签页里是否已经点过「立即更新」并重载过（决定要不要给手动步骤）。
  const [reloadTried, setReloadTried] = useState(false);

  // 客户端身份只读一次：它来自原生桥，页面生命周期内不会变（装完新版整个页面会重载）。
  const [client] = useState(() => readClientInfo());
  const canSelfUpdate = client !== null && client.canSelfUpdate === true;

  const [phase, setPhase] = useState<ClientUpdatePhase>('idle');
  const [percent, setPercent] = useState(0);
  const [release, setRelease] = useState<LatestRelease | null>(null);
  const [clientError, setClientError] = useState('');

  const runCheck = useCallback(async () => {
    setStatus('checking');
    try {
      const snap = await checkVersion();
      setSnapshot(snap);
      setStatus('done');
      if (!snap.newer) {
        // 已经一致了：把「刷新过」的标记清掉，免得下次进来还挂着旧状态。
        clearReloadAttempt();
        setReloadTried(false);
      }
    } catch {
      // 断网 / 超时 / 服务端抽风：本页只把状态写成「检查失败」，不弹错、不影响别的功能。
      setStatus('failed');
    }
  }, []);

  /**
   * 客户端版本核对。**手动与自动走同一条路径**，永远立即给结果。
   *
   * 顺序有意为之：先让原生壳去核（它可能已经在下载了，那条信息比清单新），
   * 再拉清单比对版本号。两边都失败才落到「未获取到版本信息」——
   * 绝不因为一次网络失败就说「有新版本」（PRD P1-6）。
   */
  const runClientCheck = useCallback(async () => {
    setClientError('');
    setPhase('checking');

    // 原生侧可能有更靠后的进展（正在下 / 已下好）：先把它的状态读出来。
    const boot = normalizeUpdateState(nativeGetUpdateStateRaw());
    const bootAhead = NATIVE_PROGRESS_PHASES.indexOf(boot.phase) >= 0;

    nativeCheckUpdate();
    const rel = await loadLatestRelease(true);
    setRelease(rel);

    if (bootAhead) {
      setPhase(boot.phase);
      setPercent(boot.percent);
      return;
    }

    if (rel === null) {
      // 清单拿不到时还有一条**可靠的**信息：原生刚核过并说「已是最新」。
      // 那时候显示「未获取到版本信息」反而是在否认一个已知事实。
      if (boot.phase === 'upToDate') {
        setPhase('upToDate');
        setPercent(0);
        return;
      }
      // 其余情况只说「未获取到版本信息」，不猜。
      setPhase('unknown');
      setPercent(0);
      return;
    }

    const code = clientVersionCodeOf(readClientInfo());
    if (isClientUpdateAvailable(rel, code)) {
      setPhase('available');
    } else {
      setPhase('upToDate');
    }
    setPercent(0);
  }, []);

  useEffect(() => {
    setReloadTried(readReloadAttemptedAt() > 0);
    void runCheck();
  }, [runCheck]);

  // 客户端那条线只在「新壳」里跑：浏览器 / 老壳没有原生桥，七态按钮无从谈起。
  useEffect(() => {
    if (!canSelfUpdate) return;
    let alive = true;
    // 先挂订阅：原生可能在 await 期间推一条进度过来，先取后挂会丢掉那一条。
    const off = onUpdate((payload: unknown) => {
      const state = normalizeUpdateState(payload);
      if (!alive) return;
      setPhase(state.phase);
      setPercent(state.percent);
      if (state.message !== '') setClientError(state.message);
    });
    void runClientCheck();
    return () => {
      alive = false;
      off();
    };
  }, [canSelfUpdate, runClientCheck]);

  async function handleUpdate() {
    if (busy) return;
    setBusy(true);
    // 落标记 → 催 Service Worker（每步最多 3 秒）→ reload，全部在 update-reload.ts 里，
    // 与全局更新横幅共用同一份实现。它永不 reject。
    await applyUpdateAndReload();
    // reload 被内核拦下时才会走到这里：把按钮恢复成可点，用户可以再试一次。
    setBusy(false);
  }

  /**
   * 七态按钮点下去做什么。**只有两种可能**：再核查一次，或者交给原生开始/继续/安装。
   *
   * 为什么所有「该下载」的状态都收敛到 `nativeStartUpdate()` 一个调用：
   * 桥的契约是幂等的（没下过就下、暂停过就续、下好了就直接装）。
   * 三种分支写在网页里就得跟着原生侧的实现漂，而漂了没人会发现。
   */
  function handleClientAction() {
    if (!canSelfUpdate) return;
    setClientError('');

    const wantsDownload =
      phase === 'available' ||
      phase === 'paused' ||
      phase === 'failed' ||
      phase === 'verifyFailed' ||
      phase === 'downloaded';
    if (wantsDownload) {
      if (!nativeStartUpdate()) {
        // 桥没了（理论上 canSelfUpdate 为 true 就不会）：如实说，不留假按钮。
        setPhase('unknown');
        setClientError('这个客户端版本不支持在应用内安装，请用浏览器下载安装包。');
        return;
      }
      // 已经下好（校验通过）时这一下是「唤起系统安装器」—— 按钮该变成「正在安装…」；
      // 其余情况才是真的开始 / 继续下载。写反了会让用户以为又要重下一遍。
      if (phase === 'downloaded') {
        setPhase('installing');
        return;
      }
      // 乐观置成「下载中 0%」：原生马上会推真实进度过来；
      // 若它一条都不推（老实现），用户至少看到动作已开始，而不是按钮没反应。
      setPhase('downloading');
      setPercent(0);
      return;
    }

    // idle / unknown / upToDate：再核一次。
    void runClientCheck();
  }

  const newer = snapshot !== null && snapshot.newer;
  const serverText = snapshot !== null ? snapshot.serverVersion || '未提供' : status === 'failed' ? '未获取' : '获取中…';
  const stateText = (() => {
    if (status === 'checking') return '正在检查…';
    if (status === 'failed') return '检查失败（未联系上服务器）';
    if (newer) return '有新版本';
    return '已是最新';
  })();

  const minClient = snapshot !== null ? snapshot.minClient : null;
  const tooOld = snapshot !== null && isBelowMinClient(APP_VERSION, minClient);

  // PRD §9.3：客户端版本行显示原生壳自报的 versionName，浏览器里显示「—」。
  const clientText = client !== null ? client.versionName : '—';
  const releaseText =
    release !== null ? 'v' + release.versionName : phase === 'checking' ? '获取中…' : '未获取';

  const clientButtonDisabled =
    phase === 'checking' || phase === 'downloading' || phase === 'verifying' || phase === 'installing';
  const clientHint = clientError !== '' ? clientError : updateStateHint(phase, percent);

  return (
    <SubPage title="检查更新" onBack={nav.pop}>
      <div className="menu-group-title">版本</div>
      <div className="menu">
        {/* v0.46.0：两行版本（PRD §9.3）——「客户端」是安卓壳自己的版本号，
            「网页」是打包进 dist 的构建版本。两者落后的是不同的东西，
            修法也不同（装 APK / 重载页面），所以必须分开显示。 */}
        <div className="menu-row menu-row--static">
          <span className="label">客户端</span>
          <span className="val">{clientText}</span>
        </div>
        <div className="menu-row menu-row--static">
          <span className="label">网页</span>
          <span className="val">{APP_VERSION}</span>
        </div>
        <div className="menu-row menu-row--static">
          <span className="label">服务器版本</span>
          <span className="val">{serverText}</span>
        </div>
        <div className="menu-row menu-row--static">
          <span className="label">检查状态</span>
          <span className="val">{stateText}</span>
        </div>
        <button type="button" className="menu-row" onClick={() => void runCheck()} disabled={status === 'checking'}>
          <span className="label">重新检查</span>
          <span className="val">{status === 'checking' ? '检查中…' : '点此重查 ›'}</span>
        </button>
      </div>

      {/* v0.46.0：客户端更新。只有新壳（有 getClientInfo 且 canSelfUpdate）才显示 ——
          浏览器里没有「安装客户端」这回事，老壳则用「我」页那条「去下载」。 */}
      {canSelfUpdate && (
        <>
          <div className="menu-group-title">客户端更新</div>
          <div className="menu">
            <div className="menu-row menu-row--static">
              <span className="label">最新版本</span>
              <span className="val">{releaseText}</span>
            </div>
          </div>
          <div className="upd-actions">
            <button
              type="button"
              className="btn-primary"
              onClick={handleClientAction}
              disabled={clientButtonDisabled}
            >
              {updateButtonLabel(phase, percent)}
            </button>
          </div>
          {clientHint !== '' && <p className="upd-tip">{clientHint}</p>}
        </>
      )}

      {snapshot !== null && snapshot.newer && (
        <p className="upd-tip">
          服务器上是 {snapshot.serverVersion}，本机加载的是 {APP_VERSION}。重新加载页面即可拿到新版本。
        </p>
      )}
      {tooOld && (
        <p className="upd-warn">
          服务器建议使用 {minClient} 或更新的版本，你当前是 {APP_VERSION}。这只影响提示，不影响登录和收发消息。
        </p>
      )}

      <div className="upd-actions">
        <button type="button" className="btn-primary" onClick={() => void handleUpdate()} disabled={busy}>
          {busy ? '正在更新…' : newer ? '立即更新' : '重新加载页面'}
        </button>
      </div>
      <p className="upd-tip">更新会重新加载页面。聊天输入框里还没发出的内容请先复制保存，重载后不会自动恢复。</p>

      {newer && reloadTried && (
        <div className="upd-steps">
          <p className="upd-steps-title">重新加载后版本号仍然不一致，可以手动刷新一次：</p>
          <ol>
            <li>微信里打开：点右上角「…」，选「刷新」；或关掉当前页面，从聊天窗口里的链接重新进入。</li>
            <li>iPhone / iPad 的 Safari：在页面顶部下拉刷新；或关闭这个标签页后重新打开。</li>
            <li>安卓 / 电脑浏览器：刷新一次（电脑上 Ctrl+R，Mac 上 ⌘+R）。</li>
          </ol>
          <p className="upd-steps-tip">本站的 Service Worker 不缓存页面，正常情况下刷新一次就会拿到新版本，不需要清缓存。</p>
        </div>
      )}
    </SubPage>
  );
}
