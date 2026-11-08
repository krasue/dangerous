# 危险（Dangerous）安卓客户端

原生 Android 客户端（Kotlin + ViewBinding），对接 `dangerous-src` 的 Go 后端。

> 当前状态：**环境与链路骨架已就绪**。能构建、能装、能跑，已实测连通公网后端。
> 业务界面（聊天、朋友圈、通讯录等）尚未实现。

---

## 一、环境要求（已在本机装好并验证）

| 组件 | 版本 | 位置 |
|---|---|---|
| JDK | Temurin 17.0.21 | `~/Library/Java/JavaVirtualMachines/temurin-17.jdk` |
| Android SDK | platform 35/36、build-tools 34/35/36 | `~/Library/Android/sdk` |
| Android Studio | 2026.2（内置 JBR 25.0.4） | `/Applications/Android Studio.app` |
| Gradle | 9.8.2（项目自带 wrapper） | `./gradlew` |
| AGP | 9.0.0 | `build.gradle.kts` |
| NDK / CMake | 27.0.12077973 / 3.22.1 | `$ANDROID_HOME/ndk`、`$ANDROID_HOME/cmake` |
| 模拟器 | emulator 37.2.13 + AVD `probe35`（Android 15 / pixel_6） | — |

### 依赖镜像

- **Gradle 依赖**：`~/.gradle/init.gradle` 配腾讯云 `maven-public` 镜像（三处都配了）。
- **Gradle 发行包**：wrapper 指向 `mirrors.cloud.tencent.com/gradle/`。
  官方地址会 302 跳 GitHub，国内直连常失败。
- **npm**：`~/.npmrc` 已切 `registry.npmmirror.com`。

---

## 二、开始开发

```bash
cd android

# 首次：写本机 SDK 路径（不入 Git）
printf 'sdk.dir=%s/Library/Android/sdk\n' "$HOME" > local.properties

# 构建
./gradlew assembleDebug        # 调试版
./gradlew assembleRelease      # 发布版（需签名，见下）

# 装到模拟器
adb install -r app/build/outputs/apk/debug/app-debug.apk

# 启动
adb shell am start -n com.dangerous.app.debug/com.dangerous.app.MainActivity
```

### 启动模拟器

```bash
emulator -avd probe35 -no-window -no-audio -no-snapshot \
         -gpu swiftshader_indirect -no-boot-anim
```

---

## 三、🔴 踩坑清单（每条都是实测撞出来的）

### 1. Gradle 9.8.2 与 AGP 8.x 不兼容
AGP 8.13.0 直接报：
```
relies on 'org.gradle.api.problems.internal.InternalProblems',
a Gradle internal API that was removed in Gradle 9.6.0
```
AGP 8.7.3 虽能构建，但满屏 `incompatible with Gradle 10` 警告。
**⇒ 必须 AGP 9.x + Gradle 9.8.2。**

### 2. AGP 9 自带 Kotlin 扩展，不要再 apply Kotlin 插件
单独 apply `org.jetbrains.kotlin.android` 会报：
```
Cannot add extension with name 'kotlin', as there is an extension already registered with that name
```
**⇒ AGP 9 只需 `id("com.android.application")`。**

### 3. AGP 9 移除了 `android.kotlinOptions`
旧写法报 `Unresolved reference 'kotlinOptions'`。
**⇒ 改用顶层 `kotlin { compilerOptions { jvmTarget.set(...) } }`。**

### 4. `kotlinx.serialization` 的 `jsonObject` / `jsonPrimitive` 是扩展函数
必须显式 import，否则报 `Unresolved reference`：
```kotlin
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.contentOrNull
```

### 5. `RepositoriesMode.FAIL_ON_PROJECT_REPOS` 与全局 `init.gradle` 冲突
本机 `init.gradle` 用 `allprojects { repositories { ... } }` 注入镜像，
开 FAIL_ON_PROJECT_REPOS 会直接构建失败：
```
Build was configured to prefer settings repositories over project repositories
but repository 'maven' was added by initialization script
```
**⇒ 保持默认 PREFER_PROJECT 行为**，两种环境都能工作。

### 6. `storeFile` 的相对路径基准是**根项目**，不是 app 模块
在 `app/build.gradle.kts` 里直接 `file("x.jks")` 会解析成 `app/x.jks`（找不到），
导致 release **永远产出 unsigned APK**（不报错，静默降级）。
**⇒ 一律用 `rootProject.file(...)`。**

