// 管理后台 · 备案信息（v0.21.0）：维护登录页底部展示的 ICP 备案号与公安联网备案号。
//
// 取舍：
//  · 两串都是「填了就有、留空就消失」，所以不做启用开关 —— 留空本身就是关闭，
//    多一个开关只会产生「开了但没填」这种既显示不出来又让人以为配好了的状态。
//  · 预览直接用登录页那套 CSS（.site-filing），不做像素级仿制：仿制品一旦和真实
//    渲染分叉，管理员看到的就不是用户看到的。
//  · 保存后回填 SiteFiling 组件的模块级缓存，否则同一会话里登录页还会显示旧号。
import { useEffect, useState } from 'react';
import { api } from '../../../api';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { primeSiteFiling } from '../../../components/SiteFiling';
import type { SiteFilingView } from '../../../types';

const MAX_LEN = 64;

export default function SiteFilingPage() {
  const nav = useSubNav();
  const [icp, setIcp] = useState('');
  const [police, setPolice] = useState('');
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState('');

  useEffect(() => {
    void api<SiteFilingView>('/site/filing')
      .then((v) => {
        setIcp(v.icp_text);
        setPolice(v.police_text);
      })
      .catch((err) => setError(err instanceof Error ? err.message : String(err)))
      .then(() => setLoading(false));
  }, []);

  async function save() {
    if (busy) return;
    setBusy(true);
    setError('');
    setSaved('');
    try {
      const v = await api<SiteFilingView>('/admin/site/filing', {
        method: 'PUT',
        body: JSON.stringify({ icp_text: icp.trim(), police_text: police.trim() }),
      });
      // 服务端会归一化（折叠空白、抓公安备案数字段），以返回值为准回填，
      // 免得输入框里留着和实际存储不一致的写法。
      setIcp(v.icp_text);
      setPolice(v.police_text);
      primeSiteFiling(v);
      setSaved(v.icp_text || v.police_text ? '已保存，登录页立即生效' : '已清空，登录页不再显示备案行');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const dirty = !loading;

  return (
    <SubPage title="备案信息" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {saved && <div className="banner sub-banner" data-kind="info">{saved}</div>}

      <div className="ui-sec">
        <span className="ui-sec-title">登录页展示</span>
      </div>
      <div className="ui-card">
        <div className="ui-form">
          <label className="ui-field">
            <span className="ui-label">ICP 备案号</span>
            <input
              className="ui-input"
              value={icp}
              onChange={(e) => setIcp(e.target.value)}
              maxLength={MAX_LEN}
              placeholder="沪ICP备12345678号-1"
              disabled={loading}
            />
            <span className="ui-hint">按工信部备案系统里的原文填写；点开跳到工信部查询页。留空则不显示这一行。</span>
          </label>

          <label className="ui-field">
            <span className="ui-label">公安联网备案号</span>
            <input
              className="ui-input"
              value={police}
              onChange={(e) => setPolice(e.target.value)}
              maxLength={MAX_LEN}
              placeholder="沪公网安备 31011502001234号"
              disabled={loading}
            />
            <span className="ui-hint">
              必须含「公网安备」四个字。中间那串数字会自动抽出来拼成公安部查询链接，
              点开直达本条备案。留空则不显示这一行。
            </span>
          </label>
        </div>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">效果预览</span>
        <span className="ui-sec-note">登录页底部</span>
      </div>
      <div className="ui-card">
        <div className="site-filing site-filing--preview">
          {icp.trim() ? <span className="site-filing-item">{icp.trim()}</span> : null}
          {police.trim() ? <span className="site-filing-item">{police.trim()}</span> : null}
          {!icp.trim() && !police.trim() ? (
            <span className="site-filing-empty">两项都为空，登录页不显示备案行</span>
          ) : null}
        </div>
      </div>

      <div className="ui-form">
        <button
          type="button"
          className="ui-btn ui-btn--primary ui-btn--block"
          onClick={() => void save()}
          disabled={busy || !dirty}
        >
          {busy ? '保存中…' : '保存'}
        </button>
      </div>

      <div className="ui-foot">
        备案号是公开信息，改这里不影响任何已有数据；每次保存都会记一条操作日志。
      </div>
    </SubPage>
  );
}
