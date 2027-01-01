// 内置种子节点的唯一真源读取函数（构建期与自检共用，杜绝第二处硬编码）。
//
// 默认 web/seed-nodes.json 为空数组 []：种子只用于「联邦多节点自举」，
// 单节点部署没有任何外部种子可写死 —— 当前部署域名由 location.origin 自动获得，
// 换域名不需要重新构建、也不需要改任何配置。
//
// 需要多节点自举时，构建命令加环境变量即可，不落进源码：
//   DANGEROUS_SEED_NODES='https://node-a.example,https://node-b.example' npm run build
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

export function readSeedNodes(webDir: string): string[] {
  const fromEnv = process.env.DANGEROUS_SEED_NODES;
  const seeds: string[] = fromEnv === undefined
    ? JSON.parse(readFileSync(join(webDir, 'seed-nodes.json'), 'utf8'))
    : fromEnv.split(',').map((s) => s.trim().replace(/\/+$/, '')).filter(Boolean);
  if (!Array.isArray(seeds)) {
    throw new Error('seed-nodes.json 必须是字符串数组');
  }
  for (const s of seeds) {
    if (!/^https?:\/\/[^\s/]+$/.test(s)) {
      throw new Error(`内置种子必须是裸 origin（http(s)://host[:port]，无路径）：${s}`);
    }
  }
  return seeds;
}
