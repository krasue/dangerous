// 认证上下文：启动时用 token 调 /me 恢复会话，登录/登出统一走这里。
import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { api, getToken, setToken } from './api';
import type { AccountView, MeResponse } from './types';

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
    void refresh();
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
