// 我的二维码页：调用真实的 GET /api/v1/me/qrcode 取名片数据，
// 用 qrcode 库把 payload 编码成**可扫描**的 QR 矩阵并渲染为 SVG（不是装饰方块）。
import { useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import * as QRCode from 'qrcode';
import { api } from '../../api';
import type { QrcodeResponse } from '../../types';
import SubPage from '../SubPage';

interface QrMatrix {
  total: number;
  cells: ReactNode[];
}

/** 把 payload 编码成 QR Code Model 2 矩阵（byte 模式 + M 级纠错 + 4 模块静区）。 */
function buildQrMatrix(payload: string): QrMatrix | null {
  try {
    const qr = QRCode.create(payload, { errorCorrectionLevel: 'M' });
    const size = qr.modules.size;
    const quiet = 4;
    const total = size + quiet * 2;
    const cells: ReactNode[] = [];
    for (let row = 0; row < size; row += 1) {
      for (let col = 0; col < size; col += 1) {
        if (qr.modules.data[row * size + col] === 1) {
          cells.push(<rect key={`${row}-${col}`} x={col + quiet} y={row + quiet} width={1} height={1} />);
        }
      }
    }
    return { total, cells };
  } catch {
    return null;
  }
}

function QrSvg({ payload }: { payload: string }) {
  const matrix = useMemo<QrMatrix | null>(() => buildQrMatrix(payload), [payload]);
  if (!matrix) {
    return <div className="banner" data-kind="error">二维码生成失败，请返回重试</div>;
  }
  return (
    <svg
      className="qr-svg"
      viewBox={`0 0 ${matrix.total} ${matrix.total}`}
      role="img"
      aria-label="我的账号二维码"
      shapeRendering="crispEdges"
    >
      <rect width={matrix.total} height={matrix.total} fill="#ffffff" />
      <g fill="#000000">{matrix.cells}</g>
    </svg>
  );
}

export default function QrcodePage({ onBack }: { onBack: () => void }) {
  const [data, setData] = useState<QrcodeResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  async function load() {
    setLoading(true);
    setError('');
    try {
      setData(await api<QrcodeResponse>('/me/qrcode'));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void load();
  }, []);

  const displayName = data ? (data.nickname || data.username) : '';
  const avatarText = displayName.charAt(0).toUpperCase();

  return (
    <SubPage
      title="我的二维码"
      onBack={onBack}
      right={
        <button type="button" className="sub-action" onClick={() => void load()} disabled={loading}>
          {loading ? '刷新中…' : '刷新'}
        </button>
      }
    >
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {loading && !data && !error && <div className="empty">加载中…</div>}
      {data && (
        <div className="qr-card">
          <div className="qr-card-head">
            <div className="avatar qr-avatar" aria-hidden="true">{avatarText}</div>
            <div className="qr-card-info">
              <div className="qr-name">{displayName}</div>
              <div className="qr-uname">微信号：{data.username}</div>
            </div>
          </div>
          <div className="qr-canvas">
            <QrSvg payload={data.payload} />
          </div>
          <div className="qr-tip">扫描二维码可获取我的账号名片</div>
          <div className="qr-payload">{data.payload}</div>
        </div>
      )}
      <p className="profile-tip">
        名片内容来自服务端 /me/qrcode，仅包含用户名与昵称，不含手机号、密码或登录凭据。
      </p>
    </SubPage>
  );
}
