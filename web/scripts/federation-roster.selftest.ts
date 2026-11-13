// 「节点花名册」解析与选点排序的自测（`GET /api/v1/federation/nodes`）。
//
// 为什么这个文件必须有：花名册把「探不到的节点」也一起返回（status=unreachable、
// 运行时字段为 null）。这类数据有两处极易写错、且**错了特别难发现**：
//   1. 把 `null` 当 0 → 一台完全连不上的机器算出「负载 0 / 库延迟 0」的满分，
//      首开用户被送到黑洞里；
//   2. 让 `unreachable` 排在有数据的节点前面 → 同上，而且现象是「有时能进、有时不能」，
//      现场在两台机器之间摇摆，几乎不可能从用户描述里复现。
// 这两条都在下面有专门的断言。
//
// 跑法（Node ≥ 22）：
//   node --experimental-strip-types web/scripts/federation-roster.selftest.ts
import http from 'node:http';
import {
  NO_STATUS_SCORE,
  loadNodeRoster,
  normalizeRoster,
  rankNodes,
  rosterToManifest,
  rosterToStatuses,
  type FedManifest,
  type FedNodeRoster,
} from '../src/federation.ts';

let failed = 0;

function check(ok: boolean, name: string, detail?: string): void {
  if (!ok) {
    failed += 1;
  }
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  if (!ok && detail) {
    for (const line of detail.split('\n')) {
      console.log(`       ${line}`);
    }
  }
}

/** 一份「探得到 + 探不到 + 已退出」混合的花名册（形状照服务端给的写）。 */
function sampleRoster(): FedNodeRoster {
  return {
    generated_at: '2026-11-13T02:00:00Z',
    manifest_rev: 12,
    manifest_issued_at: '2026-11-13T01:00:00Z',
    nodes: [
      {
        node_id: 'n0',
        name: '树莓派',
        api_base: 'https://n0.example.net',
        realm: 'main',
        weight: 100,
        accept_new: true,
        retired: false,
        status: 'online',
        online_users: 3,
        load1: 0.42,
        mem_used_ratio: 0.31,
        db_ping_ms: 2,
        observed_at: '2026-11-13T02:00:00Z',
      },
      {
        // 探不到：字段为 null（**不是 0**），status=unreachable。
        node_id: 'n1',
        name: '阿里云',
        api_base: 'https://n1.example.net',
        realm: 'main',
        weight: 100,
        accept_new: true,
        retired: false,
        status: 'unreachable',
        online_users: null,
        load1: null,
        mem_used_ratio: null,
        db_ping_ms: null,
        observed_at: null,
      },
      {
        // 活着但忙到爆：分数应该很低，但仍然必须排在 n1（连不上）前面。
        node_id: 'n2',
        name: '忙死了',
        api_base: 'https://n2.example.net',
        realm: 'main',
        weight: 1,
        accept_new: true,
        retired: false,
        status: 'online',
        online_users: 900,
        load1: 99,
        mem_used_ratio: 1,
        db_ping_ms: 900,
        observed_at: '2026-11-13T02:00:00Z',
      },
      {
        // 已退出：后端算好的 retired，客户端直接用。
        node_id: 'n3',
        name: '已下线',
        api_base: 'https://n3.example.net',
        realm: 'main',
        weight: 50,
        accept_new: false,
        retired: true,
        status: 'online',
        online_users: 0,
        load1: 0,
        mem_used_ratio: 0,
        db_ping_ms: 1,
        observed_at: '2026-11-13T02:00:00Z',
      },
      {
        // 没配对外地址：永远不可选。
        node_id: 'n4',
        name: '无地址',
        api_base: '',
        realm: 'main',
        weight: 50,
        accept_new: true,
        retired: true,
        status: 'unreachable',
        online_users: null,
        load1: null,
        mem_used_ratio: null,
        db_ping_ms: null,
        observed_at: null,
      },
    ],
  };
}

function manifestFor(roster: FedNodeRoster): FedManifest {
  return rosterToManifest(roster);
}

