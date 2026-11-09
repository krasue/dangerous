// 联邦节点管理的前端接口层（v0.23.0 / P1）。
//
// 为什么不放进 federation.ts：那个文件是**登录前**跑的匿名选点逻辑，
// 里面每个函数都被要求「失败返回 null、绝不抛异常」（抛异常等于登录页白屏）。
// 这里是登录之后、管理员点按钮才走的路径，需要把错误原样抛给界面显示。
// 两类调用的失败语义完全相反，混在一个文件里迟早会有人复制错。
import { api } from '../../../api';

/** 管理端看到的节点视图（对应 Go 的 fedNodeView）。 */
export interface FedAdminNode {
  id: string;
  name: string;
  api: string;
  realm: string;
  realm_mode: string;
  roles: string[];
  weight: number;
  accept_new: boolean;
  pubkey: string;
  self: boolean;
  revoked: boolean;
  /** 已同步到的 fed_seq。0 表示还没同步过。 */
  cursor: number;
  digest: string;
  last_sync_at?: string | null;
  last_error?: string;
  fail_count: number;
  /** 在清单里但本地没有同步记录 → 加进来还没连过。 */
  never_synced: boolean;
}

export interface FedAdminView {
  node_id: string;
  realm: string;
  rev: number;
  issued_at: string;
  issued_by: string;
  fed_version: string;
  nodes: FedAdminNode[];
  revoked: string[];
  policy: Record<string, number>;
  sync_enabled: boolean;
  api_base_hint: string;
}

/** probe 的结果：这是管理员核对指纹的唯一窗口（TOFU 的人工闸门）。 */
export interface FedProbeResult {
  node_id: string;
  name: string;
  realm: string;
  realm_mode: string;
  api: string;
  pubkey: string;
  fingerprint: string;
  /** 清单里有目标节点自己签的名（新节点首版必然属于这一档）。 */
  self_signed: boolean;
  /** 清单里有某个「本节点清单里已有公钥」的节点的签名（网络收敛后属于这一档）。 */
  trusted_by_us: boolean;
  /**
   * 能不能加：self_signed 或 trusted_by_us 任一为真。
   *
   * 为什么不是「必须自签」：清单一向是**全网一份**，谁最后发布就由谁签发。
   * n0 改了一次地址之后，n1 对外提供的就是 n0 签的那份；
   * 此时若仍要求「必须有 n1 自己的签名」，管理员就再也更新不了 n1 的条目。
   */
  verified: boolean;
  signed_by: string[];
  manifest_rev: number;
  issued_by: string;
  node_count: number;
  same_realm: boolean;
  is_self: boolean;
  accept_new: boolean;
  peer_realm: string;
  fed_version: string;
}

export interface FedSyncPeerResult {
  node: string;
  ok: boolean;
  pulled: number;
  error?: string;
}

export interface FedSyncResult {
  manifest_adopted: boolean;
  manifest_rev: number;
  pulled: number;
  peers: FedSyncPeerResult[] | null;
}

export interface FedAddResult {
  node_id: string;
  rev: number;
  updated: boolean;
}

export interface FedPublishResult {
  rev: number;
  nodes: number;
  api: string;
  issued_at: string;
  signature: string;
}

export function listFedNodes(): Promise<FedAdminView> {
  return api<FedAdminView>('/admin/federation/nodes');
}

/** 先看它是谁。这一步只读对方清单，不改变任何本地状态。 */
export function probeFedNode(url: string): Promise<FedProbeResult> {
  return api<FedProbeResult>('/admin/federation/probe', {
    method: 'POST',
    body: JSON.stringify({ url }),
  });
}

/**
 * 加入节点。
 *
 * expectedPubkey 传 probe 拿到的那把公钥：服务端会**重新**去对方地址读一遍，
 * 再和这里比对。没对上说明两次读到的不是同一台机器（中间人 / 对方刚换了密钥），
 * 服务端会直接 409。留空等于跳过核对，接口仍要求 accept=true。
 */
export function addFedNode(url: string, expectedPubkey: string, accept: boolean, weight?: number): Promise<FedAddResult> {
  return api<FedAddResult>('/admin/federation/nodes', {
    method: 'POST',
    body: JSON.stringify({
      url,
      expected_pubkey: expectedPubkey,
      accept,
      weight: weight || 0,
    }),
  });
}

export function removeFedNode(nodeID: string): Promise<{ node_id: string; rev: number; revoked: boolean }> {
  return api<{ node_id: string; rev: number; revoked: boolean }>(
    '/admin/federation/nodes/' + encodeURIComponent(nodeID),
    { method: 'DELETE' },
  );
}

/** 重新签一版清单（改过 api_base / 权重后必须走这一步，否则清单还是旧的）。 */
export function publishFedManifest(): Promise<FedPublishResult> {
  return api<FedPublishResult>('/admin/federation/publish', { method: 'POST', body: '{}' });
}

/** 立刻跑一轮：先采纳更新的清单，再拉目录。 */
export function forceFedSync(): Promise<FedSyncResult> {
  return api<FedSyncResult>('/admin/federation/sync', { method: 'POST', body: '{}' });
}
