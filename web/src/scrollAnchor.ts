// 静默刷新时的滚动锚定（v0.38.1）。
//
// 列表的静默刷新是「新数据合并进头部」：用户已经往下翻到第 40 条时，
// 头部插进 3 条新的，正在看的内容会整体被推下去 —— 看上去像页面自己跳了一下。
// 这里记下插入前后的 scrollHeight 差，把它补进 scrollTop，视线仍停在原来那一条上。
//
// 停在顶部（scrollTop ≈ 0）时不补偿：新内容自然露出来才是想要的。
//
// 不用 position: sticky、不用 100vh/dvh —— 与项目的兼容性铁律一致。

export interface ScrollSnapshot {
  el: HTMLElement;
  top: number;
  height: number;
}

/**
 * 找最近的可滚动祖先。列表本身（.art-list / .mm-list）不滚动，
 * 滚动权在外层容器（.sub-inner / .mm-scroll）上，所以必须往上找。
 */
export function scrollableParent(from: HTMLElement | null): HTMLElement | null {
  let node: HTMLElement | null = from ? from.parentElement : null;
  while (node) {
    const oy = window.getComputedStyle(node).overflowY;
    if (oy === 'auto' || oy === 'scroll') return node;
    node = node.parentElement;
  }
  return null;
}

/** 记录快照。已经在顶部就返回 null（不需要补偿）。 */
export function captureScroll(el: HTMLElement | null): ScrollSnapshot | null {
  if (!el || el.scrollTop <= 4) return null;
  return { el, top: el.scrollTop, height: el.scrollHeight };
}

/** 等 React 把新节点挂上去再量高度，把多出来的高度补进 scrollTop。 */
export function restoreScroll(snap: ScrollSnapshot | null): void {
  if (!snap) return;
  window.requestAnimationFrame(() => {
    const delta = snap.el.scrollHeight - snap.height;
    if (delta > 0) snap.el.scrollTop = snap.top + delta;
  });
}
