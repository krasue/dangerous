// 登录页「安卓客户端」下载入口（v0.62.0）。
//
// 地址与版本全部来自 `/dl/latest.json`（loadLatestRelease），本组件**零硬编码**域名或
// APK 文件名：换域名、换 CDN、发新包都只改服务端清单，网页不用重发。
//
// 下载判据复用 install.ts 的 resolveDownloadPlan（单一真源），不另起一套：
//   · 手机/桌面真浏览器 → 直接下载；
//   · 微信 / 安卓老壳 / 极老内核 → 展开 ApkDownloadPanel 给可复制地址与三步说明
//     （老 WebView 同源 .apk 留在 WebView 里且没有 DownloadListener，点了没反应）。
//   · 清单暂时取不到 → 仍保留入口，点击走重试，不摆一个必然失败的假链接。
import { useEffect, useState } from 'react';
import { ApkDownloadPanel } from './ApkDownloadPanel';
import {
  formatApproxSize,
  loadLatestRelease,
  openDownloadUrl,
  type LatestRelease,
} from '../app-update';
import {
  installEntryState,
  pageOrigin,
  pageProtocol,
  resolveDownloadPlan,
  type DownloadContext,
} from '../install';

export default function LoginApkEntry() {
  const [release, setRelease] = useState<LatestRelease | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [panelUrl, setPanelUrl] = useState<string | null>(null);
  const [retrying, setRetrying] = useState(false);

  useEffect(() => {
    let alive = true;
    void (async () => {
      const rel = await loadLatestRelease(false);
      if (!alive) return;
      setRelease(rel);
      setLoaded(true);
    })();
    return () => {
      alive = false;
    };
  }, []);

  async function download(force: boolean) {
    if (busy || retrying) return;
    if (force) setRetrying(true);
    else setBusy(true);
    try {
      const rel = await loadLatestRelease(force);
      setRelease(rel);
      setLoaded(true);
      const entry = installEntryState();
      const context: DownloadContext =
        entry === 'androidBrowser' || entry === 'desktop' ? 'browser' : 'oldShell';
      const plan = resolveDownloadPlan(
        rel !== null ? rel.url : '',
        pageOrigin(),
        context,
        pageProtocol(),
      );
      if (plan.kind === 'direct' && openDownloadUrl(plan.url)) {
        setPanelUrl(null);
        return;
      }
      // copy / missing / 极老内核上 click() 抛错 → 给可复制地址（含重试）
      setPanelUrl(plan.url);
    } finally {
      setBusy(false);
      setRetrying(false);
    }
  }

  let meta = '正在获取版本…';
  if (loaded) {
    if (release === null) {
      meta = '暂未获取到版本信息';
    } else {
      const size = release.sizeBytes > 0 ? ` · ${formatApproxSize(release.sizeBytes)}` : '';
      meta = `v${release.versionName}${size} · Android`;
    }
  }

  return (
    <div className="login-apk">
      <button
        type="button"
        className="login-apk-row"
        disabled={busy || retrying}
        aria-label={release === null ? '下载安卓客户端' : `下载安卓客户端 v${release.versionName}`}
        onClick={() => { void download(false); }}
      >
        <span className="login-apk-icon" aria-hidden="true">
          <svg viewBox="0 0 24 24" width="24" height="24" fill="none"
            stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
            <path d="M6.5 7.2 5 4.6M17.5 7.2 19 4.6" />
            <path d="M5.5 13.2a6.5 6.5 0 0 1 13 0v3.3a1.5 1.5 0 0 1-1.5 1.5H7a1.5 1.5 0 0 1-1.5-1.5z" />
            <path d="M9.2 6.9h5.6" />
            <circle cx="9.4" cy="12.2" r="0.9" style={{ fill: 'currentColor' }} stroke="none" />
            <circle cx="14.6" cy="12.2" r="0.9" style={{ fill: 'currentColor' }} stroke="none" />
            <path d="M9 19.5v1.6M15 19.5v1.6" />
          </svg>
        </span>
        <span className="login-apk-text">
          <span className="login-apk-title">安卓客户端</span>
          <span className="login-apk-meta">{meta}</span>
        </span>
        <span className="login-apk-action" aria-hidden="true">
          <svg viewBox="0 0 24 24" width="14" height="14" fill="none"
            stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round">
            <path d="M12 3v12m0 0-4-4m4 4 4-4M4 20h16" />
          </svg>
          {busy || retrying ? '获取中' : '下载'}
        </span>
      </button>
      {panelUrl !== null && (
        <div className="login-apk-panel">
          <ApkDownloadPanel
            url={panelUrl}
            onRetry={() => { void download(true); }}
            retrying={retrying}
          />
        </div>
      )}
    </div>
  );
}
