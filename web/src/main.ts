// v0.2.0 前端状态页：轮询后端 /api/healthz，展示版本、运行时、数据库与检查时间。
// 所有外部数据一律走 textContent 写入，避免 XSS；类型契约后续由 proto/api/v1 生成。

interface HealthResponse {
  status: string;
  version: string;
  go_version: string;
  database: string;
  time: string;
}

function requireEl<T extends HTMLElement>(id: string): T {
  const el = document.querySelector<T>(`#${id}`);
  if (!el) {
    throw new Error(`#${id} not found`);
  }
  return el;
}

// 返回类型为非 null，异步闭包内无需再做空值收窄（TS strict 下会报 TS18047）。
const banner = requireEl<HTMLDivElement>('banner');
const serviceEl = requireEl<HTMLElement>('service');
const runtimeEl = requireEl<HTMLElement>('runtime');
const databaseEl = requireEl<HTMLElement>('database');
const checkedEl = requireEl<HTMLElement>('checked');
const refreshBtn = requireEl<HTMLButtonElement>('refresh');

const dbLabel: Record<string, string> = {
  up: '已连接',
  down: '不可达',
  disabled: '未配置',
};

function formatTime(raw: string): string {
  const t = new Date(raw);
  return Number.isNaN(t.getTime()) ? raw : t.toLocaleString('zh-CN', { hour12: false });
}

function render(data: HealthResponse): void {
  const down = data.database === 'down';
  banner.dataset.state = down ? 'down' : 'ok';
  banner.textContent = down
    ? `数据库不可达 · 服务 ${data.status}`
    : `后端在线 · 服务 ${data.status}`;
  serviceEl.textContent = `${data.status} · ${data.version}`;
  runtimeEl.textContent = data.go_version;
  databaseEl.textContent = dbLabel[data.database] ?? data.database;
  checkedEl.textContent = formatTime(data.time);
  refreshBtn.disabled = false;
}

function renderFailure(reason: string): void {
  banner.dataset.state = 'down';
  banner.textContent = `后端未连接（${reason}）`;
  serviceEl.textContent = '—';
  runtimeEl.textContent = '—';
  databaseEl.textContent = '—';
  checkedEl.textContent = formatTime(new Date().toISOString());
  refreshBtn.disabled = false;
}

async function checkHealth(): Promise<void> {
  refreshBtn.disabled = true;
  try {
    const res = await fetch('/api/healthz', { cache: 'no-store' });
    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }
    render((await res.json()) as HealthResponse);
  } catch (err) {
    renderFailure(err instanceof Error ? err.message : String(err));
  }
}

refreshBtn.addEventListener('click', () => void checkHealth());
void checkHealth();
// 每 15 秒刷新一次，页面隐藏时跳过，减少无效请求。
setInterval(() => {
  if (!document.hidden) {
    void checkHealth();
  }
}, 15000);
