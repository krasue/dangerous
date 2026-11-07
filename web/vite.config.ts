import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// 开发时代理 /api 到 Go 后端；生产由 nginx 反向代理，前端只发同源请求。
export default defineConfig({
  plugins: [react()],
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
  },
});
