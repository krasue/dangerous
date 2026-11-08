import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import { readFileSync } from 'node:fs';

// 版本号唯一真源是仓库根的 VERSION 文件（make-release.sh 会校验它与 tag 一致）。
// （页面里的版本号曾经写死成 v0.7.0 一路发到 v0.9.2；改读 package.json 后又没人
//  跟着 bump，v0.12.x 时登录页还印着 v0.11.0。所以直接读 VERSION，不再有第二处。）
const version = readFileSync(new URL('../VERSION', import.meta.url), 'utf8').trim();

// 开发时代理 /api 到 Go 后端；生产由 nginx 反向代理，前端只发同源请求。
export default defineConfig({
  plugins: [react()],
  define: {
    __APP_VERSION__: JSON.stringify(version),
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
