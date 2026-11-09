// 站点备案信息展示（v0.21.0）：ICP 备案 + 公安联网备案。
//
// 三件事值得写清楚：
// 1) 数据匿名可读（GET /api/v1/site/filing）—— 备案号按规定要展示在面向公众的
//    页面上，而本站最外层那一页就是登录页，所以这条读请求不能带鉴权。
// 2) 两个查询链接由**服务端**算好（icp_url / police_url），前端不重抄备案号格式。
//    哪个平台、哪个参数名，这套知识只该存在于服务端一处。
// 3) 模块级缓存 + inflight 去重：登录 / 注册 / 改密 / 等待审批四个页面都挂这个组件，
//    来回切换时不该反复打同一个接口；它又是全站唯一「未登录也发」的请求。
import { useEffect, useState } from 'react';
import { api } from '../api';
import type { SiteFilingView } from '../types';

let cached: SiteFilingView | null = null;
let inflight: Promise<SiteFilingView> | null = null;

/** 管理端保存成功后回填缓存，避免同一会话里登录页还显示旧备案号。 */
export function primeSiteFiling(v: SiteFilingView): void {
  cached = v;
  inflight = null;
}

function load(): Promise<SiteFilingView> {
  if (cached) return Promise.resolve(cached);
  if (!inflight) {
    inflight = api<SiteFilingView>('/site/filing')
      .then((v) => {
        cached = v;
        inflight = null;
        return v;
      })
      .catch((err) => {
        inflight = null; // 失败不缓存：下次进认证页还有机会重试
        throw err;
      });
  }
  return inflight;
}

/**
 * 一行或两行备案号，居中显示。
 * 两项都没配时返回 null —— 不占位、不留空白，登录页看起来和以前一模一样。
 */
export function SiteFiling({ className }: { className?: string }) {
  const [data, setData] = useState<SiteFilingView | null>(cached);

  useEffect(() => {
    if (data) return;
    let alive = true;
    void load()
      .then((v) => {
        if (alive) setData(v);
      })
      .catch(() => {
        // 拿不到就整块不显示。备案行缺失是合规问题，但登录页因此报错是可用性问题，
        // 后者更紧急 —— 而且这条请求失败通常是断网，那时用户本来就登不进来。
      });
    return () => {
      alive = false;
    };
  }, [data]);

  if (!data || (!data.icp_text && !data.police_text)) return null;

  const cls = className ? `site-filing ${className}` : 'site-filing';
  return (
    <div className={cls}>
      {data.icp_text &&
        (data.icp_url ? (
          <a className="site-filing-item" href={data.icp_url} target="_blank" rel="noopener noreferrer">
            {data.icp_text}
          </a>
        ) : (
          <span className="site-filing-item">{data.icp_text}</span>
        ))}
      {data.police_text &&
        (data.police_url ? (
          <a className="site-filing-item" href={data.police_url} target="_blank" rel="noopener noreferrer">
            {data.police_text}
          </a>
        ) : (
          <span className="site-filing-item">{data.police_text}</span>
        ))}
    </div>
  );
}
