import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { HashRouter } from 'react-router-dom';
import { AuthProvider } from './auth';
import { initTheme } from './theme';
// 🔴 v0.46.0：这一行必须是「副作用式 import」，且要在 createRoot **之前**。
//
// 原生壳会在页面加载完成前就把下载进度推给网页（`window.__dangerousUpdate`）——
// 下载是壳里跑的，切页面不打断它，所以「下载完成」这条很可能早于 React 挂载。
// native.ts 在模块求值时就挂上这个全局回调；晚一行 import，就可能永久丢掉第一条。
//
// （v0.44.0 这里挂的是 beforeinstallprompt 监听，为了让 PWA 安装入口有机会出现。
//   v0.46.0 把入口语义整体换成「下载安卓安装包」之后，那套事件捕获已经删掉了。）
import './native';
import App from './App';
import './styles.css';

// 在首帧渲染前恢复外观偏好，避免深色用户出现浅色闪屏。
initTheme();

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <HashRouter>
      <AuthProvider>
        <App />
      </AuthProvider>
    </HashRouter>
  </StrictMode>,
);
