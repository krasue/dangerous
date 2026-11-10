// 管理后台 · 联邦节点（v0.23.0 / P1）：多台服务器组成一张网的人工入口。
//
// 这一页要回答管理员的三个问题：
//   1. 现在网里有谁？各自同步到哪儿了？（节点列表 + 游标/失败次数）
//   2. 我要把一台新机器加进来 —— 它真的是我以为的那台吗？（先 probe 看指纹，再确认加入）
//   3. 加了之后没动起来 / 我改了本机地址 —— 怎么立刻生效？（重新发布清单 / 立即同步）
//
// 取舍：
//  · 指纹必须由人**看着**核对一次。不做「自动信任」，因为自动信任在第一次
//    加入时无法区分「朋友的服务器」和「冒充朋友服务器的人」。这一页就是那个闸门。
//  · 同步状态平时不自动轮询：轮询会让「刚点完强制同步」的反馈被下一次刷新冲掉，
//    而管理员此刻最想看的就是那一次的结果。只在**自己刚触发的那一轮**运行期间
//    轮询（v0.26.2：服务端改成 202 + 状态查询），跑完就停。
//  · 删除用确认弹窗，且文案写明后果（对方会被写进 revoked，之后它的请求一律拒），
//    因为这一步在本机看起来只是「列表少一行」，对全网却是永久性的。
import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import SubPage, { useSubNav } from '../../SubPage';
import { fmtDateTime } from '../../../format';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { IconNodes } from '../../../components/UiIcons';
import {
  addFedNode,
  backfillFedMessages,
  demoteFedNodeAdmins,
  forceFedSync,
  getFedSyncStatus,
  listFedNodes,
  probeFedNode,
  publishFedManifest,
  removeFedNode,
  type FedAdminNode,
  type FedAdminView,
  type FedProbeResult,
  type FedPushResult,
  type FedSyncStatus,
} from './federationApi';

/** 轮询间隔。800ms 在「看着像实时」和「别把 cpolar 打满」之间取了个中间值。 */
const SYNC_POLL_MS = 800;
/** 轮询上限。超过就放手，告诉用户去刷新 —— 服务端那一轮有自己的 5 分钟上限。 */
const SYNC_POLL_MAX_MS = 120000;

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/** 把一轮结果拼成一句人话。顺序＝管理员真正关心的顺序。 */
function syncDoneText(st: FedSyncStatus): string {
  const bits: string[] = [];
  if (st.aborted) {
    bits.push('这一轮被中断，结果可能不完整');
  }
  bits.push(st.pulled > 0 ? `拉到 ${st.pulled} 条账号记录` : '没有新变更');
  if (st.friends > 0) {
    bits.push(`好友关系 ${st.friends} 条`);
  }
  if (st.manifest_adopted) {
    bits.push(`采纳了清单 rev=${st.manifest_rev}`);
  }
  // 采纳失败不等于同步失败：它只说明「这次没能和别人对清单」，
  // 目录照样按现有清单拉。混进失败里会让人以为整轮白跑。
  if (st.adopt_error) {
    bits.push(`清单采纳失败：${st.adopt_error}`);
  }
  if (st.error) {
    bits.push(`同步失败：${st.error}`);
  }
  const secs = st.elapsed_ms > 0 ? `（${(st.elapsed_ms / 1000).toFixed(1)}s）` : '';
  return `同步完成${secs}：${bits.join('，')}。`;
}

/**
 * 把「清单推给了谁、谁没成功」拼成一句人话（v0.31.0）。
 *
 * 为什么要显示这个而不是只说「已发布」：发布成功 ≠ 全网生效。推送失败的
 * 节点会在 60 秒内由轮询补上，但如果一直失败（地址写错、对端挂了），
 * 管理员需要在这一刻就看到，而不是等用户报「怎么有的服务器没变」。
 */
