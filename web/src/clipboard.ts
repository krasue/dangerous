// 复制到剪贴板（v0.13.0）。
//
// 只写 navigator.clipboard 是不够的：它要求安全上下文 + 较新内核，
// 兼容下限里的 iOS 11 与部分老安卓 WebView 都没有 —— 表现为「点了复制毫无反应」。
// 所以先试新 API，失败就退到 textarea + execCommand('copy')。

export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* 权限被拒 / 非安全上下文：继续走兜底 */
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '-1000px';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    // iOS 上 select() 不一定真的选中，必须显式给选区。
    ta.setSelectionRange(0, text.length);
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}
