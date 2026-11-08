# 危险（Dangerous）安卓客户端 · 混淆规则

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
