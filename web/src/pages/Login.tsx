import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, ApiError, setToken } from '../api';
import { useAuth } from '../auth';
import { SiteFiling } from '../components/SiteFiling';
import LoginApkEntry from '../components/LoginApkEntry';
import {
  DIRECTORY_STALE_DAYS,
  SWITCH_ERROR_KEY,
  describe,
  fetchSeedManifests,
  importDirectory,
  normalizeOrigin,
  parseServerOrigin,
  readManualNodes,
  rememberManualNode,
  takeNodeDownNotice,
  discover,
  survey,
  type Candidate,
} from '../nodes';
import { loadStatus } from '../federation';
import { SEED_NODES } from '../seed-nodes';
import type { LoginResponse } from '../types';

/**
 * 一次性展示的「服务器列表」：导入的目录、种子节点拉来的目录、以及
 * 「当前这台知道但验不了签」的清单，共用同一块 UI（标题不同）。
 *
 * trusted 只影响文案与是否允许自动跳转 —— 展示逻辑完全一样，
 * 因为「验不了签」不等于「不能给用户看」：老浏览器（iOS 11–13 / 老 X5）
 * 根本没有 Ed25519，一律拒展示等于把这些设备上的选点能力整个关掉。
 */
interface ExtraList {
  title: string;
  candidates: Candidate[];
  trusted: boolean;
}