function checkNormalize(): void {
  console.log('── A. normalizeRoster（形状与 null 语义）──');
  const r = normalizeRoster(JSON.parse(JSON.stringify(sampleRoster())));
  check(r !== null, '合法响应能解析');
  if (!r) {
    return;
  }
  check(r.manifest_rev === 12, 'manifest_rev 原样保留');
  check(r.nodes.length === 5, '5 个节点全部保留（探不到的**不会被省略**）', String(r.nodes.length));

  const n1 = r.nodes[1];
  check(n1.status === 'unreachable', 'status 原样保留');
  check(
    n1.load1 === null && n1.mem_used_ratio === null && n1.db_ping_ms === null && n1.online_users === null,
    'null 仍然是 null —— 没有被当成 0',
    JSON.stringify(n1),
  );

  // node_id 是字符串；数字 0 也兼容成 "n0"（协议早期/手写文件出现过数字）。
  const asNumber = normalizeRoster({ manifest_rev: 1, nodes: [{ node_id: 0, api_base: 'https://a.example' }] });
  check(!!asNumber && asNumber.nodes[0].node_id === 'n0', 'node_id 写成数字 0 → 归一成 "n0"');
  const asString = normalizeRoster({ manifest_rev: 1, nodes: [{ node_id: 'n7', api_base: 'https://a.example' }] });
  check(!!asString && asString.nodes[0].node_id === 'n7', 'node_id 写成字符串 "n7" → 原样');

  // 没有节点号的行无法与清单对上，丢弃。
  const noId = normalizeRoster({ manifest_rev: 1, nodes: [{ api_base: 'https://a.example' }, { node_id: 'n1' }] });
  check(!!noId && noId.nodes.length === 1, '缺 node_id 的行被丢弃（清单才是身份权威）');

  // api_base 在 Go 侧是 *string，没配地址时发 null。归一化成空串，
  // 下游只需要判 '' 一种情况（否则每个调用点都要写 `=== null || === ''`）。
  const nullApi = normalizeRoster({ manifest_rev: 1, nodes: [{ node_id: 'n5', api_base: null }] });
  check(!!nullApi && nullApi.nodes[0].api_base === '', 'api_base 为 null → 归一成空串（不是 "null"）');

  check(normalizeRoster(null) === null, 'null 响应 → null');
  check(normalizeRoster({}) === null, '没有 nodes 数组 → null');
  check(normalizeRoster({ nodes: 'nope' }) === null, 'nodes 不是数组 → null');
}

function checkStatuses(): void {
  console.log('\n── B. rosterToStatuses（哪些能参与打分）──');
  const roster = sampleRoster();
  const { statuses, skip } = rosterToStatuses(roster);

  check(statuses['n0'] !== null, 'n0（online + 指标齐全）→ 参与打分');
  const s0 = statuses['n0'];
  check(
    !!s0 && s0.load1 === 0.42 && s0.mem_used_ratio === 0.31 && s0.db_ping_ms === 2 && s0.online_users === 3,
    'n0 的四个指标原样搬进 FedStatus',
    JSON.stringify(s0),
  );
  check(statuses['n1'] === null, 'n1（unreachable）→ 不参与打分（null）');
  check(statuses['n2'] !== null, 'n2（online 但很忙）→ 参与打分（忙不等于不可用）');
  check(skip['n3'] === true, 'n3（retired）→ 进跳过名单');
  check(skip['n4'] === true, 'n4（retired + 空地址）→ 进跳过名单');

  // online 但缺指标：不能当 0 用，只能不参与打分。
  const partial = rosterToStatuses(
    normalizeRoster({
      manifest_rev: 1,
      nodes: [
        {
          node_id: 'n9',
          status: 'online',
          api_base: 'https://n9.example.net',
          load1: null,
          mem_used_ratio: 0.1,
          db_ping_ms: 1,
        },
      ],
    }) as FedNodeRoster,
  );
  check(partial.statuses['n9'] === null, 'online 但 load1 为 null → 不参与打分（不是「负载 0」）');

  // 未知 status 值一律按不可用处理（将来后端加新状态时不会误当成在线）。
  const unknown = rosterToStatuses(
    normalizeRoster({
      manifest_rev: 1,
      nodes: [
        {
          node_id: 'n9',
          status: 'draining',
          api_base: 'https://n9.example.net',
          load1: 0.1,
          mem_used_ratio: 0.1,
          db_ping_ms: 1,
        },
      ],
    }) as FedNodeRoster,
  );
  check(unknown.statuses['n9'] === null, '未知 status → 不参与打分（保守）');

  // 后端本应把「api 为空」算成 retired；万一没算，客户端也要自己兜一层，
  // 否则列表里会出现一条点了没反应的空白地址。
  const noApi = rosterToStatuses(
    normalizeRoster({
      manifest_rev: 1,
      nodes: [{ node_id: 'n8', status: 'online', api_base: null, load1: 0.1, mem_used_ratio: 0.1, db_ping_ms: 1 }],
    }) as FedNodeRoster,
  );
  check(noApi.skip['n8'] === true, '没地址的节点即便 status=online 也进跳过名单（不给空白地址）');
}

