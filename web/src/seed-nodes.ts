// 内置种子节点：联邦多节点自举的可选锚点，**仓库内默认为空 []**。
//
// 为什么默认必须是空数组（不写任何具体域名）：
//   - 单节点部署没有「另一台机器」可写死；当前部署域名由浏览器 location.origin 自动获得，
//     换域名、换服务器都不需要重新构建前端，也不必改任何源码或配置。
//   - 任何写进产物里的域名都会随构建发出去，一旦该域名下线，旧包就带着一个永不消失的死入口。
//
// 种子机制何时才需要：多节点联邦且首屏域名挂了、需要给用户一个备用入口时。
// 构建命令注入即可，不落进源码：
//   DANGEROUS_SEED_NODES='https://node-a.example,https://node-b.example' npm run build
//
// 唯一真源读取函数见 web/scripts/seed-source.ts（vite.config.ts 与两个 selftest 共用）：
//   - 源码侧从本 JSON 导入 SEED_NODES；
//   - 构建期把同一份列表注入 index.html 内联 ES5 救援脚本的占位符；
//   - 守卫：scripts/rescue-inline.selftest.ts + scripts/seed-inject.selftest.ts。
//
// 种子的用途只有两处（都不参与「自动切换」，都只是给用户多一个可点的入口）：
//   - index.html 里那段内联 ES5 探测脚本（bundle 加载不出来时，它是最后一根救命绳）；
//   - 登录页「从内置种子节点拉取目录」按钮（种子为空时按钮隐藏）。

import seeds from '../seed-nodes.json';

declare const __DANGEROUS_SEEDS__: string[] | undefined;

/** 种子节点的 origin（不含路径、不含尾斜杠）；默认空数组，构建期可由 DANGEROUS_SEED_NODES 注入。 */
export const SEED_NODES: string[] =
  typeof __DANGEROUS_SEEDS__ !== 'undefined' ? __DANGEROUS_SEEDS__ : seeds;
