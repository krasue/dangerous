/* 「危险」的 Service Worker（v0.14.0；v0.44.0 补了一个**透传** fetch handler）。
 *
 * 只做两件事：接住浏览器推送服务转发来的通知；用一个纯透传的 fetch handler
 * 保住「从浏览器菜单安装网页版」这条路。第二件事不是可选的，理由见下面 fetch 那段。
 *
 * 缓存：仍然**一点都没有**。v0.14.0 的决定是「给这个 App 加离线缓存只会带来
 * 『更新了但页面还是旧的』，收益是零（它本来就需要联网）」，这条决定没变 ——
 * fetch handler 只转发，一个 caches 都不碰。
 *
 * 兼容性：全篇不用 async/await、不用箭头函数、不用模板字符串、不用 let/const。
 * Service Worker 在 Android 5 的老 WebView 里也能装进，用了新语法会在 install
 * 阶段直接语法报错，表现为「推送开关打开了但永远收不到」。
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

/**
 * fetch handler：**纯透传，零缓存**（v0.44.0 新增）。
 *
 * 🔴 为什么还留着它（v0.46.0 之后，理由变过一半，写清楚免得被误删）：
 *    v0.44.0 加它，是为了让 Chromium 派发 `beforeinstallprompt`（当时「我」页那个
 *    入口押在系统安装框上）。v0.46.0 把入口换成「下载安卓安装包」，**页面已经不再
 *    用那个事件** —— 所以它对我们的主路径不再是前提。
 *
 *    但它仍然值得留：
 *      · Chrome 108（移动）/ 112（桌面）之前，**从浏览器菜单安装 / 添加到主屏幕**
 *        这条路要求 SW 带 fetch handler；有些用户就是这么把网页装成快捷方式的
 *        （我们的入口不再引导这条路，但浏览器菜单里那条我们关不掉）。
 *      · 删掉它得让已经装在用户机器上的 SW 再走一次更新周期，而它能带来的收益是零
 *        （它不缓存、不改造响应，行为与「没有 SW」完全一致）。
 *    推翻条件：如果将来确认不再需要这条路，删掉它时**必须同步删掉
 *    `web/scripts/install.selftest.ts` 的 G 段**（那段钉的就是「它在，且是纯透传」）。
 *
 * 🔴 为什么必须真的 respondWith：Chrome 从 112 起会**忽略空的 fetch handler**
 *    （官方原文：Chrome eventually mitigated the problem by ignoring empty handlers）。
 *    写成 `function () {}` 等于没写。
 *
 * 🔴 为什么不是加缓存：见文件头。这里只是把请求原样转发出去，语义与「没有 SW」
 *    完全一致 —— 命中 HTTP 缓存的行为也不变。
 *
 * 过滤条件（刻意选「同源 GET」而不是「只挡 navigate」）：
 *   · 非 GET（POST/PUT/PATCH/DELETE）直接 return，不拦截 —— 被 SW 包一层可能丢
 *     body 或改变 redirect 语义，而它们与「能不能安装」毫无关系；
 *   · 跨域直接 return —— 多一层无意义转发；
 *   · 同源 GET 全部转发。没有再收窄到 `mode === 'navigate'`，因为 Chrome 的可安装性
 *     探测用哪种 mode 发请求没有官方承诺，猜错一次就等于这个功能又白做 ——
 *     而这正是本版要修的那个 bug。
 *
 * 最坏表现（写清楚，方便出事时对号入座）：这个 handler 一旦写错，受影响的是
 * **所有同源 GET**（页面导航 + 全部 /api 请求 + 静态资源），表现是「整站白屏或
 * 接口全红」。所以这里每一步都有 try/catch，且**出任何意外都不 respondWith** ——
 * 不 respondWith 时浏览器按普通网络请求处理，等于退回「没有 SW」的行为。
 */
self.addEventListener('fetch', function (event) {
  try {
    var req = event.request;
    if (!req || req.method !== 'GET') return;

    var origin = self.location.origin;
    var target = '';
    try {
      target = new URL(req.url).origin;
    } catch (e) {
      // url 解析不了：不拦，交给浏览器
      return;
    }
    if (target !== origin) return;

    event.respondWith(
      fetch(req).catch(function () {
        // 网络失败就让它失败：SW 没有离线兜底，也不该有。
        // 这里 catch 只是避免未处理的 rejection 在控制台变成噪音。
        return Response.error();
      })
    );
  } catch (e) {
    // 任何意外都不要 respondWith：退回普通网络请求。
  }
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
