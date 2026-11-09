import { useNavigate } from 'react-router-dom';
import { setToken } from '../api';
import { SiteFiling } from '../components/SiteFiling';

export default function Pending() {
  const navigate = useNavigate();

  function backToLogin() {
    setToken(null);
    navigate('/login', { replace: true });
  }

  return (
    <div className="auth-scene">
      <div className="auth-card">
        <div className="armband" aria-hidden="true" />
        <h1>危险</h1>
        <p className="sub">Dangerous</p>
        <div className="banner" data-kind="info">你的申请已提交，等待管理员批准后才能登录。</div>
        <button type="button" className="btn-primary" onClick={backToLogin}>返回登录</button>
        <SiteFiling />
      </div>
    </div>
  );
}