function checkRanking(): void {
  console.log('\n── C. 排序（探不到的绝不能排在有数据的前面）──');
  const roster = sampleRoster();
  const m = manifestFor(roster);
  const { statuses, skip } = rosterToStatuses(roster);
  const ranked = rankNodes(m, statuses, { forNewUser: false, skip });
  const order = ranked.map((r) => r.node.id);
  console.log(`       顺序 = ${order.join(' → ')}`);

  check(order[0] === 'n0', '第一名是最健康的 n0');
  check(order[order.length - 1] !== 'n1' || order[1] === 'n2', 'n2（忙）排在 n1（连不上）之前');
  const iN2 = order.indexOf('n2');
  const iN1 = order.indexOf('n1');
  check(iN2 >= 0 && iN1 >= 0 && iN2 < iN1, `忙但活着的 n2（#${iN2 + 1}）在连不上的 n1（#${iN1 + 1}）之前`);
  check(order.indexOf('n3') < 0 && order.indexOf('n4') < 0, 'retired 的 n3/n4 不出现在候选里');

  const scored = ranked.filter((r) => r.reason === 'scored');
  check(scored.length === 2, '有数据的只有 n0 / n2 两台', String(scored.length));
  const minScored = Math.min(...scored.map((r) => r.score));
  check(
    NO_STATUS_SCORE < minScored,
    `无数据分（${NO_STATUS_SCORE}）必须低于任何有数据节点的最低分（${minScored.toFixed(1)}）`,
  );

  // 回归：老实现给无数据节点 1 分，那时「忙到极端的节点」会算出负分而被反超。
  const noStatus = ranked.filter((r) => r.reason === 'no-status');
  check(noStatus.length === 1 && noStatus[0].node.id === 'n1', '只有 n1 是无数据，且排最后');
  check(noStatus[0].score === NO_STATUS_SCORE, `无数据的分数 = ${NO_STATUS_SCORE}`);
}

function checkRosterManifest(): void {
  console.log('\n── D. rosterToManifest（当成一份「没有签名的清单」用）──');
  const m = rosterToManifest(sampleRoster());
  check(m.schema === 1 && m.network === 'dangerous', 'schema/network 合规（否则下游形状校验会直接拒）');
  check(m.rev === 12 && m.issued_at === '2026-11-13T01:00:00Z', 'rev / issued_at 取自花名册头');
  check(m.signatures.length === 0, '没有签名 —— 所以它永远走「未校验 + 人工点选」');
  check(m.nodes.every((n) => n.pubkey === ''), '公钥为空（花名册不带公钥）');
  check(m.nodes[0].api === 'https://n0.example.net', 'api_base → api');
  check(m.nodes[3].api === 'https://n3.example.net', 'retired 节点的地址仍然保留（过滤交给 skip）');
  check(m.revoked.length === 0, 'revoked 留空（retired 由后端算好，不在这里重复表达）');
}

async function checkLoad(): Promise<void> {
  console.log('\n── E. loadNodeRoster（真的发一次请求）──');
  const roster = sampleRoster();
  let seenPath = '';
  const server = http.createServer((req, res) => {
    seenPath = req.url || '';
    res.setHeader('Access-Control-Allow-Origin', '*');
    res.setHeader('Cache-Control', 'no-store');
    if (req.url === '/api/v1/federation/nodes') {
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(roster));
      return;
    }
    res.statusCode = 404;
    res.end('{}');
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const addr = server.address();
  const port = typeof addr === 'object' && addr ? addr.port : 0;
  const origin = `http://127.0.0.1:${port}`;

  const got = await loadNodeRoster(origin);
  check(seenPath === '/api/v1/federation/nodes', `打的是 /api/v1/federation/nodes（实际 ${seenPath}）`);
  check(got !== null && got.nodes.length === 5, '响应能解析成花名册');

  // 老服务端没有这个接口（404）→ null，调用方退回逐台探测。
  const missing = await loadNodeRoster(origin + '/nope');
  check(missing === null, '404 → null（调用方退回逐台探测）');
  const dead = await loadNodeRoster('http://127.0.0.1:1');
  check(dead === null, '连不上 → null（不抛异常）');

  server.close();
}

async function main(): Promise<void> {
  console.log('节点花名册自测（GET /api/v1/federation/nodes）');
  checkNormalize();
  checkStatuses();
  checkRanking();
  checkRosterManifest();
  await checkLoad();
  console.log(
    failed === 0
      ? '\n结论：全部通过'
      : `\n结论：${failed} 项失败 —— 选点可能把用户送到连不上的节点`,
  );
  if (failed > 0) {
    process.exitCode = 1;
  }
}

void main();
