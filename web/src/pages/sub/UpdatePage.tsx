// 检查更新页（v0.43.0）：从「我 → 检查更新」进入。
//
// 页面只做三件事：
//   1. 如实报出「本机构建版本」与「服务端版本」，以及这次检查是成功还是失败；
//   2. 提供「立即更新」—— 让 Service Worker 查一次更新，然后重载页面；
//   3. 重载后仍旧不一致时，给出**具体**的手动刷新步骤（微信 / iOS Safari 各一条），
//      而不是只说「更新失败」。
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

type CheckStatus = 'checking' | 'done' | 'failed';

export default function UpdatePage() {
  const nav = useSubNav();
  const [status, setStatus] = useState<CheckStatus>('checking');
  const [snapshot, setSnapshot] = useState<VersionSnapshot | null>(null);
  const [busy, setBusy] = useState(false);
  // 本次标签页里是否已经点过「立即更新」并重载过（决定要不要给手动步骤）。
  const [reloadTried, setReloadTried] = useState(false);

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

  useEffect(() => {
    setReloadTried(readReloadAttemptedAt() > 0);
    void runCheck();
  }, [runCheck]);

  async function handleUpdate() {
    if (busy) return;
    setBusy(true);
    // 落标记 → 催 Service Worker（每步最多 3 秒）→ reload，全部在 update-reload.ts 里，
    // 与全局更新横幅共用同一份实现。它永不 reject。
    await applyUpdateAndReload();
    // reload 被内核拦下时才会走到这里：把按钮恢复成可点，用户可以再试一次。
    setBusy(false);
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

  return (
    <SubPage title="检查更新" onBack={nav.pop}>
      <div className="menu-group-title">版本</div>
      <div className="menu">
        <div className="menu-row menu-row--static">
          <span className="label">当前版本</span>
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
