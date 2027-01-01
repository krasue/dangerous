import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import type { Plugin } from 'vite';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname } from 'node:path';
import { readSeedNodes } from './scripts/seed-source.ts';

// 版本号唯一真源是仓库根的 VERSION 文件（make-release.sh 会校验它与 tag 一致）。
// （页面里的版本号曾经写死成 v0.7.0 一路发到 v0.9.2；改读 package.json 后又没人
//  跟着 bump，v0.12.x 时登录页还印着 v0.11.0。所以直接读 VERSION，不再有第二处。）
const version = readFileSync(new URL('../VERSION', import.meta.url), 'utf8').trim();

/**
 * 往 index.html 的 <head> 注入 `<meta name="dangerous-version" content="vX.Y.Z">`
 * （v0.44.0）。
 *
 * 为什么这件事必须发生在**构建期**：`__APP_VERSION__` 是编译进 bundle 的常量，
 * 一个还在跑旧 bundle 的用户，他的代码里根本没有「检查更新」页。而 index.html
 * 每次导航都会被浏览器重新取一次 —— 于是它成了唯一能告诉「旧 bundle」有新版本
 * 的通道。页面里那段内联 ES5 哨兵读的就是这个 meta（见 index.html）。
 *
 * 值来自 `VERSION` 文件，与 `__APP_VERSION__` 同源，**不硬编码**。
 * 只在 build 阶段生效（apply: 'build'）：dev 服务器不注入，哨兵自己会因为
 * 找不到 meta 而静默跳过 —— 本地开发不该被「有新版本」横幅打扰。
 */
function versionMetaPlugin(v: string): Plugin {
  return {
    name: 'dangerous-version-meta',
    apply: 'build',
    transformIndexHtml: {
      order: 'pre',
      handler(html: string): string {
        // 幂等判据必须带上 ` content`（v0.44.0）。
        //
        // 为什么：第一版用的是裸标签名判据，而当时 index.html 的说明性注释里就
        // 写着 <meta name="dangerous-version">（讲清这条 meta 从哪来），于是插件
        // 误以为「已经注入过」而静默什么都不做 —— 由 scripts/version-meta.selftest.ts
        // 抓住。现在 index.html 已刻意不含这个字面量（连标签形状都不写出来，因为
        // selftest 要数产物里真实注入的条数，注释里的同形文本会被算进去）。
        //
        // 所以保留 ` content` 是**防御**，不是对当前源码的描述：「源码里恰好没写」
        // 不是可以依赖的前置条件 —— 注释是写给人看的，下一个人的说明只要写成同一种
        // 形状，裸标签名判据就会静默失效。
        // 推翻它的条件：若 index.html 改由生成器产出、且生成器能保证产物里不含任何
        // 该标签的字符串形态，这个 ` content` 才可以去掉（去掉前先改 selftest 的计数）。
        if (html.indexOf('<meta name="dangerous-version" content') >= 0) {
          return html;
        }
        return html.replace('</head>', `  <meta name="dangerous-version" content="${v}" />\n  </head>`);
      },
    },
  };
}

/**
 * 把 `web/seed-nodes.json`（唯一真源）注入 index.html 内联 ES5 救援脚本。
 *
 * 种子必须随代码下发（自举链不能循环依赖远端），但不必在两处各抄一份硬编码：
 * 源文件写 `var DANGEROUS_SEEDS = [];`（带 @dangerous:seeds 占位注释）占位，构建期替换为
 * ES5 字面量（单引号，禁模板字符串/const，见 rescue-inline.selftest.ts 的 A 段）。
 * 占位符找不到就直接报错，绝不静默产出一份没有种子的救援脚本。
 */
function seedNodesPlugin(): Plugin {
  const seeds = readSeedNodes(dirname(fileURLToPath(import.meta.url)));
  const literal = '[' + seeds.map((s) => "'" + s + "'").join(', ') + ']';
  const PLACEHOLDER = '/* @dangerous:seeds */ []';
  return {
    name: 'dangerous-seed-nodes',
    transformIndexHtml: {
      order: 'pre',
      handler(html: string): string {
        if (html.indexOf(PLACEHOLDER) < 0) {
          throw new Error('index.html 缺少 /* @dangerous:seeds */ [] 占位符，无法注入内置种子');
        }
        return html.replace(PLACEHOLDER, `/* @dangerous:seeds */ ${literal}`);
      },
    },
  };
}

// 开发时代理 /api 到 Go 后端；生产由 nginx 反向代理，前端只发同源请求。
export default defineConfig({
  plugins: [react(), versionMetaPlugin(version), seedNodesPlugin()],
  define: {
    __APP_VERSION__: JSON.stringify(version),
    // 与 seedNodesPlugin 同一个 readSeedNodes 真源：构建期同时驱动 bundle 与内联救援脚本。
    __DANGEROUS_SEEDS__: JSON.stringify(readSeedNodes(dirname(fileURLToPath(import.meta.url)))),
  },
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8081',
        changeOrigin: true,
        // v0.8.0：放行 /api/v1/ws 的 Upgrade 握手，否则本地调试实时消息不通。
        ws: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    sourcemap: true,
    // v0.9.4：把语法降级到 ES2017。默认的 'modules'（≈ES2020）会保留可选链、
    // 空值合并等新语法，iOS 13 以下与老版微信 X5 内核直接语法报错 → 白屏。
    // 注意 esbuild 只转语法、不 polyfill 内置方法：Array.prototype.at、
    // crypto.randomUUID 这类仍需业务代码自己兜底（见 src/uuid.ts、MainLayout）。
    target: 'es2017',
    cssTarget: 'chrome61',
  },
});