/** 读本地文件（FileReader 在 iOS 11 / Android 5 / X5 都支持，零依赖）。 */
function readFileText(file: File): Promise<string> {
  return new Promise<string>((resolve, reject) => {
    try {
      const reader = new FileReader();
      reader.onload = () => {
        resolve(typeof reader.result === 'string' ? reader.result : '');
      };
      reader.onerror = () => {
        reject(new Error('读取文件失败'));
      };
      reader.readAsText(file);
    } catch {
      reject(new Error('这个浏览器不支持读取文件，请改用粘贴框'));
    }
  });
}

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

  // ── 找不到服务器时的自救入口（v0.42.0 / P0）─────────────
  // 三条路：手动填地址、导入目录文件（选文件 / 粘贴）、问内置种子节点。
  // 全部**默认收起**：正常用户一辈子不需要看到它，而多一个常驻输入框
  // 就会让人以为「这里要填点什么才能登录」。
  const [toolsOpen, setToolsOpen] = useState(false);
  const [extra, setExtra] = useState<ExtraList | null>(null);
  const [extraErr, setExtraErr] = useState('');
  const [extraNote, setExtraNote] = useState('');
  const [importBusy, setImportBusy] = useState(false);
  const [seedBusy, setSeedBusy] = useState(false);

  // 手动地址
  const [manual, setManual] = useState('');
  const [manualErr, setManualErr] = useState('');
  const [manualBusy, setManualBusy] = useState(false);
  /** 已经探过、确认没响应、正在等用户二次确认的地址。 */
  const [pendingOrigin, setPendingOrigin] = useState('');
  const [history, setHistory] = useState<string[]>(() => readManualNodes());

  // 粘贴框：微信 X5 选 .json 文件不可靠，粘贴是实际可用的那条路。
  const [pasteText, setPasteText] = useState('');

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
      // 同源优先问节点花名册（一次请求拿到全网络负载）；拉不到会自动退回逐台探测。
      const list = await survey(found.manifest, { base: '' });
      if (cancelled) {
        return;
      }
      if (found.trusted) {
        // 验过签：走原来的多节点下拉（可自动推荐、可点选跳转）。
        setCandidates(list);
        return;
      }
      // 验不了签（老浏览器没有 Ed25519）或内容对不上：**不参与自动选点**，
      // 但仍然列出来供人工点选。老设备因此从「完全没有选点」变成
      // 「看得见、要自己点一下」，这是 PRD §2.4 明确要求的放宽。
      const others = list.filter((c) => !c.self);
      if (others.length === 0) {
        // 网络里只有自己一台：没有任何可选项，不要平白展开一块面板。
        return;
      }
      setExtra({
        title: found.verify === 'unsupported' ? '这台服务器知道的其它服务器（本浏览器无法校验）' : '这台服务器知道的其它服务器（未通过校验）',
        candidates: list,
        trusted: false,
      });
      setToolsOpen(true);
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
      } else if (err instanceof ApiError && err.unreachable && (multiNode || !!extra)) {
        // 连不上当前节点：这是最该把「其它服务器」摆到台面上的时刻。
        setPickerOpen(true);
        setToolsOpen(true);
        setError('这台服务器暂时连不上。可以换一台试试，或稍后再来。');
      } else {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setBusy(false);
    }
  }

  // ── 手动地址 ────────────────────────────────────────────

  function goTo(origin: string) {
    rememberManualNode(origin);
    setHistory(readManualNodes());
    location.href = origin + '/';
  }

  async function onManualGo() {
    const check = parseServerOrigin(manual);
    if (!check.ok) {
      setManualErr(check.error);
      setPendingOrigin('');
      return;
    }
    setManualErr('');
    // 已经确认过「没响应」：这一次点击就是用户明确同意，不再探测。
    if (pendingOrigin === check.origin) {
      goTo(check.origin);
      return;
    }
    setManualBusy(true);
    const status = await loadStatus(check.origin, 2500);
    setManualBusy(false);
    if (status) {
      goTo(check.origin);
      return;
    }
    // 探不通也**不拦**：用户明确指定的地址 > 我们的探测（PRD §2.2(a)）。
    // 但要先问一次，因为「拼错一个字母」比「节点刚好在重启」常见得多。
    setPendingOrigin(check.origin);
  }

  // ── 导入目录文件 ────────────────────────────────────────

  async function applyDirectoryText(text: string) {
    setExtraErr('');
    setExtraNote('');
    setImportBusy(true);
    try {
      const parsed = await importDirectory(text);
      if (!parsed.ok) {
        setExtraErr(parsed.error);
        setExtra(null);
        return;
      }
      // 花名册形状的文件里，retired 是后端算好的；直接透传，别自己再拼一遍条件。
      const list = await survey(parsed.dir.manifest, { skip: parsed.dir.retired });
      setExtra({ title: '来自目录文件', candidates: list, trusted: parsed.trusted });

      if (!parsed.trusted) {
        // 🔴 绝不自动跳：自动跳到一份未验签文件指定的地址，等于把钓鱼入口
        // 做成了功能。这里只列表 + 标「未校验」，让用户自己点。
        setExtraErr(
          parsed.dir.kind === 'roster'
            ? '这是一份「节点花名册」——它本来就不带签名（只有服务器自己的清单才签名）。下面的地址标着「未校验」，请确认来源后再点选。'
            : parsed.verify === 'unsupported'
              ? '这个浏览器没有 Ed25519，无法校验这份文件。下面的地址标着「未校验」，请确认文件来源后再点选。'
              : '这份文件没有通过校验（内容可能被改过，或不是同一个网络）。下面的地址标着「未校验」，请确认来源后再点选。',
        );
        return;
      }

      if (parsed.dir.ageDays >= DIRECTORY_STALE_DAYS) {
        setExtraNote(`这份目录是 ${parsed.dir.ageDays} 天前导出的，服务器可能已经变了。`);
      }

      // 验过签：允许自动挑一台（PRD §2.3 验收 6）。挑的是「不是自己、而且探测通了」
      // 的第一台，而不是分数最高的第一台 —— 首开用户的目标是「尽快能登」。
      const target = list.filter((c) => !c.self && c.reachable)[0];
      if (!target) {
        if (list.length === 0) {
          setExtraErr('文件里的服务器地址都不可用。');
        } else {
          setExtraErr('文件里的服务器现在都探测不到，可以直接点一个试试。');
        }
        return;
      }
      setExtraNote(`目录已通过校验，正在前往「${target.node.name || target.node.id}」…`);
      const targetOrigin = normalizeOrigin(target.node.api);
      rememberManualNode(targetOrigin);
      window.setTimeout(() => {
        location.href = targetOrigin + '/';
      }, 500);
    } finally {
      setImportBusy(false);
    }
  }

  async function onFileChange(file: File | null) {
    if (!file) {
      return;
    }
    try {
      const text = await readFileText(file);
      await applyDirectoryText(text);
    } catch (err) {
      setExtraErr(err instanceof Error ? err.message : '读取文件失败');
    }
  }

  // ── 内置种子节点 ────────────────────────────────────────

  async function onSeeds() {
    setExtraErr('');
    setExtraNote('');
    setSeedBusy(true);
    try {
      const seeds = await fetchSeedManifests(4000);
      const alive = seeds.filter((s) => s.manifest);
      if (alive.length === 0) {
        setExtra(null);
        setExtraErr(
          seeds.length === 0
            ? '没有内置的种子节点。'
            : '内置的种子节点都连不上（可能是你的网络断了）。',
        );
        return;
      }
      const first = alive[0];
      const manifest = first.manifest;
      if (!manifest) {
        return;
      }
      const list = await survey(manifest, { base: first.seed });
      setExtra({
        title: `来自种子节点（${first.trusted ? '已校验' : '未校验'}）`,
        candidates: list,
        trusted: first.trusted,
      });
      if (!first.trusted) {
        setExtraErr(
          first.verify === 'unsupported'
            ? '种子节点有响应，但本浏览器无法校验它的清单，下面的地址需要你确认后再点。'
            : '种子节点的清单没有通过校验，下面的地址需要你确认后再点。',
        );
        return;
      }
      if (list.length === 0) {
        setExtraErr('种子节点的清单里没有可用的服务器。');
      }
    } finally {
      setSeedBusy(false);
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

        <LoginApkEntry />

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

        {/* ── 找不到服务器？手动指定 / 导入目录文件（v0.42.0）────────────
            「连不上」的两种形态在这页要分开处理：
              · 页面能开（后端挂了）→ 这里的三条路都能用；
              · 页面都开不出来 → 由 index.html 的内联 ES5 救援页兜住。 */}
        <div className="server-tools">
          <button type="button" className="server-toggle"
            onClick={() => setToolsOpen((v) => !v)} aria-expanded={toolsOpen}>
            {toolsOpen ? '收起服务器设置' : '找不到服务器？手动指定或导入目录文件'}
          </button>

          {toolsOpen && (
            <div className="server-panel">
              {/* 1) 手动填地址 */}
              <div className="server-block">
                <p className="server-block-title">手动填写服务器地址</p>
                <div className="server-row">
                  <input
                    value={manual}
                    onChange={(e) => { setManual(e.target.value); setManualErr(''); setPendingOrigin(''); }}
                    placeholder="https://example.com"
                    inputMode="url"
                    autoCapitalize="off"
                    autoCorrect="off"
                    spellCheck={false}
                    aria-label="服务器地址"
                  />
                  <button type="button" className="server-go"
                    onClick={() => { void onManualGo(); }} disabled={manualBusy}>
                    {manualBusy ? '探测中…' : '前往'}
                  </button>
                </div>
                <p className="server-hint">
                  只填到域名或 IP，不要带路径。公网必须用 https；内网的
                  localhost / 10. / 192.168. / 172.16-31. 可以用 http。
                </p>
                {manualErr && <div className="banner" data-kind="error">{manualErr}</div>}
                {pendingOrigin && (
                  <div className="banner" data-kind="warn">
                    这个地址现在没有响应（可能刚好在重启，也可能拼错了）。仍要前往吗？
                    <button type="button" className="linklike server-confirm"
                      onClick={() => goTo(pendingOrigin)}>
                      仍要前往
                    </button>
                  </div>
                )}
                {history.length > 0 && (
                  <div className="server-chips">
                    {history.map((h) => (
                      <button key={h} type="button" className="server-chip"
                        onClick={() => setManual(h)}>
                        {h.replace(/^https?:\/\//, '')}
                      </button>
                    ))}
                  </div>
                )}
              </div>

              {/* 2) 导入目录文件：选文件 + 粘贴（微信 X5 里粘贴才是能用的那条路） */}
              <div className="server-block">
                <p className="server-block-title">加载别人给你的目录文件（.json）</p>
                <input type="file" accept=".json,application/json" className="server-file"
                  disabled={importBusy}
                  onChange={(e) => {
                    const files = e.target.files;
                    void onFileChange(files && files.length > 0 ? files[0] : null);
                  }} />
                <textarea
                  className="server-paste"
                  rows={3}
                  value={pasteText}
                  onChange={(e) => setPasteText(e.target.value)}
                  placeholder="微信里选不到文件时，把目录文件的内容粘贴到这里"
                />
                <button type="button" className="server-go server-go-wide"
                  disabled={importBusy}
                  onClick={() => { void applyDirectoryText(pasteText); }}>
                  {importBusy ? '解析中…' : '解析粘贴内容'}
                </button>
              </div>

              {/* 3) 问内置种子节点（仅在部署时注入了外部种子时显示；默认无硬编码种子） */}
              {SEED_NODES.length > 0 && (
                <div className="server-block">
                  <p className="server-block-title">或者问内置的种子节点</p>
                  <button type="button" className="server-go server-go-wide"
                    onClick={() => { void onSeeds(); }} disabled={seedBusy}>
                    {seedBusy ? '正在联系…' : '从内置种子节点拉取服务器列表'}
                  </button>
                </div>
              )}

              {extraErr && <div className="banner" data-kind="error">{extraErr}</div>}
              {extraNote && <div className="banner" data-kind="info">{extraNote}</div>}

              {extra && extra.candidates.length > 0 && (
                <div className="server-block">
                  <p className="server-block-title">{extra.title}</p>
                  <ul className="server-list">
                    {extra.candidates.map((c) => (
                      <li key={c.node.id + c.node.api}>
                        <button type="button" className="server-item"
                          onClick={() => pick(c)}>
                          <span className="server-item-name">{c.node.name || c.node.id}</span>
                          <span className="server-item-api">{normalizeOrigin(c.node.api)}</span>
                          {c.self && <span className="nodepick-tag">当前</span>}
                          {!extra.trusted && <span className="nodepick-tag" data-tone="unverified">未校验</span>}
                          {!c.reachable && <span className="nodepick-tag" data-tone="off">未探通</span>}
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          )}
        </div>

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
