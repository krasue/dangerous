// 管理后台 · 操作日志（v0.12.0 重做版面，v0.12.1 改掉 ID 筛选）。
//
// 四件具体的事：
//  1. 时间不再直接印 ISO 字符串，改成「11月8日 08:06」；
//  2. detail 原来是 JSON 原文糊在条目里，现在默认收起，点「详情」才展开，
//     能解析的 JSON 顺便转成「键: 值」，不再是一堆引号括号；
//  3. 列表改成时间线（左侧圆点 + 竖线），一眼能看出先后与动作类型；
//  4. v0.12.1：不再让人手填「操作者 ID」。日志里本来就写着操作者名字，
//     点名字即按那个人筛选，筛选态显示成一枚可清除的胶囊。
import { useCallback, useEffect, useState } from 'react';
import { api, apiBlob, ApiError } from '../../../api';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { fmtDateTime } from '../../../format';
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

/** 危险动作用红点，警示动作用橙点，其余绿点。 */
function dotKind(action: string): string {
  if (action === 'hard_delete' || action === 'disable' || action === 'room_dissolve' || action === 'mute') return 'danger';
  if (action === 'soft_delete' || action === 'reject' || action === 'term_delete') return 'warn';
  return '';
}

function who(u: PublicUser | null): string {
  if (!u) return '系统';
  return u.nickname || u.username;
}

/**
 * detail 是后端写的 JSON 字符串。能解析就把顶层键值摊开成「键: 值」，
 * 解析不了就原样显示 —— 不为了好看去猜结构。
 */
function detailText(raw: string): string {
  try {
    const obj = JSON.parse(raw) as unknown;
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
      const parts = Object.keys(obj as Record<string, unknown>).map((k) => {
        const v = (obj as Record<string, unknown>)[k];
        const s = v === null ? 'null' : typeof v === 'object' ? JSON.stringify(v) : String(v);
        return `${k}: ${s}`;
      });
      if (parts.length) return parts.join(' · ');
    }
  } catch {
    /* 不是 JSON 就原样返回 */
  }
  return raw;
}

export default function AuditLogPage() {
  const nav = useSubNav();
  const [records, setRecords] = useState<AuditRecord[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);

  const [action, setAction] = useState('');
  // actor 是后端要的数字 ID；actorName 只用于把筛选态显示成人名。
  const [actor, setActor] = useState('');
  const [actorName, setActorName] = useState('');

  const [openIds, setOpenIds] = useState<number[]>([]);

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

  function toggleOpen(id: number) {
    setOpenIds((prev) => (prev.indexOf(id) >= 0 ? prev.filter((x) => x !== id) : prev.concat(id)));
  }

  function filterByActor(id: number, name: string) {
    setActor(String(id));
    setActorName(name);
    setPage(1);
  }

  function clearActor() {
    setActor('');
    setActorName('');
    setPage(1);
  }

  return (
    <SubPage title="操作日志" onBack={nav.pop} right={<span className="ui-val">{total > 0 ? `${total} 条` : ''}</span>}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="ui-filter">
        <select
          className="ui-select"
          value={action}
          onChange={(e) => { setAction(e.target.value); setPage(1); }}
        >
          <option value="">全部动作</option>
          {Object.keys(ACTION_LABEL).map((a) => (
            <option key={a} value={a}>{ACTION_LABEL[a]}</option>
          ))}
        </select>
        {actor && (
          <button type="button" className="ui-filter-chip" onClick={clearActor}>
            操作者：{actorName || `#${actor}`}
            <span aria-hidden="true">×</span>
          </button>
        )}
      </div>

      {loading && records.length === 0 ? (
        <div className="ui-empty">加载中…</div>
      ) : records.length === 0 ? (
        <div className="ui-empty">没有符合条件的日志</div>
      ) : (
        <div className="ui-card" style={{ marginTop: 10 }}>
          <div className="ui-log">
            {records.map((r) => {
              const open = openIds.indexOf(r.id) >= 0;
              const hasDetail = !!r.detail;
              return (
                <div className="ui-log-item" key={r.id} data-kind={dotKind(r.action)}>
                  <div className="ui-log-head">
                    <span className="ui-log-act">{ACTION_LABEL[r.action] ?? r.action}</span>
                    <span className="ui-log-time">{fmtDateTime(r.created_at)}</span>
                  </div>
                  <div className="ui-log-who">
                    操作者{' '}
                    {r.admin ? (
                      <button
                        type="button"
                        className="ui-log-who-btn"
                        title="只看这个人的操作"
                        onClick={() => filterByActor(r.admin!.id, who(r.admin))}
                      >
                        {who(r.admin)}
                      </button>
                    ) : (
                      <b>系统</b>
                    )}
                    {r.target ? <> · 对象 <b>{who(r.target)}</b></> : null}
                  </div>
                  {r.note && <div className="ui-log-more">{r.note}</div>}
                  {hasDetail && open && <div className="ui-log-more">{detailText(r.detail)}</div>}
                  {hasDetail && (
                    <button type="button" className="ui-log-toggle" onClick={() => toggleOpen(r.id)}>
                      {open ? '收起详情' : '详情'}
                    </button>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      <div className="ui-pager">
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>
          上一页
        </button>
        <span className="ui-pager-info">{page} / {totalPages}</span>
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>
          下一页
        </button>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">合规查看</span>
        <span className="ui-sec-note">仅管理员，操作留痕</span>
      </div>
      <div className="ui-card">
        <button type="button" className="ui-row ui-row--tap" onClick={() => void openCompliance()}>
          <span className="ui-main"><span className="ui-title">查看消息</span></span>
          <span className="ui-arrow">›</span>
        </button>
        <div className="ui-row" style={{ display: 'block' }}>
          <div className="ui-sub" style={{ marginTop: 0, marginBottom: 8 }}>按 blob_id 查看图片</div>
          <div style={{ display: 'flex', gap: 8 }}>
            <input
              className="ui-input"
              placeholder="blob_id"
              value={imgBlobId}
              onChange={(e) => setImgBlobId(e.target.value)}
              style={{ height: 42, fontSize: 14 }}
            />
            <button type="button" className="ui-btn ui-btn--ghost" onClick={() => void viewImage()} style={{ height: 42, flex: '0 0 auto' }}>
              查看
            </button>
          </div>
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
