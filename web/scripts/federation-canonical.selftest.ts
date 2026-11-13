// `src/federation.ts` 规范化字符串的防回归自测（不引依赖、不进 vite build）。
//
// 🔴 这个文件存在的唯一理由：
//    跨语言签名契约只有**一份**书面记录，就是 Go 的
//    `federation.CanonicalString`（server/internal/federation/manifest.go:258-278）。
//    v0.31.0 在 Go 侧往规范串里加了一行 `authority=<node>;pubkey=<...>`，
//    而 web/src/federation.ts 的 `canonicalManifest` 没跟上 —— 之后签出的
//    每一份清单在浏览器里都验签失败，`loadManifest` 恒为 trusted=false，
//    表现为「登录页永远只有一个服务器、掉线也不会自动换」。
//    故障静默、跨语言、只在一部分版本上出现，靠人工 review 抓不住，
//    所以把「确切字节」钉进这个测试。
//
// 三层断言（由强到弱依次是「真契约」→「本仓库约定」→「端到端」）：
//   1. 服务端 golden 向量（server/internal/federation/testdata/canonical_vectors.json）
//      —— 存在就逐字节比对，这是唯一权威；不存在就打印提示并跳过（不允许静默通过）。
//   2. 本地钉死的期望串（含换行符位置、字段顺序、authority 行有无）。
//   3. 真签名往返：用 Node 的 WebCrypto 生成 ed25519 密钥签一份清单，
//      再走 `verifyManifest` 验回来 —— 证明「改了这串之后确实验得过」。
//
// 跑法（Node ≥ 22，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/federation-canonical.selftest.ts
//
// 失败时退出码为 1。想确认这个测试真的会红：把 src/federation.ts 里
// `lines.push('authority=' + ...)` 那两行注释掉再跑一次。
import { readFileSync, existsSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import {
  canonicalManifest,
  canonicalTime,
  hasAuthority,
  verifyManifest,
  type FedManifest,
} from '../src/federation.ts';

const HERE = dirname(fileURLToPath(import.meta.url));
const REPO = join(HERE, '..', '..');
const GOLDEN = join(REPO, 'server', 'internal', 'federation', 'testdata', 'canonical_vectors.json');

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

/** 逐字节比较，失败时把两边的「可见化」版本打出来（换行会被标成 \n）。 */
function sameBytes(name: string, got: string, want: string): void {
  const ok = got === want;
  check(ok, name);
  if (!ok) {
    console.log(`       实际 ${JSON.stringify(got)}`);
    console.log(`       期望 ${JSON.stringify(want)}`);
    // 逐行 diff：看哪一行不同比看一整串更省时间。
    const g = got.split('\n');
    const w = want.split('\n');
    const n = Math.max(g.length, w.length);
    for (let i = 0; i < n; i += 1) {
      if (g[i] !== w[i]) {
        console.log(`       第 ${i + 1} 行：实际 ${JSON.stringify(g[i])} / 期望 ${JSON.stringify(w[i])}`);
      }
    }
  }
}

const POLICY = {
  probe_timeout_ms: 800,
  probe_replicas: 6,
  sticky_minutes: 30,
  max_load_bp: 8500,
  ticket_ttl_hours: 720,
};

/**
 * 基准清单：与 Go 侧 `manifest_test.go` 的 `fixedManifest()` 同形，
 * 只多了一个 authority（v0.31.0 之后服务端**无条件**写它）。
 */
function baseManifest(): FedManifest {
  return {
    schema: 1,
    network: 'dangerous',
    rev: 4,
    issued_at: '2026-11-09T15:30:00Z',
    issued_by: 'n0',
    authority: { node: 'n0', pubkey: 'PUB0' },
    nodes: [
      {
        id: 'n0',
        name: '树莓派',
        api: 'https://<N0_PUBLIC_HOST>',
        pubkey: 'PUB0',
        realm: 'main',
        realm_mode: 'owner',
        roles: ['relay'],
        weight: 50,
        accept_new: true,
      },
    ],
    policy: POLICY,
    revoked: [],
    signatures: [],
  };
}

// ────────────────────── 1. 服务端 golden 向量（最高权威）──────────────────────

interface GoldenVector {
  name?: string;
  manifest: unknown;
  canonical: string;
  /** 规范串的**字节数**（按 UTF-8 算，中文节点名是多字节）。 */
  canonical_length?: number;
  canonical_sha256_hex?: string;
}

function loadGolden(): GoldenVector[] | null {
  if (!existsSync(GOLDEN)) {
    return null;
  }
  try {
    const raw = JSON.parse(readFileSync(GOLDEN, 'utf8')) as unknown;
    const list = Array.isArray(raw)
      ? raw
      : ((raw as { vectors?: unknown }).vectors as unknown);
    if (!Array.isArray(list)) {
      console.log('FAIL golden 向量文件结构不认识（既不是数组，也没有 vectors 数组）');
      failed += 1;
      return null;
    }
    return list as GoldenVector[];
  } catch (e) {
    console.log(`FAIL golden 向量文件读不动：${String(e)}`);
    failed += 1;
    return null;
  }
}

function checkGolden(): void {
  console.log('\n── 1. 服务端 golden 向量 ──');
  const vectors = loadGolden();
  if (vectors === null) {
    console.log('SKIP server/internal/federation/testdata/canonical_vectors.json 尚不存在');
    console.log('     （按 Go 源码 manifest.go:258-278 对齐；服务端向量一旦产出，重跑本测试即交叉验证）');
    return;
  }
  if (vectors.length === 0) {
    console.log('FAIL golden 向量文件是空的');
    failed += 1;
    return;
  }
  for (let i = 0; i < vectors.length; i += 1) {
    const v = vectors[i];
    const label = v.name ?? `#${i + 1}`;
    // manifest 允许写成对象，也允许写成「原始 JSON 文本」—— 两种都按解析后的结构比对，
    // 因为签名覆盖的是结构，不是 JSON 文本（键序/空白都无关）。
    const manifest =
      typeof v.manifest === 'string'
        ? (JSON.parse(v.manifest) as FedManifest)
        : (v.manifest as FedManifest);
    const got = canonicalManifest(manifest);
    sameBytes(`golden ${label}`, got, v.canonical);

    // 再独立核一遍「字节数」与「sha256」：这两项由 Go 侧算出，
    // 与 canonical 字段互为交叉校验 —— 万一 canonical 被编辑器改了换行风格，
    // 长度和摘要仍然会把它抓出来。
    const bytes = Buffer.from(got, 'utf8');
    if (typeof v.canonical_length === 'number') {
      check(
        bytes.length === v.canonical_length,
        `golden ${label}：UTF-8 字节数 = ${v.canonical_length}`,
        `实际 ${bytes.length}`,
      );
    }
    if (typeof v.canonical_sha256_hex === 'string') {
      const sha = createHash('sha256').update(bytes).digest('hex');
      check(
        sha === v.canonical_sha256_hex,
        `golden ${label}：sha256 与 Go 侧一致`,
        `实际 ${sha}\n期望 ${v.canonical_sha256_hex}`,
      );
    }
  }
}

// ────────────────────── 2. 本地钉死的期望串 ──────────────────────

function checkPinned(): void {
  console.log('\n── 2. 钉死的期望串（含换行位置与字段顺序）──');

  // (a) 有 authority：**这就是 v0.31.0 之后线上每一份清单的形状**。
  const withAuth = baseManifest();
  const wantWithAuth =
    'dangerous-manifest-v1\n' +
    'network=dangerous\n' +
    'rev=4\n' +
    'issued_at=2026-11-09T15:30:00Z\n' +
    'issued_by=n0\n' +
    'authority=n0;pubkey=PUB0\n' +
    'policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720\n' +
    'node=id=n0;name=树莓派;api=https://<N0_PUBLIC_HOST>;pubkey=PUB0;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true\n' +
    'revoked=\n';
  const gotWithAuth = canonicalManifest(withAuth);
  sameBytes('有 authority：整串逐字节相等', gotWithAuth, wantWithAuth);
  check(
    gotWithAuth.split('\n').length === 10 && gotWithAuth.endsWith('\n'),
    '有 authority：9 行 + 末尾换行（split 出 10 段，最后一段为空）',
    JSON.stringify(gotWithAuth.split('\n')),
  );
  check(
    gotWithAuth.indexOf('authority=n0;pubkey=PUB0\n') >= 0,
    'authority 行在 issued_by 之后、policy 之前',
  );
  check(
    gotWithAuth.indexOf('authority=') < gotWithAuth.indexOf('policy='),
    'authority 必须在 policy 之前（顺序错了签名一样对不上）',
  );

  // (b) 没有 authority 键（v0.30.0 及更早签出的清单）：不得多出那一行。
  const legacy = baseManifest();
  delete (legacy as { authority?: unknown }).authority;
  check(!hasAuthority(legacy), '老清单（无 authority 键）：hasAuthority 为 false');
  const wantLegacy = wantWithAuth.replace('authority=n0;pubkey=PUB0\n', '');
  sameBytes('老清单：整串逐字节相等（与 Go fixedManifest 的 golden 同形）', canonicalManifest(legacy), wantLegacy);
  check(
    canonicalManifest(legacy).indexOf('authority=') < 0,
    '老清单：规范串里**不出现** authority=',
  );

  // (c) authority 存在但 node 是空串（JSON 往返的常见产物）：同 (b)。
  const blank = baseManifest();
  blank.authority = { node: '', pubkey: '' };
  check(!hasAuthority(blank), 'authority.node 为空串：hasAuthority 为 false');
  sameBytes('空 authority：整串与老清单一致', canonicalManifest(blank), wantLegacy);

  // (d) 只有空白字符的 node 也算「没声明」（Go 用 strings.TrimSpace 判）。
  const spaces = baseManifest();
  spaces.authority = { node: '  ', pubkey: 'PUB0' };
  check(!hasAuthority(spaces), 'authority.node 只有空白：hasAuthority 为 false');
  sameBytes('空白 authority：整串与老清单一致', canonicalManifest(spaces), wantLegacy);

  // (e) 多节点 + 吊销名单（行序必须稳定，n0 在 n1 之前）。
  const multi = baseManifest();
  multi.rev = 5;
  multi.nodes.push({
    id: 'n1',
    name: '阿里云',
    api: 'https://a.example',
    pubkey: 'PUB1',
    realm: 'main',
    realm_mode: 'owner',
    roles: ['relay', 'store'],
    weight: 30,
    accept_new: false,
  });
  multi.revoked = ['n7', 'n9'];
  const gotMulti = canonicalManifest(multi);
  check(
    gotMulti.indexOf(
      'node=id=n1;name=阿里云;api=https://a.example;pubkey=PUB1;realm=main;realm_mode=owner;roles=relay,store;weight=30;accept_new=false',
    ) >= 0,
    '多节点：第二个节点的行逐字节正确（roles 逗号拼接、accept_new=false）',
  );
  check(gotMulti.indexOf('id=n0') < gotMulti.indexOf('id=n1'), '多节点：节点行按切片顺序，n0 在 n1 之前');
  check(gotMulti.indexOf('revoked=n7,n9\n') > 0, '吊销名单：逗号拼接且以换行结尾');

  // (e2) api 结尾的斜杠**不许**被规范化掉（服务端签的是原文；我们只压换行）。
  const slash = baseManifest();
  slash.nodes[0].api = 'https://n0.example.net/';
  check(
    canonicalManifest(slash).indexOf('api=https://n0.example.net/;') > 0,
    'api 尾斜杠原样保留（不许规范化）',
    canonicalManifest(slash),
  );

  // (e3) roles 空数组 → 空串（输出 `roles=`），不是 `roles=[]`、也不是省略。
  const noRoles = baseManifest();
  noRoles.nodes[0].roles = [];
  check(canonicalManifest(noRoles).indexOf(';roles=;') > 0, '空 roles → `roles=`（空串）', canonicalManifest(noRoles));

  // (f) 名字里的换行不得破坏「一行一节点」（Go 的 oneLine：\r\n → \r → \n 顺序不可换）。
  const nl = baseManifest();
  nl.nodes[0].name = '树莓\n派\r\n二号';
  const gotNl = canonicalManifest(nl);
  check(gotNl.indexOf('name=树莓 派 二号') >= 0, 'oneLine：\\n 与 \\r\\n 各替换成一个空格');
  check(
    gotNl.split('\n').length === 10,
    'oneLine：换行被压平，行数不变（9 行）',
    JSON.stringify(gotNl.split('\n')),
  );

  // (g) 时间归一：同一瞬间的不同写法必须拼出同一串（Go 用 UTC().Truncate(秒)）。
  check(canonicalTime('2026-11-09T23:30:00.123456789+08:00') === '2026-11-09T15:30:00Z', 'canonicalTime：带时区 + 纳秒 → UTC 整秒');
  check(canonicalTime('2026-11-09T15:30:00Z') === '2026-11-09T15:30:00Z', 'canonicalTime：已是 UTC 整秒时原样');
}

// ────────────────────── 3. 真签名往返 ──────────────────────

interface KeyPair {
  pubB64: string;
  sign: (text: string) => Promise<string>;
}

async function makeKeyPair(): Promise<KeyPair | null> {
  const subtle = globalThis.crypto ? globalThis.crypto.subtle : undefined;
  if (!subtle) {
    return null;
  }
  try {
    const pair = (await subtle.generateKey({ name: 'Ed25519' }, true, ['sign', 'verify'])) as CryptoKeyPair;
    const rawPub = new Uint8Array((await subtle.exportKey('raw', pair.publicKey)) as ArrayBuffer);
    let bin = '';
    for (let i = 0; i < rawPub.length; i += 1) {
      bin += String.fromCharCode(rawPub[i]);
    }
    return {
      pubB64: btoa(bin),
      sign: async (text: string) => {
        const sig = new Uint8Array(
          (await subtle.sign({ name: 'Ed25519' }, pair.privateKey, new TextEncoder().encode(text))) as ArrayBuffer,
        );
        let s = '';
        for (let i = 0; i < sig.length; i += 1) {
          s += String.fromCharCode(sig[i]);
        }
        return btoa(s);
      },
    };
  } catch {
    return null;
  }
}

async function checkRoundTrip(): Promise<void> {
  console.log('\n── 3. 真签名往返（verifyManifest）──');
  const kp = await makeKeyPair();
  if (!kp) {
    console.log('SKIP 这个 Node 没有 WebCrypto Ed25519（<18.4 或未启用），跳过签名往返');
    return;
  }

  // (a) 有 authority、签的是 authority 自己：必须 trusted。
  const m = baseManifest();
  m.nodes[0].pubkey = kp.pubB64;
  m.authority = { node: 'n0', pubkey: kp.pubB64 };
  m.signatures = [{ node: 'n0', alg: 'ed25519', sig: await kp.sign(canonicalManifest(m)) }];
  const v1 = await verifyManifest(m);
  check(v1.trusted && v1.verify === 'valid', 'authority 自签：trusted=true / verify=valid', JSON.stringify(v1));

  // (b) 改一个字节（把 api 换掉）：必须 invalid。
  const tampered = baseManifest();
  tampered.nodes[0].pubkey = kp.pubB64;
  tampered.authority = { node: 'n0', pubkey: kp.pubB64 };
  tampered.nodes[0].api = 'https://attacker.example';
  tampered.signatures = [{ node: 'n0', alg: 'ed25519', sig: m.signatures[0].sig }];
  const v2 = await verifyManifest(tampered);
  check(!v2.trusted && v2.verify === 'invalid', '改过内容：trusted=false / verify=invalid', JSON.stringify(v2));

  // (c) 老清单（无 authority）：任一节点自签即可（兼容期口径，与 Go 情形三一致）。
  const legacy = baseManifest();
  delete (legacy as { authority?: unknown }).authority;
  legacy.nodes[0].pubkey = kp.pubB64;
  legacy.signatures = [{ node: 'n0', alg: 'ed25519', sig: await kp.sign(canonicalManifest(legacy)) }];
  const v3 = await verifyManifest(legacy);
  check(v3.trusted && v3.verify === 'valid', '老清单无 authority：trusted=true / verify=valid', JSON.stringify(v3));

  // (d) 声明了 authority=n1 但签名是 n0 做的：必须有 authority 却被绕过 → 拒。
  //     这条是 v0.31.0 的核心：不能让「随便哪个成员节点」替签发权背书。
  const kp2 = await makeKeyPair();
  if (!kp2) {
    console.log('SKIP authority 串位用例（第二次生成密钥失败）');
    return;
  }
  const swapped = baseManifest();
  swapped.nodes = [
    { ...swapped.nodes[0], pubkey: kp.pubB64 },
    {
      id: 'n1',
      name: 'n1',
      api: 'https://n1.example',
      pubkey: kp2.pubB64,
      realm: 'main',
      realm_mode: 'owner',
      roles: ['relay'],
      weight: 50,
      accept_new: true,
    },
  ];
  swapped.authority = { node: 'n1', pubkey: kp2.pubB64 };
  // 用 n0 的密钥签（签名内容是对的，但签名者不是 n1）
  swapped.signatures = [{ node: 'n0', alg: 'ed25519', sig: await kp.sign(canonicalManifest(swapped)) }];
  const v4 = await verifyManifest(swapped);
  check(
    !v4.trusted && v4.verify === 'invalid',
    '有 authority 但只有别人的签名：rejected（声明了签发权就必须有它的签名）',
    JSON.stringify(v4),
  );

  // (e) 完全没有签名：invalid（不是 unsupported）。
  const unsigned = baseManifest();
  unsigned.signatures = [];
  const v5 = await verifyManifest(unsigned);
  check(!v5.trusted && v5.verify === 'invalid', '无签名：trusted=false / verify=invalid', JSON.stringify(v5));
}

async function main(): Promise<void> {
  console.log('federation 规范化串自测（对照 Go federation.CanonicalString）');
  checkGolden();
  checkPinned();
  await checkRoundTrip();
  console.log(
    failed === 0
      ? '\n结论：全部通过'
      : `\n结论：${failed} 项失败 —— 规范化串与服务端不一致时，客户端会**静默**失去全部选点能力`,
  );
  if (failed > 0) {
    process.exitCode = 1;
  }
}

void main();
