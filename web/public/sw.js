/* 「危险」的 Service Worker（v0.14.0）。
 *
 * 只做一件事：接住浏览器推送服务转发来的通知，别的一概不管。
 * 故意不写 fetch 事件 —— 没有 fetch handler 就没有缓存层，页面走的永远是网络，
 * 和 v0.13.x 的行为完全一致。给这个 App 加离线缓存只会带来「更新了但页面还是旧的」
 * 这类问题，收益是零（它本来就需要联网）。
 *
 * 兼容性：全篇不用 async/await、不用箭头函数、不用模板字符串。Service Worker
 * 在 Android 5 的老 WebView 里也能装进，用了新语法会在 install 阶段直接语法报错，
 * 表现为「推送开关打开了但永远收不到」。
 */

var DEFAULT_TITLE = '危险';
var DEFAULT_BODY = '你有一条新消息';

self.addEventListener('install', function () {
  // 立即接管，不等旧 SW 释放（本站只有一个 SW，不存在版本错配风险）。
  self.skipWaiting();
});

self.addEventListener('activate', function (event) {
  event.waitUntil(self.clients.claim());
});

/** 当前是否有「正在前台显示」的窗口。有则不弹通知：WS 已经把消息渲染出来了。 */
function hasVisibleClient() {
  return self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(function (list) {
    for (var i = 0; i < list.length; i++) {
      if (list[i].visibilityState === 'visible') return true;
    }
    return false;
  });
}

self.addEventListener('push', function (event) {
  var data = null;
  try {
    data = event.data ? event.data.json() : null;
  } catch (e) {
    // 判据：有的推送服务会夹带一条空载荷（用于保持订阅活跃），
    // 解析失败当空处理，别让整个事件抛异常。
    data = null;
  }
  if (!data || !data.title) {
    data = { title: DEFAULT_TITLE, body: DEFAULT_BODY };
  }

  event.waitUntil(
    hasVisibleClient().then(function (visible) {
      if (visible) return;
      return self.registration.showNotification(data.title, {
        body: data.body || DEFAULT_BODY,
        // 同一个会话的通知互相替换，避免一个群刷出十条通知。
        tag: data.tag || 'dangerous',
        renotify: true,
        icon: '/icons/icon-192.png',
        badge: '/icons/icon-32.png',
        data: { conv: data.conv || null }
      });
    })
  );
});

self.addEventListener('notificationclick', function (event) {
  event.notification.close();
  var payload = event.notification.data || {};
  var conv = payload.conv || null;

  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(function (list) {
      for (var i = 0; i < list.length; i++) {
        var c = list[i];
        if (c.url.indexOf(self.registration.scope) === 0) {
          return c.focus().then(function (focused) {
            // 交给页面自己 push 会话页：SW 不碰 UI，也不需要知道路由结构。
            if (focused && conv) focused.postMessage({ type: 'dangerous:open', conv: conv });
          });
        }
      }
      // 冷启动：把落点塞进 query，页面启动后自行消费并抹掉。
      var url = '/';
      if (conv) url = '/?push_conv=' + encodeURIComponent(JSON.stringify(conv));
      return self.clients.openWindow(url);
    })
  );
});
