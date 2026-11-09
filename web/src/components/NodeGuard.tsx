// 掉线守卫（v0.25.0 / P3）。
//
// 只在**已登录**时挂载（App 的 RequireAuth 里），职责单一：
// 连续 3 次请求都连不上本节点时，把用户送到另一台可达的节点上去。
//
// 🔴 为什么这里不能像「主动切换」那样用交接票：
// 票据要由**当前节点签发**，而当前节点正是那台已经挂掉的机器 —— 请求发不出去，
// 票就签不出来。所以掉线换节点只能是「跳过去 + 重新登录」，这一版不做无缝。
// 真要做无缝，只能提前签发长有效期票据，那等于在客户端多存一份会话凭证，
// 安全上得不偿失（详见 federation/ticket.go 的取舍说明）。
//
// 反过来，**主动**切换（服务器还活着，比如要排空维护）走的是票据，
// 用户不用重登 —— 见 nodes.ts 的 switchToNode。
import { useEffect, useRef, useState } from 'react';
import { api, onNodeUnreachable } from '../api';
import {
  discover,
  normalizeOrigin,
  setNodeDownNotice,
  survey,
  switchToNode,
  type Candidate,
} from '../nodes';

export function NodeGuard() {
  const [notice, setNotice] = useState('');
  const busy = useRef(false);

  useEffect(() => {
    let alive = true;
    onNodeUnreachable(() => {
      void handle();
    });
    return () => {
      alive = false;
      onNodeUnreachable(null);
    };

    async function handle() {
      if (busy.current) {
        return;
      }
      busy.current = true;
      setNotice('这台服务器连不上了，正在找可用的服务器…');
      try {
        // 清单优先问本节点，问不到就用缓存 —— 恰恰在掉线这一刻，
        // 缓存是唯一还知道「网络里还有谁」的东西。
        const found = await discover();
        if (!alive) {
          return;
        }
        if (!found || !found.trusted) {
          setNotice('暂时找不到可用的服务器，正在重试…');
          window.setTimeout(() => alive && setNotice(''), 4000);
          return;
        }
        const list = await survey(found.manifest);
        if (!alive) {
          return;
        }
        const target = firstReachable(list);
        if (!target) {
          // 网络里只有自己一台（或别的都探不到）：如实说，别假装能切。
          setNotice('暂时没有其它可用的服务器，正在重试…');
          window.setTimeout(() => alive && setNotice(''), 4000);
          return;
        }

        // 先试着走交接票：万一本节点只是「部分接口 502」而签发接口还通，
        // 用户就不用重登。失败就退回「跳过去重登」——两条路都不阻塞。
        setNotice(`正在切换到「${target.node.name || target.node.id}」…`);
        const viaTicket = await switchToNode(api, target.node.id);
        if (viaTicket.ok) {
          return; // location.replace 已经发生，这里不用再做什么
        }
        setNodeDownNotice(
          `原来的服务器（${location.host}）连不上了，已把你送到「${target.node.name || target.node.id}」。` +
            '请重新登录。',
        );
        location.replace(normalizeOrigin(target.node.api) + '/');
      } finally {
        busy.current = false;
      }
    }
  }, []);

  if (!notice) {
    return null;
  }
  return (
    <div className="node-guard" role="status" aria-live="polite">
      <span className="node-guard-text">{notice}</span>
    </div>
  );
}

/** 找一台「不是自己、而且探测通了」的节点。按 survey 的排序取第一台。 */
function firstReachable(list: Candidate[]): Candidate | null {
  for (let i = 0; i < list.length; i++) {
    if (!list[i].self && list[i].reachable) {
      return list[i];
    }
  }
  return null;
}