function pushSummary(pushed?: FedPushResult[] | null): string {
  if (!pushed || pushed.length === 0) {
    return '没有需要推送的邻居。';
  }
  const ok = pushed.filter((p) => p.ok);
  const bad = pushed.filter((p) => !p.ok);
  if (bad.length === 0) {
    return `${ok.length} 台邻居已即时生效。`;
  }
  return `${ok.length} 台即时生效，${bad.length} 台靠轮询补齐（${bad
    .map((p) => `${p.node}: ${p.reason || '推送失败'}`)
    .join('；')}）。`;
}

export default function FederationNodesPage() {
  const nav = useSubNav();
  const [view, setView] = useState<FedAdminView | null>(null);
  const [error, setError] = useState('');
  const [msg, setMsg] = useState('');
  const [busy, setBusy] = useState('');
  const [expanded, setExpanded] = useState('');
  const [removing, setRemoving] = useState<FedAdminNode | null>(null);
  const [syncResult, setSyncResult] = useState<FedSyncStatus | null>(null);
  const [syncNote, setSyncNote] = useState('');
  // 组件卸载后不要再 setState：这一轮可能还在轮询（管理员点了按钮就切页）。
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  async function load() {
    try {
      setView(await listFedNodes());
      setError('');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  useEffect(() => {
    void load();
  }, []);

  async function doPublish() {
    if (busy) return;
    setBusy('publish');
    setMsg('');
    setError('');
    try {
      const r = await publishFedManifest();
      setMsg(`已发布清单 rev=${r.rev}，共 ${r.nodes} 个节点，签发节点 ${r.authority}。${pushSummary(r.pushed)}`);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  /** 把本节点原创的历史消息补推给所有邻居（v0.32.0）。 */
  async function doBackfill() {
    if (busy) return;
    setBusy('backfill');
    setMsg('');
    setError('');
    try {
      const r = await backfillFedMessages();
      setMsg(
        `已把 ${r.queued} 条历史消息排进队列，将陆续推送到 ${r.nodes.length} 台邻居。` +
          `队列是后台派发的，进度可以看下面的同步结果；消息按原始时间排序，不会乱。`,
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  /** 让某台邻居降级它的管理员（v0.32.0，加入时已自动做过一次）。 */
  async function doDemote(node: FedAdminNode) {
    if (busy) return;
    setBusy('demote');
    setMsg('');
    setError('');
    try {
      const r = await demoteFedNodeAdmins(node.id);
      setMsg(
        r.demoted > 0
          ? `${node.id} 上 ${r.demoted} 个管理类账号已降级为普通成员。`
          : `${node.id} 上没有需要降级的账号（已经都是普通成员）。`,
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  /**
   * 立刻同步一次：先入队，再轮询到这一轮结束。
   *
   * v0.26.2 之前这里是「一个请求等到底」。目录一大就超过服务端 15s 的
   * WriteTimeout，浏览器只看到 network error，而后台其实干完了 —— 于是
   * 管理员会重复点，每点一次真的又跑一轮。
   *
   * 现在的顺序：POST 拿到 generation → 轮询 current.running / last.generation。
   * 用 generation 而不是「running 变 false」单条件，是因为上一轮的 false
   * 会让人误判成本轮已经结束（点得快就能撞上）。
   */
  async function doSync() {
    if (busy) return;
    setBusy('sync');
    setMsg('');
    setError('');
    setSyncResult(null);
    try {
      const r = await forceFedSync();
      const gen = r.status.generation;
      setSyncNote(r.started ? '已开始同步…' : '已有一轮在进行，等它跑完…');
      const t0 = Date.now();
      let last: FedSyncStatus | null = null;
      for (;;) {
        const st = await getFedSyncStatus();
        if (!st.current.running && st.last.generation >= gen) {
          last = st.last;
          break;
        }
        if (Date.now() - t0 > SYNC_POLL_MAX_MS) {
          throw new Error('同步还在后台进行，稍后刷新本页可看结果。');
        }
        setSyncNote(`同步中… ${Math.round((Date.now() - t0) / 1000)} 秒`);
        await sleep(SYNC_POLL_MS);
      }
      if (!alive.current) return;
      setSyncResult(last);
      setMsg(syncDoneText(last));
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSyncNote('');
      setBusy('');
    }
  }

  async function doRemove(node: FedAdminNode) {
    setBusy('remove');
    setMsg('');
    setError('');
    try {
      const r = await removeFedNode(node.id);
      setMsg(
        `已移除 ${node.id} 并写入吊销名单（rev=${r.rev}）。它之后的请求会被拒绝。${pushSummary(r.pushed)}`,
      );
      setRemoving(null);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  return (
    <SubPage title="联邦节点" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {msg && <div className="banner sub-banner" data-kind="info">{msg}</div>}
      {/* v0.31.0：联邦配置只有签发节点能改。这里**明写**是哪台机器在管，
          而不是把按钮变灰了事 —— 灰按钮不解释原因，管理员只会以为页面坏了。 */}
      {view && !view.can_edit && (
        <div className="banner sub-banner" data-kind="info">
          本网络的联邦配置由 {view.authority || '另一台服务器'} 统一管理，这里是只读视图。
          加机器 / 移机器 / 重新发布请到那台服务器上操作；改动会自动同步过来。
        </div>
      )}

      {view === null ? (
        <div className="ui-empty">加载中…</div>
      ) : (
        <>
          <div className="ui-sec">
            <span className="ui-sec-title">本节点</span>
            <span className="ui-sec-note">清单 rev {view.rev}</span>
          </div>
          <div className="ui-card">
            <div className="ui-row">
              <span className="ui-ico" data-tone="green"><IconNodes /></span>
              <span className="ui-main">
                <span className="ui-title">{view.node_id}</span>
                <span className="ui-sub">信任域 {view.realm}</span>
              </span>
              <span className="ui-chip" data-tone={view.sync_enabled ? 'green' : 'gray'}>
                {view.sync_enabled ? '同步已启用' : '同步未启用'}
              </span>
            </div>
            <div className="ui-row">
              <span className="ui-main">
                <span className="ui-title">对外地址</span>
                <span className="ui-sub fed-mono">{view.api_base_hint || '（未配置，其他节点连不上你）'}</span>
              </span>
            </div>
            <div className="ui-row">
              <span className="ui-main">
                <span className="ui-title">清单签发</span>
                <span className="ui-sub">
                  {view.issued_by} · {fmtDateTime(view.issued_at)} · 协议 v{view.fed_version}
                </span>
              </span>
            </div>
          </div>

          <div className="ui-form">
            <button
              type="button"
              className="ui-btn ui-btn--ghost ui-btn--block"
              disabled={!!busy || !view.can_edit}
              onClick={() => void doPublish()}
            >
              {busy === 'publish' ? '发布中…' : view.can_edit ? '重新发布清单' : '由签发节点管理'}
            </button>
            <button
              type="button"
              className="ui-btn ui-btn--primary ui-btn--block"
              disabled={!!busy || !view.sync_enabled}
              onClick={() => void doSync()}
            >
              {busy === 'sync' ? syncNote || '同步中…' : '立即同步一次'}
            </button>
            <button
              type="button"
              className="ui-btn ui-btn--ghost ui-btn--block"
              disabled={!!busy}
              onClick={() => void doBackfill()}
            >
              {busy === 'backfill' ? '补推中…' : '把历史消息补推给所有服务器'}
            </button>
            <div className="ui-hint">
              同步在服务端后台跑，这里只显示进度；节点多、账号多也不会中途断掉。
              改了对外地址或权重后才需要重新发布；加入/移除节点会自动发布，不用再点一次。
              历史补推只在从旧版本升级、或某台机器长期离线后需要点一次 —— 之后的新消息
              会自动广播到每一台，换任何域名登录都看到同一份聊天记录。
            </div>
          </div>

          {syncResult && (
            <>
              <div className="ui-sec">
                <span className="ui-sec-title">本轮结果</span>
              </div>
              <div className="ui-card">
                <div className="ui-row">
                  <span className="ui-main">
                    <span className="ui-title">合计</span>
                    <span className="ui-sub">
                      {syncResult.manifest_adopted
                        ? `已采纳清单 rev=${syncResult.manifest_rev}`
                        : `清单仍为 rev=${syncResult.manifest_rev}`}
                    </span>
                  </span>
                  <span className="ui-val">{`+${syncResult.pulled}`}</span>
                  <span className="ui-chip" data-tone={syncResult.aborted ? 'red' : 'green'}>
                    {syncResult.aborted ? '中断' : `${(syncResult.elapsed_ms / 1000).toFixed(1)}s`}
                  </span>
                </div>
                {(syncResult.peers || []).map((p) => (
                  <div className="ui-row" key={p.node}>
                    <span className="ui-main">
                      <span className="ui-title">{p.node}</span>
                      <span className="ui-sub">
                        {p.ok
                          ? p.friends
                            ? `成功 · 好友 ${p.friends} 条`
                            : '成功'
                          : p.error || '失败'}
                      </span>
                    </span>
                    <span className="ui-val">{p.ok ? `+${p.pulled}` : ''}</span>
                    <span className="ui-chip" data-tone={p.ok ? 'green' : 'red'}>
                      {p.ok ? '正常' : '失败'}
                    </span>
                  </div>
                ))}
              </div>
            </>
          )}

          <div className="ui-sec">
            <span className="ui-sec-title">网络中的节点</span>
            <span className="ui-sec-note">{view.nodes.length} 个</span>
          </div>
          <div className="ui-card">
            {view.nodes.length === 0 ? (
              <div className="ui-empty">清单是空的</div>
            ) : (
              view.nodes.map((n) => (
                <NodeRow
                  key={n.id}
                  node={n}
                  open={expanded === n.id}
                  onToggle={() => setExpanded(expanded === n.id ? '' : n.id)}
                  onRemove={() => setRemoving(n)}
                  onDemote={() => void doDemote(n)}
                  demoting={busy === 'demote'}
                  readOnly={!view.can_edit}
                />
              ))
            )}
          </div>

          {view.revoked.length > 0 && (
            <>
              <div className="ui-sec">
                <span className="ui-sec-title">已吊销</span>
                <span className="ui-sec-note">{view.revoked.length} 个</span>
              </div>
              <div className="ui-card">
                {view.revoked.map((id) => (
                  <div className="ui-row" key={id}>
                    <span className="ui-main">
                      <span className="ui-title fed-mono">{id}</span>
                      <span className="ui-sub">请求一律拒绝；重新加入会自动解除</span>
                    </span>
                    <span className="ui-chip" data-tone="red">已吊销</span>
                  </div>
                ))}
              </div>
            </>
          )}

          <AddNodePanel
            readOnly={!view.can_edit}
            existing={view.nodes}
            onAdded={(nodeID, updated, rev) => {
              setMsg(`${updated ? '已更新' : '已加入'} ${nodeID}，清单 rev=${rev}。`);
              void load();
            }}
          />

          <div className="ui-foot">
            加入节点时请逐字核对指纹：只在这一刻能确认「对面就是我认识的那台机器」。
            跨信任域（realm 不同）的节点本版不允许加入 —— 那意味着要不要共享密码哈希、角色是否生效，
            不是一个按钮能决定的。
          </div>
        </>
      )}

      <ConfirmDialog
        open={!!removing}
        title="移除这个节点？"
        message={
          removing
            ? `将从清单删除 ${removing.id}${removing.name ? `（${removing.name}）` : ''}并写入吊销名单。它之后发来的同步请求会被拒绝，客户端也不会再被导流过去。已同步过来的账号记录会保留。`
            : ''
        }
        confirmText={busy === 'remove' ? '移除中…' : '移除'}
        danger
        onConfirm={() => removing && void doRemove(removing)}
        onCancel={() => setRemoving(null)}
      />
    </SubPage>
  );
}

/** 单个节点：默认一行概要，点开看同步明细与移除入口。 */
function NodeRow({
  node,
  open,
  onToggle,
  onRemove,
  onDemote,
  demoting,
  readOnly,
}: {
  node: FedAdminNode;
  open: boolean;
  onToggle: () => void;
  onRemove: () => void;
  onDemote: () => void;
  demoting: boolean;
  readOnly: boolean;
}) {
  const tone = node.revoked ? 'red' : node.self ? 'gray' : node.never_synced ? 'amber' : node.fail_count > 0 ? 'red' : 'green';
  const label = node.revoked
    ? '已吊销'
    : node.self
      ? '本机'
      : node.never_synced
        ? '未同步'
        : node.fail_count > 0
          ? `失败 ${node.fail_count}`
          : '正常';

  return (
    <>
      <button type="button" className="ui-row ui-row--tap" onClick={onToggle}>
        <span className="ui-main">
          <span className="ui-title">
            {node.name || node.id} <span className="fed-mono">{node.id}</span>
          </span>
          <span className="ui-sub fed-mono">{node.api || '（清单里没有地址）'}</span>
        </span>
        <span className="ui-chip" data-tone={tone}>{label}</span>
        <span className="ui-arrow">{open ? '⌄' : '›'}</span>
      </button>
      {open && (
        <div className="fed-detail">
          <div className="fed-detail-line">
            <span>信任域</span>
            <span>{node.realm}（{node.realm_mode}）</span>
          </div>
          <div className="fed-detail-line">
            <span>权重</span>
            <span>
              {node.weight}
              {node.accept_new ? '' : ' · 不接新用户'}
            </span>
          </div>
          <div className="fed-detail-line">
            <span>公钥指纹</span>
            <span className="fed-mono">
              {node.pubkey ? shortFingerprint(node.pubkey) : '—'}
            </span>
          </div>
          {!node.self && (
            <>
              <div className="fed-detail-line">
                <span>已同步到</span>
                <span>{node.never_synced ? '尚未连过' : `fed_seq ${node.cursor}`}</span>
              </div>
              <div className="fed-detail-line">
                <span>上次同步</span>
                <span>{node.last_sync_at ? fmtDateTime(node.last_sync_at) : '—'}</span>
              </div>
              {node.last_error && (
                <div className="fed-detail-line fed-detail-line--err">
                  <span>上次错误</span>
                  <span>{node.last_error}</span>
                </div>
              )}
            </>
          )}
          {!node.self && (
            <div className="ui-actions">
              <button
                type="button"
                className="ui-btn ui-btn--ghost"
                onClick={onDemote}
                disabled={readOnly || demoting}
              >
                {demoting ? '降级中…' : '降级该节点的管理员'}
              </button>
              <button
                type="button"
                className="ui-btn ui-btn--ghost"
                onClick={onRemove}
                disabled={readOnly}
              >
                {readOnly ? '需在签发节点上移除' : '移除节点'}
              </button>
            </div>
          )}
        </div>
      )}
    </>
  );
}

/**
 * 公钥太长不适合一屏显示，这里只取 base64 的前 12 个字符。
 *
 * 注意：真正的核对依据是 probe 返回的 `fingerprint`（服务端算的 SHA256 前缀）。
 * 这里只是让列表里能认出「还是上次那把钥匙」，不能替代指纹核对。
 */
function shortFingerprint(pubkey: string): string {
  return pubkey.slice(0, 12) + '…';
}

/** 添加节点：先 probe 看清身份，勾选确认后才允许加入。 */
function AddNodePanel({
  readOnly,
  existing,
  onAdded,
}: {
  readOnly: boolean;
  existing: FedAdminNode[];
  onAdded: (nodeID: string, updated: boolean, rev: number) => void;
}) {
  const [url, setUrl] = useState('');
  const [probe, setProbe] = useState<FedProbeResult | null>(null);
  const [checked, setChecked] = useState(false);
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');

  async function doProbe(e: FormEvent) {
    e.preventDefault();
    const u = url.trim();
    if (!u || busy) return;
    setBusy('probe');
    setErr('');
    setProbe(null);
    setChecked(false);
    try {
      setProbe(await probeFedNode(u));
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : String(e2));
    } finally {
      setBusy('');
    }
  }

  async function doAdd() {
    if (!probe || !checked || busy) return;
    setBusy('add');
    setErr('');
    try {
      const r = await addFedNode(url.trim(), probe.pubkey, true);
      setProbe(null);
      setUrl('');
      setChecked(false);
      onAdded(r.node_id, r.updated, r.rev);
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : String(e2));
    } finally {
      setBusy('');
    }
  }

  const already = probe ? existing.some((n) => n.id === probe.node_id) : false;

  // 非签发节点不给表单：能填、能点、最后 403，是最差的一种"只读"。
  if (readOnly) {
    return null;
  }

  return (
    <>
      <div className="ui-sec">
        <span className="ui-sec-title">添加节点</span>
      </div>
      <div className="ui-card">
        <form className="ui-form" onSubmit={doProbe}>
          <label className="ui-field">
            <span className="ui-label">对方地址</span>
            <input
              className="ui-input"
              value={url}
              onChange={(e) => {
                setUrl(e.target.value);
                setProbe(null);
                setChecked(false);
              }}
              placeholder="https://dangerous.example.com"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
            />
            <span className="ui-hint">
              必须是 https（回环地址除外）。先读它的清单，看清节点号、信任域和指纹，再决定加不加。
            </span>
          </label>
          <button type="submit" className="ui-btn ui-btn--ghost ui-btn--block" disabled={!!busy || !url.trim()}>
            {busy === 'probe' ? '读取中…' : '读取对方信息'}
          </button>
        </form>

        {probe && (
          <div className="fed-probe">
            <div className="fed-detail-line">
              <span>节点</span>
              <span>
                {probe.name || probe.node_id} <span className="fed-mono">{probe.node_id}</span>
              </span>
            </div>
            <div className="fed-detail-line">
              <span>对外地址</span>
              <span className="fed-mono">{probe.api || '（清单里没写）'}</span>
            </div>
            <div className="fed-detail-line">
              <span>信任域</span>
              <span>
                {probe.realm}
                {probe.same_realm ? '' : '（与本机不同，不能加入）'}
              </span>
            </div>
            <div className="fed-detail-line">
              <span>自签校验</span>
              <span>
                {probe.self_signed
                  ? '通过（对方确实持有清单里的私钥）'
                  : probe.trusted_by_us
                    ? '对方未签发这版清单，但签名者已在你的网络里'
                    : '未通过'}
              </span>
            </div>
            <div className="fed-detail-line">
              <span>清单</span>
              <span className="fed-mono">
                rev {probe.manifest_rev} · 由 {probe.issued_by} 签发 · 共 {probe.node_count} 个节点
              </span>
            </div>
            <div className="fed-fp-box">
              <span className="fed-fp-label">公钥指纹</span>
              <code className="fed-fp">{probe.fingerprint}</code>
              <span className="fed-fp-hint">
                与对方管理员在另一条通道（电话 / 当面）核对这串字符。对得上再往下走。
              </span>
            </div>

            {probe.is_self && (
              <div className="banner" data-kind="error">这就是本节点自己，不用加。</div>
            )}
            {!probe.same_realm && (
              <div className="banner" data-kind="error">
                对方在信任域 <b>{probe.realm}</b>，本机在别的域。跨域组网尚未开放。
              </div>
            )}
            {!probe.verified && (
              <div className="banner" data-kind="error">
                对方清单的签名没有任何可信来源（签名者：{probe.signed_by.join('、') || '无'}）：
                可能不是「危险」的节点，或它刚换过密钥。先查清楚再加。
              </div>
            )}
            {already && (
              <div className="banner" data-kind="info">
                这个节点已在清单里。继续会用它现在的地址与公钥覆盖旧条目（换域名、换服务器时用）。
              </div>
            )}

            <label className="fed-check">
              <input
                type="checkbox"
                checked={checked}
                onChange={(e) => setChecked(e.target.checked)}
                disabled={probe.is_self || !probe.same_realm || !probe.verified}
              />
              <span>我已核对指纹，确认这就是要加入的那台机器</span>
            </label>

            <button
              type="button"
              className="ui-btn ui-btn--primary ui-btn--block"
              disabled={!checked || !!busy || probe.is_self || !probe.same_realm || !probe.verified}
              onClick={() => void doAdd()}
            >
              {busy === 'add' ? '加入中…' : already ? '更新这个节点' : '加入网络'}
            </button>
          </div>
        )}

        {err && <div className="banner" data-kind="error">{err}</div>}
      </div>
    </>
  );
}
