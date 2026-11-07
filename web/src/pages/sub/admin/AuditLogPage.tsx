// 管理后台 · 操作日志：GET /admin/audit 列表 + 按动作 / 操作者筛选。
// P1：审计页内嵌「合规查看消息 / 图片」（GET /admin/messages、GET /admin/images/{blob_id}）。
import { useCallback, useEffect, useState } from 'react';
import { api, apiBlob, ApiError } from '../../../api';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import type { AuditRecord, PublicUser } from '../../../types';

const PAGE_SIZE = 20;

const ACTION_LABEL: Record<string, string> = {
  approve: '通过审批',
  reject: '拒绝审批',
  disable: '封禁',
  enable: '解封',
  set_role: '设置角色',
  soft_delete: '软删',
  restore: '恢复',
  hard_delete: '硬删',
  mute: '禁言',
  unmute: '解除禁言',
  term_create: '新增词条',
  term_update: '更新词条',
  term_enable: '启用词条',
  term_disable: '停用词条',
  term_delete: '删除词条',
  term_import_preset: '导入预置词库',
  message_view: '查看消息',
  image_view: '查看图片',
  room_dissolve: '解散聊天群',
  room_member_remove: '移除成员',
  room_transfer: '转让聊天群',
};

function who(u: PublicUser | null): string {
  if (!u) return '系统';
  return u.nickname || u.username;
}

export default function AuditLogPage() {
  const nav = useSubNav();
  const [records, setRecords] = useState<AuditRecord[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);

  const [action, setAction] = useState('');
  const [actor, setActor] = useState('');

  const [compliance, setCompliance] = useState('');
  const [complianceOpen, setComplianceOpen] = useState(false);
  const [imgBlobId, setImgBlobId] = useState('');
  const [imgUrl, setImgUrl] = useState<string | null>(null);
  const [imgExpired, setImgExpired] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const qs = new URLSearchParams();
      qs.set('page', String(page));
      qs.set('limit', String(PAGE_SIZE));
      if (action) qs.set('action', action);
      if (actor) qs.set('actor', actor);
      const data = await api<{ records: AuditRecord[]; total: number }>(`/admin/audit?${qs.toString()}`);
      setRecords(data.records);
      setTotal(data.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [page, action, actor]);

  useEffect(() => {
    void load();
  }, [load]);

  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  async function openCompliance() {
    setError('');
    try {
      const data = await api<unknown>('/admin/messages');
      setCompliance(JSON.stringify(data, null, 2).slice(0, 4000));
      setComplianceOpen(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function viewImage() {
    const id = imgBlobId.trim();
    if (!id) return;
    setError('');
    setImgExpired(false);
    try {
      const blob = await apiBlob(`/admin/images/${id}`);
      setImgUrl(URL.createObjectURL(blob));
    } catch (e) {
      if (e instanceof ApiError && e.code === 'image_expired') setImgExpired(true);
      else setError(e instanceof Error ? e.message : String(e));
    }
  }

  return (
    <SubPage title="操作日志" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="filter-bar">
        <select value={action} onChange={(e) => { setAction(e.target.value); setPage(1); }}>
          <option value="">全部动作</option>
          {Object.keys(ACTION_LABEL).map((a) => <option key={a} value={a}>{ACTION_LABEL[a]}</option>)}
        </select>
        <input className="filter-actor" placeholder="操作者 ID" inputMode="numeric" value={actor} onChange={(e) => { setActor(e.target.value); setPage(1); }} />
      </div>

      {loading && records.length === 0 ? (
        <div className="empty">加载中…</div>
      ) : records.length === 0 ? (
        <div className="empty"><div className="big">暂无日志记录</div></div>
      ) : (
        <div className="audit-list">
          {records.map((r) => (
            <div className="audit-item" key={r.id}>
              <div className="audit-head">
                <span className="audit-action">{ACTION_LABEL[r.action] ?? r.action}</span>
                <span className="audit-time">{r.created_at}</span>
              </div>
              <div className="audit-body">
                <span>操作者：{who(r.admin)}</span>
                <span>对象：{who(r.target)}</span>
              </div>
              {r.note && <div className="audit-note">备注：{r.note}</div>}
              {r.detail && <div className="audit-detail">详情：{r.detail}</div>}
            </div>
          ))}
        </div>
      )}

      <div className="pager">
        <button type="button" className="mini" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>上一页</button>
        <span className="pager-info">{page} / {totalPages}</span>
        <button type="button" className="mini" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>下一页</button>
      </div>

      <div className="menu-group-title">合规查看（P1）</div>
      <div className="menu">
        <button type="button" className="menu-row" onClick={() => void openCompliance()}><span className="label">查看消息</span><span className="chev">›</span></button>
        <div className="menu-row menu-row--static">
          <span className="label">图片 blob_id</span>
          <span className="audit-img-inline">
            <input className="filter-actor" placeholder="blob_id" value={imgBlobId} onChange={(e) => setImgBlobId(e.target.value)} />
            <button type="button" className="mini" onClick={() => void viewImage()}>查看</button>
          </span>
        </div>
      </div>

      <ConfirmDialog open={complianceOpen} title="合规消息查看" confirmText="关闭" onConfirm={() => setComplianceOpen(false)} onCancel={() => setComplianceOpen(false)}>
        <pre className="compliance-pre">{compliance}</pre>
      </ConfirmDialog>

      {imgExpired && <div className="banner sub-banner" data-kind="error">图片已过期</div>}
      {imgUrl && (
        <div className="dialog-mask" onClick={() => { setImgUrl(null); }}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <img src={imgUrl} alt="合规查看图片" style={{ maxWidth: '90vw', maxHeight: '80vh' }} />
            <div className="dialog-actions">
              <button type="button" className="dialog-confirm" onClick={() => { if (imgUrl) URL.revokeObjectURL(imgUrl); setImgUrl(null); }}>关闭</button>
            </div>
          </div>
        </div>
      )}
    </SubPage>
  );
}
