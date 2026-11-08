// 外观主题：真实生效的本地设置（localStorage + <html data-theme>）。
// 默认 auto → 跟随系统 prefers-color-scheme；light / dark 为强制值。
// 偏好只存本机，不上传服务端，也不涉及任何凭据。
import type { ThemePreference } from './types';
import { nativeSetTheme } from './native';

const THEME_KEY = 'dangerous.theme';

function isPreference(value: string | null): value is ThemePreference {
  return value === 'auto' || value === 'light' || value === 'dark';
}

/** 读取本机外观偏好；localStorage 不可用或值非法时退回默认的「跟随系统」。 */
export function getThemePreference(): ThemePreference {
  try {
    const raw = localStorage.getItem(THEME_KEY);
    if (isPreference(raw)) return raw;
  } catch {
    // 隐私模式 / 禁用存储：退回默认值。
  }
  return 'auto';
}

/** 当前系统是否偏好深色。 */
export function systemPrefersDark(): boolean {
  return typeof window.matchMedia === 'function'
    && window.matchMedia('(prefers-color-scheme: dark)').matches;
}

/** 把偏好解析成最终要落地到 CSS 的主题值。 */
export function resolveTheme(preference: ThemePreference): 'light' | 'dark' {
  if (preference === 'light') return 'light';
  if (preference === 'dark') return 'dark';
  return systemPrefersDark() ? 'dark' : 'light';
}

/** 立即应用主题：写 <html data-theme> 与 color-scheme，页面即时换肤。 */
export function applyTheme(preference: ThemePreference): void {
  const theme = resolveTheme(preference);
  const root = document.documentElement;
  root.setAttribute('data-theme', theme);
  root.style.colorScheme = theme;
  // v0.17.0：安卓容器据此同步状态栏底色与图标明暗（普通浏览器是空操作）。
  nativeSetTheme(theme);
}

/** 保存偏好并立即生效。 */
export function setThemePreference(preference: ThemePreference): void {
  try {
    localStorage.setItem(THEME_KEY, preference);
  } catch {
    // 存储不可用时仍让本次切换即时生效。
  }
  applyTheme(preference);
}

/** 应用启动时调用：恢复偏好，并监听系统主题变化（仅 auto 模式跟随）。 */
export function initTheme(): void {
  applyTheme(getThemePreference());
  if (typeof window.matchMedia === 'function') {
    window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
      if (getThemePreference() === 'auto') applyTheme('auto');
    });
  }
}