### 7. 健康检查不在 `/api/v1` 下
后端注册的是 `/healthz` 与 `/api/healthz` 两个别名，
`/api/v1/healthz` 会 **404**。客户端用 `ApiClient.getRoot("/api/healthz")`。

### 8. `android:autocompleteHints` 是 API 26+ 框架属性
minSdk 24 下报 `attribute android:autocompleteHints not found`；
appcompat 也没有对应属性。**⇒ 直接不用这个属性。**

### 9. `local.properties` 必须有
`ANDROID_HOME` 只写在 `.zshrc`，非交互 shell（CI / 脚本）读不到 →
`SDK location not found`。项目内必须有 `local.properties` 的 `sdk.dir`。

### 10. macOS 无 `setsid`
后台起模拟器用 `run_in_background` 方式，`nohup ... &` 会随 shell 结束被杀。

---

## 四、与后端的约定（后端零改动的前提）

读了 `dangerous-src` 源码确认：

| 事实 | 依据 |
|---|---|
| 前端零密码学代码 | `web/src/` grep `Seal\|Open\|encrypt\|crypto` 零命中；发消息传明文，服务端加密落库 |
| 服务端可解密 | `crypto/message.go`：「服务端可解密…本版本不提供 E2EE 承诺」 |
| WS 不校验 Origin | `ws/server.go` + `httpapi/ws.go` grep `Origin` 零命中 |
| WS 用一次性 ticket | `ws/ticket.go`：30s TTL、单次消费 |
| 后端无 CORS 中间件 | `app.go` 的 `NewRouter` 只有 `http.NewServeMux()` |

**⇒ 原生客户端只要拼对基址就能直接用，无需后端加 CORS。**

### 接口形状

- 基址：`https://<N0_PUBLIC_HOST>`（`ApiClient.baseUrl`）
- 业务接口：`{base}/api/v1{path}`，`Authorization: Bearer <token>`
- 错误体：`{ "error": { "code": "...", "message": "..." } }`
- 登录响应：`{ token, account: {...}, must_change_password }`
  （`must_change_password=true` 时必须跳改密页）

### 令牌存储

用 `EncryptedSharedPreferences`（Android Keystore 加密），
**不用普通 SharedPreferences** —— token 是 Bearer 凭证，明文落盘等于裸奔。

`device_key` 必须**全局稳定且与账号无关**：后端 `devices` 表按
`(account_id, device_key)` 幂等注册，同 key 跨账号会撞唯一约束。

---

## 五、发布签名

```bash
# 1. 生成密钥库（口令不要用示例值，丢了就无法给已装机用户发更新）
keytool -genkeypair -v -keystore dangerous-release.jks \
        -keyalg RSA -keysize 4096 -validity 10000 -alias dangerous

# 2. 复制配置模板并填入真实值
cp keystore.properties.example keystore.properties
```

`keystore.properties` 与 `*.jks` 已列入 `.gitignore`，**严禁入库**。
文件不存在时 release 走 unsigned，本地能构建，发布前必须补齐。

---

## 六、目录结构

```
android/
├── app/
│   ├── build.gradle.kts          # 模块配置 + 签名逻辑
│   ├── proguard-rules.pro        # 混淆规则
│   └── src/main/
│       ├── AndroidManifest.xml
│       ├── java/com/dangerous/app/
│       │   ├── MainActivity.kt   # 骨架主界面
│       │   ├── data/TokenStore.kt # Keystore 加密令牌存储
│       │   └── net/ApiClient.kt   # HTTP 客户端
│       └── res/                  # 布局、图标、主题
├── gradle/wrapper/               # wrapper（指向腾讯云镜像）
├── build.gradle.kts              # 顶层（AGP 9.0.0）
├── settings.gradle.kts
├── gradle.properties
├── local.properties              # 本机 SDK 路径（不入 Git）
└── keystore.properties.example   # 签名配置模板
```

---

## 七、下一步

1. **定路线**：原生重写 vs Capacitor 套壳 vs 混合（详见
   `/Users/qclaw/workspace/其他文档/安卓开发环境检查 2026年11月08日 11时20分00秒/`）
2. **FCM 决策**：套壳下 Web Push 失效，是否引入 FCM（需后端加约 200 行）
3. **业务实现**：按 Web 端 `web/src/pages/` 的功能清单逐个移植
