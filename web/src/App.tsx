import { Navigate, Outlet, Route, Routes } from 'react-router-dom';
import { useAuth } from './auth';
import Login from './pages/Login';
import Register from './pages/Register';
import Pending from './pages/Pending';
import ChangePassword from './pages/ChangePassword';
import MainLayout from './pages/MainLayout';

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
  return <Outlet />;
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
