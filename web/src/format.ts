// 时间与枚举的中文呈现（v0.12.0）。
//
// 起因：管理后台此前直接把后端的 ISO 字符串（2026-11-15T00:06:25Z）和英文枚举
// （global / room / active）丢到界面上，能读但不像一个 App。这里收一处，
// 全站统一；朋友圈那种「刚刚 / 3 分钟前」的相对时间是另一种语气，留在原处不动。

/** 补零。 */
function pad(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

function toDate(iso: string | null | undefined): Date | null {
  if (!iso) return null;
  const t = new Date(iso).getTime();
  if (!t || Number.isNaN(t)) return null;
  return new Date(t);
}

/** 「11月8日」。跨年补年份：「2025年12月30日」。 */
export function fmtDay(iso: string | null | undefined): string {
  const d = toDate(iso);
  if (!d) return '—';
  const now = new Date();
  const md = `${d.getMonth() + 1}月${d.getDate()}日`;
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}年${md}`;
}

/** 「11月8日 08:06」。 */
export function fmtDateTime(iso: string | null | undefined): string {
  const d = toDate(iso);
  if (!d) return '—';
  return `${fmtDay(iso)} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** 只到分钟的时间点：「08:06」。 */
export function fmtClock(iso: string | null | undefined): string {
  const d = toDate(iso);
  if (!d) return '—';
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** 秒 → 「1 小时」「7 天」。用于禁言时长，避免管理员心算 3600。 */
export function fmtDuration(seconds: number): string {
  if (!seconds || seconds <= 0) return '永久';
  if (seconds % 86400 === 0) return `${seconds / 86400} 天`;
  if (seconds % 3600 === 0) return `${seconds / 3600} 小时`;
  if (seconds % 60 === 0) return `${seconds / 60} 分钟`;
  return `${seconds} 秒`;
}

/** 禁言范围的英文枚举 → 中文。 */
export function muteScopeLabel(scope: string): string {
  if (scope === 'global') return '全局';
  if (scope === 'room') return '群内';
  return scope;
}

/** 禁言剩余时间：「还剩 3 小时」「已到期」「永久」。
 *  按最大可读单位取整，不出现「还剩 603804 秒」这种没人算得出来的数字。 */
export function fmtRemain(iso: string | null): string {
  const d = toDate(iso);
  if (!d) return '永久';
  const ms = d.getTime() - Date.now();
  if (ms <= 0) return '已到期';
  const s = Math.floor(ms / 1000);
  if (s >= 86400) return `还剩 ${Math.floor(s / 86400)} 天`;
  if (s >= 3600) return `还剩 ${Math.floor(s / 3600)} 小时`;
  if (s >= 60) return `还剩 ${Math.floor(s / 60)} 分钟`;
  return `还剩 ${s} 秒`;
}
