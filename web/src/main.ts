// v0.3.0 前端：登录 / 注册 / 等待审批 / 首登改密 / 管理员审批。
// 所有外部数据一律走 textContent 写入，避免 XSS；凭据只存 token，密码不落 localStorage。

interface AccountView {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
  status: string;
  role: string;
  is_admin: boolean;
}

interface MeResponse extends AccountView {
  must_change_password: boolean;
}

interface PendingItem extends AccountView {
  phone: string;
  created_at: string;
}

class ApiError extends Error {
  code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

interface ApiErrorBody {
  error?: { code?: string; message?: string };
}

const TOKEN_KEY = 'dangerous.token';

function requireEl<T extends HTMLElement>(id: string): T {
  const el = document.querySelector<T>(`#${id}`);
  if (!el) {
    throw new Error(`#${id} not found`);
  }
  return el;
}

const banner = requireEl<HTMLDivElement>('banner');
const views = {
  login: requireEl<HTMLElement>('view-login'),
  register: requireEl<HTMLElement>('view-register'),
  pending: requireEl<HTMLElement>('view-pending'),
  changePassword: requireEl<HTMLElement>('view-change-password'),
  home: requireEl<HTMLElement>('view-home'),
};

function show(view: HTMLElement): void {
  for (const v of Object.values(views)) {
    v.hidden = v !== view;
  }
}

function showBanner(kind: 'error' | 'info', message: string): void {
  banner.dataset.kind = kind;
  banner.textContent = message;
  banner.hidden = false;
}

function hideBanner(): void {
  banner.hidden = true;
  banner.textContent = '';
}

function token(): string | null {
  return localStorage.getItem(TOKEN_KEY);
}

function setToken(t: string | null): void {
  if (t) {
    localStorage.setItem(TOKEN_KEY, t);
  } else {
    localStorage.removeItem(TOKEN_KEY);
  }
}

async function api<T>(path: string, opts: RequestInit = {}): Promise<T> {
  const t = token();
  const res = await fetch('/api/v1' + path, {
    ...opts,
    headers: {
      'Content-Type': 'application/json',
      ...(t ? { Authorization: `Bearer ${t}` } : {}),
      ...(opts.headers || {}),
    },
  });
  if (res.status === 204) {
    return undefined as T;
  }
  const data = (await res.json().catch(() => ({}))) as ApiErrorBody & Record<string, unknown>;
  if (!res.ok) {
    const code = data.error?.code ?? 'http_error';
    const message = data.error?.message ?? `HTTP ${res.status}`;
    throw new ApiError(code, message);
  }
  return data as T;
}

const statusLabel: Record<string, string> = {
  active: '已通过',
  pending: '待审批',
  rejected: '已拒绝',
  disabled: '已封禁',
};

const roleLabel: Record<string, string> = {
  admin: '管理员',
  approver: '审批员',
  user: '普通用户',
};

// ── 登录 ────────────────────────────────────────────────────

async function handleLogin(e: SubmitEvent): Promise<void> {
  e.preventDefault();
  const btn = requireEl<HTMLButtonElement>('login-btn');
  btn.disabled = true;
  hideBanner();
  const username = (requireEl<HTMLInputElement>('login-username')).value.trim();
  const password = (requireEl<HTMLInputElement>('login-password')).value;
  try {
    const r = await api<{ token: string; account: AccountView; must_change_password: boolean }>('/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    });
    setToken(r.token);
    if (r.must_change_password) {
      show(views.changePassword);
    } else {
      enterHome(r.account);
    }
  } catch (err) {
    if (err instanceof ApiError && err.code === 'pending') {
      show(views.pending);
      showBanner('info', err.message);
    } else {
      showBanner('error', err instanceof Error ? err.message : String(err));
    }
  } finally {
    btn.disabled = false;
  }
}

// ── 注册 ────────────────────────────────────────────────────

async function handleRegister(e: SubmitEvent): Promise<void> {
  e.preventDefault();
  const btn = requireEl<HTMLButtonElement>('register-btn');
  btn.disabled = true;
  hideBanner();
  const genderSel = requireEl<HTMLSelectElement>('reg-gender');
  const gender = genderSel.value === '' ? undefined : Number(genderSel.value);
  const payload = {
    username: (requireEl<HTMLInputElement>('reg-username')).value.trim(),
    password: (requireEl<HTMLInputElement>('reg-password')).value,
    phone: (requireEl<HTMLInputElement>('reg-phone')).value.trim(),
    nickname: (requireEl<HTMLInputElement>('reg-nickname')).value.trim(),
    gender,
  };
  try {
    await api<{ status: string }>('/register', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
    show(views.pending);
    showBanner('info', '注册已提交，等待管理员批准。');
    (requireEl<HTMLFormElement>('register-form')).reset();
  } catch (err) {
    showBanner('error', err instanceof Error ? err.message : String(err));
  } finally {
    btn.disabled = false;
  }
}

// ── 改密 ────────────────────────────────────────────────────

async function handleChangePassword(e: SubmitEvent): Promise<void> {
  e.preventDefault();
  const btn = requireEl<HTMLButtonElement>('cp-btn');
  btn.disabled = true;
  hideBanner();
  try {
    await api<undefined>('/change-password', {
      method: 'POST',
      body: JSON.stringify({
        old_password: (requireEl<HTMLInputElement>('cp-old')).value,
        new_password: (requireEl<HTMLInputElement>('cp-new')).value,
      }),
    });
    await restore();
  } catch (err) {
    showBanner('error', err instanceof Error ? err.message : String(err));
  } finally {
    btn.disabled = false;
  }
}

// ── 主页 ────────────────────────────────────────────────────

function enterHome(account: AccountView): void {
  requireEl<HTMLElement>('me-username').textContent = account.username;
  requireEl<HTMLElement>('me-nickname').textContent = account.nickname || '—';
  requireEl<HTMLElement>('me-status').textContent = statusLabel[account.status] ?? account.status;
  requireEl<HTMLElement>('me-role').textContent = roleLabel[account.role] ?? account.role;
  const canApprove = account.is_admin || account.role === 'approver';
  requireEl<HTMLElement>('review-panel').hidden = !canApprove;
  requireEl<HTMLElement>('role-panel').hidden = !account.is_admin;
  show(views.home);
  hideBanner();
  if (canApprove) {
    void loadPending();
  }
}

async function handleSetRole(e: SubmitEvent): Promise<void> {
  e.preventDefault();
  const btn = requireEl<HTMLButtonElement>('role-btn');
  btn.disabled = true;
  hideBanner();
  try {
    await api<{ status: string }>('/admin/set-role', {
      method: 'POST',
      body: JSON.stringify({
        username: (requireEl<HTMLInputElement>('role-username')).value.trim(),
        role: (requireEl<HTMLSelectElement>('role-select')).value,
      }),
    });
    showBanner('info', '角色已更新');
    (requireEl<HTMLFormElement>('role-form')).reset();
  } catch (err) {
    showBanner('error', err instanceof Error ? err.message : String(err));
  } finally {
    btn.disabled = false;
  }
}

async function loadPending(): Promise<void> {
  const list = requireEl<HTMLUListElement>('pending-list');
  try {
    const items = await api<PendingItem[]>('/admin/pending');
    list.textContent = '';
    if (items.length === 0) {
      const li = document.createElement('li');
      li.textContent = '暂无待审批申请';
      list.appendChild(li);
      return;
    }
    for (const it of items) {
      const li = document.createElement('li');

      const nameRow = document.createElement('div');
      nameRow.className = 'row';
      const nameK = document.createElement('span');
      nameK.className = 'k';
      nameK.textContent = '用户名';
      const nameV = document.createElement('span');
      nameV.textContent = it.username;
      nameRow.append(nameK, nameV);

      const phoneRow = document.createElement('div');
      phoneRow.className = 'row';
      const phoneK = document.createElement('span');
      phoneK.className = 'k';
      phoneK.textContent = '手机号';
      const phoneV = document.createElement('span');
      phoneV.textContent = it.phone || '—';
      phoneRow.append(phoneK, phoneV);

      const actions = document.createElement('div');
      actions.className = 'actions';
      const approve = document.createElement('button');
      approve.type = 'button';
      approve.className = 'approve';
      approve.textContent = '批准';
      approve.addEventListener('click', () => void review(it.username, 'approve'));
      const reject = document.createElement('button');
      reject.type = 'button';
      reject.className = 'reject';
      reject.textContent = '拒绝';
      reject.addEventListener('click', () => void review(it.username, 'reject'));
      actions.append(approve, reject);

      li.append(nameRow, phoneRow, actions);
      list.appendChild(li);
    }
  } catch (err) {
    showBanner('error', err instanceof Error ? err.message : String(err));
  }
}

async function review(username: string, action: string): Promise<void> {
  try {
    await api<{ status: string }>('/admin/review', {
      method: 'POST',
      body: JSON.stringify({ username, action }),
    });
    await loadPending();
  } catch (err) {
    showBanner('error', err instanceof Error ? err.message : String(err));
  }
}

// ── 登出 / 恢复 ─────────────────────────────────────────────

async function handleLogout(): Promise<void> {
  try {
    await api<undefined>('/logout', { method: 'POST' });
  } catch {
    // 忽略登出接口错误，本地照常清除。
  }
  setToken(null);
  show(views.login);
  hideBanner();
}

async function restore(): Promise<void> {
  if (!token()) {
    show(views.login);
    return;
  }
  try {
    const me = await api<MeResponse>('/me');
    if (me.must_change_password) {
      show(views.changePassword);
      return;
    }
    enterHome(me);
  } catch {
    setToken(null);
    show(views.login);
  }
}

// ── 事件绑定 ────────────────────────────────────────────────

requireEl<HTMLFormElement>('login-form').addEventListener('submit', (e) => void handleLogin(e));
requireEl<HTMLFormElement>('register-form').addEventListener('submit', (e) => void handleRegister(e));
requireEl<HTMLFormElement>('cp-form').addEventListener('submit', (e) => void handleChangePassword(e));
requireEl<HTMLFormElement>('role-form').addEventListener('submit', (e) => void handleSetRole(e));
requireEl<HTMLButtonElement>('logout').addEventListener('click', () => void handleLogout());
requireEl<HTMLButtonElement>('pending-logout').addEventListener('click', () => {
  setToken(null);
  show(views.login);
  hideBanner();
});
requireEl<HTMLElement>('to-register').addEventListener('click', () => {
  show(views.register);
  hideBanner();
});
requireEl<HTMLElement>('to-login').addEventListener('click', () => {
  show(views.login);
  hideBanner();
});

void restore();
