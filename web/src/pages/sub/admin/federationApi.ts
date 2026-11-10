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
  /** 本网络的签发节点（v0.31.0）。空串 = 兼容期，还没定签发权。 */
  authority: string;
  /** 本节点能不能改清单。false 时整页只读，别给按钮装作能点。 */
  can_edit: boolean;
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
  friends?: number;
  friends_error?: string;
  error?: string;
}

/**
 * 一轮同步的状态快照（v0.26.2，对应 Go 的 fedsync.RunStatus）。
 *
 * 字段全是「这一轮干了什么」，没有「现在几点、还差多少」这类推算值 ——
 * 进度靠 generation 判断，不靠时间估算：估算在慢网络里只会骗人。
 */
export interface FedSyncStatus {
  running: boolean;
  /** manual（管理端点按钮）/ auto（服务端后台循环）。 */
  reason: string;
  /** 单调递增。轮询时拿它比对，就知道自己等的那一轮结束没有。 */
  generation: number;
  started_at: string;
  finished_at?: string | null;
  elapsed_ms: number;
  manifest_adopted: boolean;
  manifest_rev: number;
  pulled: number;
  friends: number;
  peers?: FedSyncPeerResult[] | null;
  /** 清单采纳失败的原因；它**不阻断**同步，所以不能当整轮失败显示。 */
  adopt_error?: string;
  error?: string;
  aborted?: boolean;
}

/** POST /admin/federation/sync 的返回（202）。 */
export interface FedSyncAccepted {
  accepted: boolean;
  /** false = 已有一轮在跑，此时 status 是**那一轮**，照它的 generation 等即可。 */
  started: boolean;
  status: FedSyncStatus;
}

export interface FedSyncStatusView {
  /** 在跑的那一轮；空闲时是最后启动那轮的启动信息（running=false）。 */
  current: FedSyncStatus;
  /** 最近一次跑完的结果。 */
  last: FedSyncStatus;
}

/** 清单已下发到某个邻居的结果（v0.31.0 的 push）。 */
export interface FedPushResult {
  node: string;
  ok: boolean;
  rev?: number;
  reason?: string;
}

export interface FedAddResult {
  node_id: string;
  rev: number;
  updated: boolean;
  pushed?: FedPushResult[] | null;
}

export interface FedPublishResult {
  rev: number;
  nodes: number;
  api: string;
  issued_at: string;
  signature: string;
  authority: string;
  pushed?: FedPushResult[] | null;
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

export function removeFedNode(
  nodeID: string,
): Promise<{ node_id: string; rev: number; revoked: boolean; pushed?: FedPushResult[] | null }> {
  return api<{ node_id: string; rev: number; revoked: boolean; pushed?: FedPushResult[] | null }>(
    '/admin/federation/nodes/' + encodeURIComponent(nodeID),
    { method: 'DELETE' },
  );
}

/**
 * 重新签一版清单（改过 api_base / 权重后必须走这一步，否则清单还是旧的）。
 *
 * v0.31.0 起服务端会在发布成功后**主动推**给所有邻居（pushed 里是每个节点的
 * 结果），所以不再是「等下一轮同步自动采纳」。推送失败也不影响正确性：
 * 60 秒的轮询仍然兜底。
 */
export function publishFedManifest(): Promise<FedPublishResult> {
  return api<FedPublishResult>('/admin/federation/publish', { method: 'POST', body: '{}' });
}

/**
 * 排队跑一轮：先采纳更新的清单，再拉目录。
 *
 * v0.26.2 起这是**异步**的：服务端立刻回 202，由前端轮询 getFedSyncStatus 等结果。
 * 调用方不要再指望返回值里有 pulled —— 那是「一轮跑完」才有的东西。
 */
export function forceFedSync(): Promise<FedSyncAccepted> {
  return api<FedSyncAccepted>('/admin/federation/sync', { method: 'POST', body: '{}' });
}

/** 查同步进度（在跑的那一轮 + 最近一次的结果）。 */
export function getFedSyncStatus(): Promise<FedSyncStatusView> {
  return api<FedSyncStatusView>('/admin/federation/sync/status');
}

/**
 * 让某台邻居把它的管理员降级成普通成员（v0.32.0）。
 *
 * 加入节点时会自动调一次；这个函数是「当时对端还没收敛到新清单、请求被 403」
 * 时的补做入口。失败会抛异常 —— 调用方需要把原因显示出来，
 * 因为最常见的失败原因是时序，而不是权限。
 */
export function demoteFedNodeAdmins(nodeID: string): Promise<{ node: string; demoted: number }> {
  return api<{ node: string; demoted: number }>(
    '/admin/federation/nodes/' + encodeURIComponent(nodeID) + '/demote-admins',
    { method: 'POST', body: '{}' },
  );
}

/**
 * 把本节点原创的历史消息补推给所有邻居（v0.32.0）。
 *
 * 用户报的问题是「登录阿里云发现聊天记录啥的都没有」：v0.32.0 之前消息只发给
 * 参与者所在的节点。这个动作把历史排进已有的出站队列，由后台派发器慢慢送。
 */
export function backfillFedMessages(): Promise<{ queued: number; nodes: number[] }> {
  return api<{ queued: number; nodes: number[] }>('/admin/federation/backfill', {
    method: 'POST',
    body: '{}',
  });
}
