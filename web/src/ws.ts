// WebSocket 客户端：严格对齐 server/internal/ws/frame.go（§4.4 / §8.4）。
// 外层帧：{v:1, type, ts, data}；指数退避重连；心跳 watchdog；连接后由 RealtimeProvider 处理业务帧。
import { getWsTicket, getDeviceKey } from './api';
import type {
  MessageView,
  PublicUser,
  RoomView,
  FriendRequestView,
  RoomInvitationView,
  MuteView,
} from './types';

export type WsState = 'connecting' | 'open' | 'reconnecting' | 'closed';

export interface HelloData {
  server_time: string;
  heartbeat_interval: number;
  account_id: number;
  device_id: string;
}
export interface SyncStartData {
  window_days: number;
  batch_limit: number;
  total: number;
}
export interface SyncBatchData {
  seq: number;
  messages: MessageView[];
  has_more: boolean;
  next_cursor: number;
}
export interface SyncEndData {
  delivered_count: number;
}
export interface SendAckData {
  client_msg_id: string;
  message_id: string;
  created_at: string;
}
export interface AckData {
  message_ids: string[];
}
export interface PingData {
  ts: string;
}
export interface SyncRequestData {
  cursor?: number | null;
}
export interface NoticeData {
  event: string;
  payload: unknown;
}
export interface ErrorData {
  code: string;
  message: string;
}

export interface WsFrame {
  v: number;
  type: string;
  ts: string;
  data: unknown;
}

export interface WsHandlers {
  onState?: (s: WsState) => void;
  onFrame: (frame: WsFrame) => void;
}

export interface WsHandle {
  send: (type: string, data: unknown) => void;
  close: () => void;
}

const MAX_BACKOFF_MS = 30000;
const BASE_BACKOFF_MS = 1000;

function wsBaseUrl(): string {
  // 开发环境由 Vite 代理 /api 的 ws（vite.config.ts ws:true）；
  // 生产由 nginx 反代，同源即可（prod 域即 <N0_PUBLIC_HOST>，location.host 一致）。
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${window.location.host}/api/v1/ws`;
}

/**
 * 建立并维护一个带指数退避重连的 WS 连接。
 * - 连接前先取一次性 ticket（30s TTL、单次消费）。
 * - 收到 ping 立即回 pong；watchdog 超过 2×心跳无任意帧则判定断线重连。
 * - 重连后由上游（RealtimeProvider）发 sync_request 拉增量（cursor = 已见最大消息 id）。
 * device_id 使用持久化本地 uuid（见 api.getDeviceKey）。
 */
export function connectWs(handlers: WsHandlers): WsHandle {
  let ws: WebSocket | null = null;
  let closed = false;
  let retries = 0;
  let heartbeatIntervalMs = 25000;
  let lastFrameAt = Date.now();
  let watchdog: number | undefined;
  let reconnectTimer: number | undefined;

  const setState = (s: WsState) => handlers.onState?.(s);

  const clearWatchdog = () => {
    if (watchdog !== undefined) {
      window.clearInterval(watchdog);
      watchdog = undefined;
    }
  };

  const startWatchdog = () => {
    clearWatchdog();
    watchdog = window.setInterval(() => {
      if (Date.now() - lastFrameAt > heartbeatIntervalMs * 2) {
        // 长时间无任何帧，视为断线。
        if (ws) ws.close();
      }
    }, heartbeatIntervalMs);
  };

  const sendRaw = (type: string, data: unknown) => {
    const payload = JSON.stringify({ v: 1, type, ts: new Date().toISOString(), data });
    if (ws && ws.readyState === WebSocket.OPEN) {
      try {
        ws.send(payload);
      } catch {
        /* 发送失败由 onclose 触发重连 */
      }
    }
  };

  const scheduleReconnect = () => {
    if (closed) return;
    const delay = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** Math.min(retries, 30));
    retries += 1;
    setState('reconnecting');
    if (reconnectTimer !== undefined) window.clearTimeout(reconnectTimer);
    reconnectTimer = window.setTimeout(open, delay);
  };

  async function open() {
    if (closed) return;
    setState(retries === 0 ? 'connecting' : 'reconnecting');
    let ticket: string;
    try {
      const t = await getWsTicket();
      ticket = t.ticket;
    } catch {
      scheduleReconnect();
      return;
    }
    const deviceKey = getDeviceKey();
    const url = `${wsBaseUrl()}?ticket=${encodeURIComponent(ticket)}&device_id=${encodeURIComponent(deviceKey)}`;
    let sock: WebSocket;
    try {
      sock = new WebSocket(url);
    } catch {
      scheduleReconnect();
      return;
    }
    ws = sock;

    sock.onopen = () => {
      retries = 0;
      setState('open');
    };
    sock.onmessage = (ev) => {
      lastFrameAt = Date.now();
      let frame: WsFrame;
      try {
        frame = JSON.parse(ev.data as string) as WsFrame;
      } catch {
        return;
      }
      if (frame.type === 'ping') {
        sendRaw('pong', { ts: frame.ts });
        return;
      }
      if (frame.type === 'hello') {
        const d = frame.data as HelloData;
        if (d.heartbeat_interval > 0) heartbeatIntervalMs = d.heartbeat_interval * 1000;
        startWatchdog();
      }
      handlers.onFrame(frame);
    };
    sock.onclose = () => {
      clearWatchdog();
      if (closed) {
        setState('closed');
        return;
      }
      scheduleReconnect();
    };
    sock.onerror = () => {
      // 错误后浏览器会触发 close，由 close 统一重连，无需额外动作。
      if (ws) ws.close();
    };
  }

  open();

  return {
    send: (type, data) => sendRaw(type, data),
    close: () => {
      closed = true;
      if (reconnectTimer !== undefined) window.clearTimeout(reconnectTimer);
      clearWatchdog();
      setState('closed');
      if (ws) ws.close();
      ws = null;
    },
  };
}

// 仅用于帧 data 的窄化提示（避免 any 散落调用处）。
export type {
  PublicUser,
  RoomView,
  FriendRequestView,
  RoomInvitationView,
  MuteView,
};
