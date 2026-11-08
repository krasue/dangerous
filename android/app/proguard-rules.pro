# 危险（Dangerous）安卓客户端 · 混淆规则

# 🔴 WebView JS Bridge：R8 默认规则虽含 @JavascriptInterface 保留，但显式写死更保险。
#    NativeBridge 的方法一旦被重命名/移除，网页端调 DangerousNative.setToken() 会静默失败，
#    表现为「登录了却收不到推送」——只有装 release 包真跑才能发现。
-keepclassmembers class com.dangerous.app.NativeBridge {
    @android.webkit.JavascriptInterface public *;
}
-keepnames class com.dangerous.app.NativeBridge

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
