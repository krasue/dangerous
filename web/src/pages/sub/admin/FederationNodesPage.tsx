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
//  · 同步状态不做自动轮询：轮询会让「刚点完强制同步」的反馈被下一次刷新冲掉，
//    而管理员此刻最想看的就是那一次的结果。给一个手动刷新。
//  · 删除用确认弹窗，且文案写明后果（对方会被写进 revoked，之后它的请求一律拒），
//    因为这一步在本机看起来只是「列表少一行」，对全网却是永久性的。
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import SubPage, { useSubNav } from '../../SubPage';
import { fmtDateTime } from '../../../format';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { IconNodes } from '../../../components/UiIcons';
import {
  addFedNode,
  forceFedSync,
  listFedNodes,
  probeFedNode,
  publishFedManifest,
  removeFedNode,
  type FedAdminNode,
  type FedAdminView,
  type FedProbeResult,
  type FedSyncResult,
} from './federationApi';

export default function FederationNodesPage() {
  const nav = useSubNav();
  const [view, setView] = useState<FedAdminView | null>(null);
  const [error, setError] = useState('');
  const [msg, setMsg] = useState('');
  const [busy, setBusy] = useState('');
  const [expanded, setExpanded] = useState('');
  const [removing, setRemoving] = useState<FedAdminNode | null>(null);
  const [syncResult, setSyncResult] = useState<FedSyncResult | null>(null);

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
      setMsg(`已发布清单 rev=${r.rev}，共 ${r.nodes} 个节点；其他节点下一轮同步时会自动采纳。`);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  async function doSync() {
    if (busy) return;
    setBusy('sync');
    setMsg('');
    setError('');
    try {
      const r = await forceFedSync();
      setSyncResult(r);
      setMsg(
        r.pulled > 0
          ? `同步完成：拉到 ${r.pulled} 条账号记录${r.manifest_adopted ? `，并采纳了清单 rev=${r.manifest_rev}` : ''}。`
          : `同步完成：没有新变更${r.manifest_adopted ? `（采纳了清单 rev=${r.manifest_rev}）` : ''}。`,
      );
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy('');
    }
  }

  async function doRemove(node: FedAdminNode) {
    setBusy('remove');
    setMsg('');
    setError('');
    try {
      const r = await removeFedNode(node.id);
      setMsg(`已移除 ${node.id} 并写入吊销名单（rev=${r.rev}）。它之后的请求会被拒绝。`);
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
              disabled={!!busy}
              onClick={() => void doPublish()}
            >
              {busy === 'publish' ? '发布中…' : '重新发布清单'}
            </button>
            <button
              type="button"
              className="ui-btn ui-btn--primary ui-btn--block"
              disabled={!!busy || !view.sync_enabled}
              onClick={() => void doSync()}
            >
              {busy === 'sync' ? '同步中…' : '立即同步一次'}
            </button>
            <div className="ui-hint">
              改了对外地址或权重后才需要重新发布；加入/移除节点会自动发布，不用再点一次。
            </div>
          </div>

          {syncResult && syncResult.peers && syncResult.peers.length > 0 && (
            <>
              <div className="ui-sec">
                <span className="ui-sec-title">本轮结果</span>
              </div>
              <div className="ui-card">
                {syncResult.peers.map((p) => (
                  <div className="ui-row" key={p.node}>
                    <span className="ui-main">
                      <span className="ui-title">{p.node}</span>
                      <span className="ui-sub">{p.ok ? '成功' : p.error || '失败'}</span>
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
}: {
  node: FedAdminNode;
  open: boolean;
  onToggle: () => void;
  onRemove: () => void;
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
              <button type="button" className="ui-btn ui-btn--ghost" onClick={onRemove}>
                移除节点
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
  existing,
  onAdded,
}: {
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
