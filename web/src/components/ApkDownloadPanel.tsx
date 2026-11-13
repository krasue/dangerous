// 「可复制地址」兜底面板（v0.46.0）。
//
// 为什么需要它（PRD Q1 / P0-7 的落点）：
//   安卓老壳（0.20.4）的 `shouldOverrideUrlLoading` 对「同 scheme + host + port」返回
//   false，也就是同源链接**留在 WebView 里**；而它没有 `DownloadListener` ——
//   于是同源的 .apk 链接点下去的表现是「什么都没发生」（Android 7–9 尤其明显）。
//   只有异源链接才会被 `ACTION_VIEW` 交给系统浏览器。
//
// 所以：下载地址与网页同源时，我们不跳转，改为把地址摆出来让用户复制到系统浏览器。
// 🔴 不能只给一个「复制」按钮：老 WebView 里 `navigator.clipboard` 不可靠
//    （非安全上下文 / X5 上可能整个不存在），点了没反应等于把用户丢在半路。
//    所以给的是**一个只读输入框 + 三步说明**：点一下就全选，长按也能复制，
//    任何内核上都成立。
//
// 单独成组件而不是写在 MeTab 里：`server/internal/httpapi/profile_qa_test.go` 对
// MeTab 的每个 onClick 都有白名单式门禁（导航 or 已登记的动作），而这个面板里的
// 「全选」「重试」都是局部动作，塞进 MeTab 会把那条门禁撑坏。
import { useRef } from 'react';

export interface ApkDownloadPanelProps {
  /** 完整下载地址；空串 = 没取到（这时显示「取不到地址」+ 重试，而不是一个空输入框）。 */
  url: string;
  /** 取不到地址时的重试回调（面板自己不知道 url 从哪来）。 */
  onRetry?: () => void;
  /** 重试进行中（按钮置灰，避免连点打出一串请求）。 */
  retrying?: boolean;
}

/** 三步说明里的每一步都是**真实存在**的菜单项 / 动作，不写概括。 */
const COPY_STEPS: string[] = [
  '长按上面那个框，选「全选」→「复制」（也可以直接点一下框，它会自动全选）。',
  '回到桌面，打开手机上的浏览器（Chrome / 夸克 / 系统浏览器都行）。',
  '把地址粘贴到地址栏并回车，下载完成后点通知或「下载内容」里的安装包即可安装。',
];

export function ApkDownloadPanel({ url, onRetry, retrying = false }: ApkDownloadPanelProps) {
  const inputRef = useRef<HTMLInputElement | null>(null);

  /** 点一下输入框就全选：老内核上 `select()` 比 `setSelectionRange` 更稳，两个都试。 */
  function selectAll() {
    const el = inputRef.current;
    if (!el) return;
    try {
      el.focus();
      el.select();
      el.setSelectionRange(0, el.value.length);
    } catch {
      // 个别 WebView 上 setSelectionRange 会抛：聚焦 + select 已经在前面做过了
    }
  }

  if (url === '') {
    return (
      <div className="me-install-panel">
        <p className="me-install-panel-title">暂时取不到下载地址</p>
        <p className="me-install-panel-text">
          可能是网络不稳或服务器忙。点下面重试一次；如果一直取不到，可以稍后再从「我 → 检查更新」进来。
        </p>
        {onRetry !== undefined && (
          <button type="button" className="me-install-panel-btn" onClick={onRetry} disabled={retrying}>
            {retrying ? '获取中…' : '重新获取下载地址'}
          </button>
        )}
      </div>
    );
  }

  return (
    <div className="me-install-panel">
      <p className="me-install-panel-title">这个地址需要复制到浏览器里打开</p>
      <p className="me-install-panel-text">
        当前 App 内置的浏览器不会下载安装包，所以这一步得换到系统浏览器。
      </p>
      <input
        ref={inputRef}
        className="me-install-panel-url"
        type="text"
        readOnly
        value={url}
        aria-label="安卓安装包下载地址"
        onClick={selectAll}
        onFocus={selectAll}
      />
      <ol className="me-install-panel-steps">
        {COPY_STEPS.map((step) => (
          <li key={step}>{step}</li>
        ))}
      </ol>
    </div>
  );
}

export default ApkDownloadPanel;
