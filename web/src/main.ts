// v0.1.0 前端骨架：只探测后端健康状态，不含任何界面业务逻辑。
// 类型契约后续由 proto/api/v1 生成，避免前后端手写重复定义。

interface HealthResponse {
  status: string;
  version: string;
  go_version: string;
}

const statusEl = document.querySelector<HTMLParagraphElement>('#status');
if (!statusEl) {
  throw new Error('#status not found');
}

async function checkHealth(): Promise<void> {
  try {
    const res = await fetch('/api/healthz', { cache: 'no-store' });
    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }
    const data = (await res.json()) as HealthResponse;
    statusEl.textContent = `后端在线 · ${data.version} · ${data.go_version}`;
    statusEl.dataset.state = 'ok';
  } catch (err) {
    const reason = err instanceof Error ? err.message : String(err);
    statusEl.textContent = `后端未连接（${reason}）`;
    statusEl.dataset.state = 'down';
  }
}

void checkHealth();
