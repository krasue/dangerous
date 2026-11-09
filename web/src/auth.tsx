// 认证上下文：启动时用 token 调 /me 恢复会话，登录/登出统一走这里。
import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { api, getToken, setToken } from './api';
import {
  SWITCH_ERROR_KEY,
  clearSwitchParam,
  readQuery,
  redeemSwitch,
  switchErrorText,
} from './nodes';
import type { AccountView, MeResponse } from './types';

/**
 * 处理从别的节点交接过来的会话（P3）。
 *
 * 调用点必须**早于** refresh()：refresh 看到的是旧 token（如果有），
 * 而交接过来的新 token 要先生效，否则会闪一下「未登录」再跳回主界面。
 *
 * 票据取出来就立刻从地址栏抹掉 —— 它是 60 秒有效且一次性的，
 * 但留在 URL 里会被用户复制、被浏览器历史记住、被截图带出去。
 */
async function consumeSwitchTicket(): Promise<void> {
  const ticket = readQuery('switch');
  if (!ticket) {
    return;
  }
  clearSwitchParam();
  const r = await redeemSwitch(api, ticket);
  if (r.ok) {
    setToken(r.token);
    return;
  }
  // 交接失败不阻塞启动：把原因留给登录页解释一句「为什么你要重新登录」。
  try {
    localStorage.setItem(SWITCH_ERROR_KEY, switchErrorText(r.code));
  } catch {
    // 存不进去也就算了，登录页最多是不解释。
  }
}

interface AuthContextValue {
  account: AccountView | null;
  loading: boolean;
  mustChangePassword: boolean;
  setAccount: (a: AccountView | null) => void;
  refresh: () => Promise<MeResponse | null>;
  logout: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [account, setAccountState] = useState<AccountView | null>(null);
  const [loading, setLoading] = useState(true);
  const [mustChangePassword, setMustChangePassword] = useState(false);

  const refresh = useCallback(async (): Promise<MeResponse | null> => {
    if (!getToken()) {
      setAccountState(null);
      setMustChangePassword(false);
      setLoading(false);
      return null;
    }
    try {
      const me = await api<MeResponse>('/me');
      setAccountState(me);
      setMustChangePassword(me.must_change_password);
      setLoading(false);
      return me;
    } catch {
      setToken(null);
      setAccountState(null);
      setMustChangePassword(false);
      setLoading(false);
      return null;
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    void consumeSwitchTicket().then(() => {
      if (!cancelled) {
        void refresh();
      }
    });
    return () => {
      cancelled = true;
    };
  }, [refresh]);

  const setAccount = useCallback((a: AccountView | null) => {
    setAccountState(a);
  }, []);

  const logout = useCallback(async () => {
    try {
      await api<undefined>('/logout', { method: 'POST' });
    } catch {
      // 忽略登出接口错误，本地照常清除。
    }
    setToken(null);
    setAccountState(null);
    setMustChangePassword(false);
  }, []);

  const value = useMemo(
    () => ({ account, loading, mustChangePassword, setAccount, refresh, logout }),
    [account, loading, mustChangePassword, setAccount, refresh, logout],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error('useAuth 必须在 AuthProvider 内使用');
  }
  return ctx;
}
