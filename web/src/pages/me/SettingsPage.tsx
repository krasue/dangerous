// 设置页：修改密码（跳既有 /change-password）、退出登录（真实 logout）、
// 外观偏好（跟随系统 / 浅色 / 深色，localStorage + data-theme 真实生效）、
// 消息推送开关（v0.14.0 Web Push）。
import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useAuth } from '../../auth';
import { getThemePreference, setThemePreference } from '../../theme';
import { genderText } from '../../types';
import type { ThemePreference } from '../../types';
import {
  disablePush,
  enablePush,
  getPushConfig,
  pushSupported,
  resolvePushStatus,
  sendTestPush,
  syncSubscription,
} from '../../push';
import type { PushStatus } from '../../push';
import { inAndroidApp, nativeOpenSettings } from '../../native';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';

const THEME_OPTIONS: { value: ThemePreference; label: string }[] = [
  { value: 'auto', label: '跟随系统' },
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
];

/** 各状态下右侧那句短标签。 */
function pushStateText(state: PushStatus): string {
  switch (state) {
    case 'on':
      return '已开启';
    case 'off':
      return '未开启';
    case 'denied':
      return '权限被拒';
    case 'unsupported':
      return '不支持';
    default:
      return '服务端未启用';
  }
}

export default function SettingsPage({ onBack }: { onBack: () => void }) {
  const { account, logout } = useAuth();
  const navigate = useNavigate();
  const nav = useSubNav();
  // v0.16.0：安卓容器里推送由原生前台服务承担，网页 Web Push 不可用。
  const nativeApp = inAndroidApp();
  const [theme, setTheme] = useState<ThemePreference>(getThemePreference);
  const [loggingOut, setLoggingOut] = useState(false);

  // 推送状态：'loading' 期间不渲染开关，避免「先显示未开启、再跳成已开启」的闪烁。
  const [pushState, setPushState] = useState<PushStatus | 'loading'>('loading');
  const [pushBusy, setPushBusy] = useState(false);
  const [pushHint, setPushHint] = useState('');
  const [testResult, setTestResult] = useState('');

  function chooseTheme(value: ThemePreference) {
    setThemePreference(value);
    setTheme(value);
  }

  async function onLogout() {
    if (loggingOut) return;
    setLoggingOut(true);
    // logout() 清空本地会话后，RequireAuth 会自动跳转到 /login。
    await logout();
  }

  // 进页面时对一次账：能力 → 权限 → 订阅。顺便把已有订阅重报给服务端
  // （endpoint 会因浏览器更新而失效，重报比让用户「关掉再开」省事）。
  useEffect(() => {
    let alive = true;
    (async () => {
      if (nativeApp) {
        if (alive) setPushState('unsupported');
        return;
      }
      if (!pushSupported()) {
        if (alive) setPushState('unsupported');
        return;
      }
      try {
        const cfg = await getPushConfig();
        if (!alive) return;
        if (cfg.enabled) {
          // 只有权限已授予时才可能已有订阅，先重报再判定状态。
          await syncSubscription();
        }
        if (!alive) return;
        setPushState(await resolvePushStatus(cfg));
      } catch {
        // 网络失败不阻塞设置页其它功能，按「未开启」展示。
        if (alive) setPushState('off');
      }
    })();
    return () => {
      alive = false;
    };
  }, []);

  async function togglePush() {
    if (pushBusy || pushState === 'loading' || pushState === 'unsupported' || pushState === 'server_disabled') {
      return;
    }
    setPushBusy(true);
    setPushHint('');
    setTestResult('');
    try {
      if (pushState === 'on') {
        await disablePush();
        setPushState('off');
        setPushHint('已关闭。锁屏和新消息提醒都不再发送。');
      } else {
        await enablePush();
        setPushState('on');
        setPushHint('已开启。可以用下面的「发送测试通知」确认能否收到。');
      }
    } catch (e) {
      // 权限被拒后状态会变，重新判定一次比猜准确。
      try {
        const cfg = await getPushConfig();
        setPushState(await resolvePushStatus(cfg));
      } catch {
        setPushState(pushState);
      }
      setPushHint(e instanceof Error ? e.message : '操作失败，请稍后再试');
    } finally {
      setPushBusy(false);
    }
  }

  async function onTestPush() {
    if (pushBusy) return;
    setPushBusy(true);
    setTestResult('');
    try {
      const res = await sendTestPush();
      setTestResult(
        res.sent > 0
          ? `服务端已投递 ${res.sent} 条。没看到弹窗就去系统设置里看本应用的通知权限。`
          : '服务端没有投递成功，请稍后重试。',
      );
    } catch (e) {
      setTestResult(e instanceof Error ? e.message : '发送失败');
    } finally {
      setPushBusy(false);
    }
  }

  const pushHintDefault = (() => {
    if (nativeApp) {
      return '消息通知由 App 管理。点上方「新消息通知」可开关推送、更换服务器地址，或检查后台运行权限。';
    }
    switch (pushState) {
      case 'unsupported':
        // iOS 只有 16.4+ 且「添加到主屏幕」后才支持网页推送，这个前提必须写明，
        // 否则用户会一直点那个开关。
        return '这个浏览器不支持网页推送。iPhone / iPad 需要 iOS 16.4 以上，并先把「危险」添加到主屏幕，从主屏幕打开后再开启。';
      case 'denied':
        return '通知权限被拒绝。请到浏览器（或系统）设置里允许本站通知，然后回到这里重试。';
      case 'server_disabled':
        return '服务端尚未配置推送密钥，暂时无法开启。';
      case 'on':
        return '锁屏或切到其它 App 时也能收到新消息提醒。设为免打扰的会话不会推送。';
      default:
        return '开启后，锁屏或切到其它 App 也能收到新消息提醒；通知内容在传输前已加密到本设备。';
    }
  })();

  return (
    <SubPage title="设置" onBack={onBack}>
      <div className="menu-group-title">账号</div>
      <div className="menu">
        <div className="menu-row menu-row--static">
          <span className="label">微信号</span>
          <span className="val">{account?.username ?? '—'}</span>
        </div>
        <div className="menu-row menu-row--static">
          <span className="label">性别</span>
          <span className="val">{genderText(account?.gender ?? null)}</span>
        </div>
        <button type="button" className="menu-row" onClick={() => navigate('/change-password')}>
          <span className="label">修改密码</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => nav.push('privacy_settings')}>
          <span className="label">隐私设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => nav.push('privacy_notice')}>
          <span className="label">隐私说明</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="menu-group-title">消息通知</div>
      <div className="menu">
        {nativeApp ? (
          <button type="button" className="menu-row" onClick={nativeOpenSettings}>
            <span className="label">新消息通知</span>
            <span className="val">由 App 管理 ›</span>
          </button>
        ) : (
        <button
          type="button"
          className="menu-row"
          onClick={() => void togglePush()}
          disabled={
            pushBusy ||
            pushState === 'loading' ||
            pushState === 'unsupported' ||
            pushState === 'server_disabled'
          }
        >
          <span className="label">新消息推送</span>
          <span className="val">
            {pushState === 'loading' ? '读取中…' : pushBusy ? '处理中…' : pushStateText(pushState)}
          </span>
        </button>
        )}
        {!nativeApp && pushState === 'on' && (
          <button type="button" className="menu-row" onClick={() => void onTestPush()} disabled={pushBusy}>
            <span className="label">发送测试通知</span>
            <span className="chev">›</span>
          </button>
        )}
      </div>
      <p className="settings-hint">{pushHint || pushHintDefault}</p>
      {testResult && <p className="settings-hint">{testResult}</p>}

      <div className="menu-group-title">外观</div>
      <div className="menu">
        {THEME_OPTIONS.map((option) => (
          <button key={option.value} type="button" className="menu-row" onClick={() => chooseTheme(option.value)}>
            <span className="label">{option.label}</span>
            <span className="theme-check" aria-hidden="true">{theme === option.value ? '✓' : ''}</span>
          </button>
        ))}
      </div>
      <p className="settings-hint">选择后立即生效；偏好保存在本机浏览器，不会上传到服务端。</p>

      <div className="menu">
        <button type="button" className="menu-row menu-row--danger" onClick={() => void onLogout()} disabled={loggingOut}>
          <span className="label">{loggingOut ? '正在退出…' : '退出登录'}</span>
        </button>
      </div>
    </SubPage>
  );
}
