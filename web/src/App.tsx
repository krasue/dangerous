import { Navigate, Outlet, Route, Routes } from 'react-router-dom';
import { useAuth } from './auth';
import Login from './pages/Login';
import Register from './pages/Register';
import Pending from './pages/Pending';
import ChangePassword from './pages/ChangePassword';
import MainLayout from './pages/MainLayout';
import { NodeGuard } from './components/NodeGuard';

function Loading() {
  return (
    <div className="auth-scene">
      <div style={{ color: 'var(--muted)' }}>加载中…</div>
    </div>
  );
}

function RequireAuth() {
  const { account, loading, mustChangePassword } = useAuth();
  if (loading) return <Loading />;
  if (!account) return <Navigate to="/login" replace />;
  if (mustChangePassword) return <Navigate to="/change-password" replace />;
  // NodeGuard 只在登录后挂载：登录页自己有一套「换一台试试」的入口，
  // 两边逻辑不同（那边还没有会话，谈不上交接）。
  return (
    <>
      <NodeGuard />
      <Outlet />
    </>
  );
}

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      <Route path="/register" element={<Register />} />
      <Route path="/pending" element={<Pending />} />
      <Route element={<RequireAuth />}>
        <Route path="/change-password" element={<ChangePassword />} />
        <Route path="/" element={<MainLayout />} />
      </Route>
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  );
}
