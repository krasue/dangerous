// 顶层构建文件：只声明插件版本，不在此处应用。
//
// 🔴 版本铁律（2026-11-08 实测）：
//   Gradle 9.8.2 与 AGP 8.x 不兼容 —— AGP 8.13.0 会报
//   "relies on 'org.gradle.api.problems.internal.InternalProblems',
//    a Gradle internal API that was removed in Gradle 9.6.0"。
//   AGP 8.7.3 虽能构建，但满屏 "incompatible with Gradle 10" 警告。
//   ⇒ 必须用 AGP 9.x + Gradle 9.8.2。
//
// 🔴 AGP 9.x 自带 Kotlin 扩展：不要再单独 apply
//   org.jetbrains.kotlin.android，否则报
//   "Cannot add extension with name 'kotlin'"。
//   本项目即不 apply 该插件，Kotlin 由 AGP 内置支持。
plugins {
    id("com.android.application") version "9.0.0" apply false
}
