import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { HashRouter } from 'react-router-dom';
import { AuthProvider } from './auth';
import { initTheme } from './theme';
import { subscribeInstallPrompt } from './install';
import App from './App';
import './styles.css';

// 🔴 必须在 createRoot **之前**挂 beforeinstallprompt 监听（v0.44.0）。
//
// Chrome 只在页面满足可安装条件后派发**一次**该事件，并顺手弹它自己的
// mini-infobar。等 React 挂完、等「我」页渲染完再挂监听，事件早就发过了 ——
// 于是 canPromptInstall() 永远是 false，「安装到桌面」入口永远不出现，
// 而失败是静默的（没有任何报错，只是入口不见了）。
//
// 这一行是「安装到桌面」功能能不能用的唯一开关，挪到下面任何位置都会退化成摆设。
subscribeInstallPrompt();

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
