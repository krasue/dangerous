# 危险（Dangerous）安卓客户端 · 混淆规则

# 🔴 WebView JS Bridge：R8 默认规则虽含 @JavascriptInterface 保留，但显式写死更保险。
#    NativeBridge 的方法一旦被重命名/移除，网页端调 DangerousNative.setToken() 会静默失败，
#    表现为「登录了却收不到推送」——只有装 release 包真跑才能发现。
-keepclassmembers class com.dangerous.app.NativeBridge {
    @android.webkit.JavascriptInterface public *;
}
-keepnames class com.dangerous.app.NativeBridge

# 🔴 v0.46.0：更新能力的四个新方法（getClientInfo / checkUpdate / startUpdate /
#    getUpdateState）同样必须活下来。它们失效的表现比 setToken 更隐蔽：
#    网页的判据是 `typeof DangerousNative.getClientInfo !== 'function'`，
#    方法被 R8 重命名或删掉后，网页会认定「这是老壳」，于是把用户引导去浏览器
#    下载 —— 功能看起来「能用（跳浏览器了）」，只是永远用不上应用内更新。
#    上面那条 -keepclassmembers 已覆盖全部 @JavascriptInterface 方法，这里再加
#    一条显式规则，是为了让「新增的桥方法」这件事在混淆配置里留痕、可被 review 到。
-keepclassmembers class com.dangerous.app.NativeBridge {
    public java.lang.String getClientInfo();
    public void checkUpdate();
    public void startUpdate();
    public java.lang.String getUpdateState();
}

# kotlinx.serialization：保留生成的 serializer
-keepattributes *Annotation*, InnerClasses
-dontnote kotlinx.serialization.**
-keepclassmembers class com.dangerous.app.** {
    *** Companion;
}
-keepclasseswithmembers class com.dangerous.app.** {
    kotlinx.serialization.KSerializer serializer(...);
}

# OkHttp
-dontwarn okhttp3.**
-dontwarn okio.**
-dontwarn org.conscrypt.**
