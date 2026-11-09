import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, ApiError, setToken } from '../api';
import { useAuth } from '../auth';
import { SiteFiling } from '../components/SiteFiling';
import {
  SWITCH_ERROR_KEY,
  describe,
  takeNodeDownNotice,
  discover,
  normalizeOrigin,
  survey,
  type Candidate,
} from '../nodes';
import type { LoginResponse } from '../types';

export default function Login() {
  const navigate = useNavigate();
  const { setAccount } = useAuth();
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [forgotOpen, setForgotOpen] = useState(false);

  // ── 选点（P3）──────────────────────────────────────────
  // 只展示「网络里不止一台」的情况：单节点部署（nodes 长度 1）时整块不出现，
  // 界面与 v0.24 逐像素一致 —— 绝大多数部署就是单节点。
  const [candidates, setCandidates] = useState<Candidate[]>([]);
  const [pickerOpen, setPickerOpen] = useState(false);

  useEffect(() => {
    // 交接失败的说明只读一次：读完就删，否则用户下次正常打开登录页还会看到它。
    // 「被送到这儿」的说明优先：它解释了用户眼下的处境（原来的服务器挂了）。
    const down = takeNodeDownNotice();
    if (down) {
      setError(down);
    } else {
      try {
        const why = localStorage.getItem(SWITCH_ERROR_KEY);
        if (why) {
          setError(why);
          localStorage.removeItem(SWITCH_ERROR_KEY);
        }
      } catch {
        // 隐私模式读不到 localStorage：不解释也不影响登录。
      }
    }

    let cancelled = false;
    void (async () => {
      const found = await discover();
      if (!found || cancelled) {
        return;
      }
      // 验不了签的清单不参与展示：老浏览器没有 Ed25519，
      // 把所有节点都列出来等于让用户挑一个我们无法确认身份的地址。
      if (!found.trusted) {
        return;
      }
      const list = await survey(found.manifest);
      if (!cancelled) {
        setCandidates(list);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const self = candidates.filter((c) => c.self)[0];
  const best = candidates.filter((c) => !c.self && c.reachable)[0];
  const multiNode = candidates.length > 1;

  function pick(c: Candidate) {
    setPickerOpen(false);
    if (c.self) {
      return;
    }
    // 登录前切节点不需要交接票（还没有会话），跳过去就是「选用它」。
    // 目标节点会重新加载整个应用、重新探测一遍网络，形成闭环。
    location.href = normalizeOrigin(c.node.api) + '/';
  }

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      const r = await api<LoginResponse>('/login', {
        method: 'POST',
        body: JSON.stringify({ username: username.trim(), password }),
      });
      setToken(r.token);
      setAccount(r.account);
      navigate(r.must_change_password ? '/change-password' : '/', { replace: true });
    } catch (err) {
      if (err instanceof ApiError && err.code === 'pending') {
        navigate('/pending', { replace: true });
      } else if (err instanceof ApiError && err.unreachable && multiNode) {
        // 连不上当前节点：这是最该把「其它服务器」摆到台面上的时刻。
        setPickerOpen(true);
        setError('这台服务器暂时连不上。可以换一台试试，或稍后再来。');
      } else {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-scene">
      <div className="auth-card">
        <div className="armband" aria-hidden="true" />
        <span className="logo-mark" aria-hidden="true">危</span>
        <h1>危险</h1>
        <p className="sub">Dangerous · {__APP_VERSION__}</p>
        {error && <div className="banner" data-kind="error">{error}</div>}
        <form className="form" onSubmit={onSubmit}>
          <label className="field">用户名
            <input value={username} onChange={(e) => setUsername(e.target.value)}
              autoComplete="username" required autoFocus />
          </label>
          <label className="field">密码
            <input type="password" value={password} onChange={(e) => setPassword(e.target.value)}
              autoComplete="current-password" required />
          </label>
          <button type="submit" className="btn-primary" disabled={busy}>登录</button>
        </form>

        {multiNode && (
          <div className="nodepick">
            <button type="button" className="nodepick-current"
              onClick={() => setPickerOpen((v) => !v)}
              aria-expanded={pickerOpen}>
              <span className="nodepick-dot" data-ok={!!(self && self.reachable)} aria-hidden="true" />
              <span className="nodepick-name">{self ? (self.node.name || self.node.id) : '当前服务器'}</span>
              <span className="nodepick-meta">{self ? describe(self) : ''}</span>
              <span className="nodepick-caret" aria-hidden="true">{pickerOpen ? '▴' : '▾'}</span>
            </button>
            {pickerOpen && (
              <ul className="nodepick-list">
                {candidates.map((c) => (
                  <li key={c.node.id}>
                    <button type="button" className="nodepick-item"
                      onClick={() => pick(c)} aria-current={c.self ? 'true' : undefined}>
                      <span className="nodepick-name">{c.node.name || c.node.id}</span>
                      <span className="nodepick-meta">{describe(c)}</span>
                      {c.self && <span className="nodepick-tag">当前</span>}
                      {!c.self && best && c.node.id === best.node.id && (
                        <span className="nodepick-tag" data-tone="rec">推荐</span>
                      )}
                      {!c.reachable && <span className="nodepick-tag" data-tone="off">离线</span>}
                    </button>
                  </li>
                ))}
              </ul>
            )}
            {pickerOpen && (
              <p className="nodepick-note">
                不同服务器是同一个网络的成员，账号是通用的；换一台会重新加载页面。
              </p>
            )}
          </div>
        )}

        <p className="switch">还没有账号？<Link to="/register">注册</Link></p>
        {/* 「忘记密码」的出口只有一条：本站没有邮件 / 短信通道，
            自助找回必须绑手机号或邮箱，而这两样我们都没有。所以明写「找管理员」。 */}
        <p className="switch" style={{ marginTop: 8 }}>
          <button type="button" className="linklike" onClick={() => setForgotOpen((v) => !v)}>
            忘记密码？
          </button>
        </p>
        {forgotOpen && (
          <div className="forgot-note">
            本站不通过邮件或短信找回密码。请找任意一位管理员，在「用户处置 · 重置登录密码」里
            为你生成一次性口令；用该口令登录后会要求你立即设置新密码。
          </div>
        )}
        <SiteFiling />
      </div>
    </div>
  );
}
