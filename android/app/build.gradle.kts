import java.util.Properties

plugins {
    id("com.android.application")
}

// ── 发布签名 ─────────────────────────────────────────────────
// 🔴 keystore.properties 与 *.jks 严禁入库（.gitignore 已排除）。
//    文件不存在时走 unsigned release —— 本地能构建，发布前必须补齐签名。
//
// 🔴 storeFile 的相对路径基准是**根项目**，不是 app 模块。
//    在 app/build.gradle.kts 里直接调 file("x.jks") 会解析成 app/x.jks（找不到），
//    于是 hasReleaseKeystore 恒为 false，release 永远产出 unsigned APK。
//    故这里统一走 rootProject.file()。
val keystorePropsFile = rootProject.file("keystore.properties")
val keystoreProps = Properties().apply {
    if (keystorePropsFile.exists()) {
        keystorePropsFile.inputStream().use { load(it) }
    }
}
val releaseStoreFile = keystoreProps.getProperty("storeFile")?.let { rootProject.file(it) }
val hasReleaseKeystore = releaseStoreFile?.exists() == true

// ── 版本号：唯一来源是仓库根的 VERSION 文件（v0.46.0）────────────────
// 🔴 手改这里的 versionCode / versionName **不算**：本段在每次配置阶段重算并覆盖，
//    手改的会被静默盖掉（不报错）。改版本请改仓库根的 VERSION，不要改这个文件。
//
// 基准路径：android/ 是 Gradle 的**根项目**，仓库根的 VERSION 就是
// rootProject.file("../VERSION")。
// 🔴 别写成 file("../VERSION")：app 模块里 file() 的基准是 app/，会解析成
//    app/../VERSION = android/VERSION（不存在）→ 于是拿到「文件不存在」。
//    这与 README §五 坑 6（storeFile 静默解析错路径）是同一个病。
val repoVersionFile = rootProject.file("../VERSION")

// 断言 1：VERSION 必须存在，且形如 vX.Y.Z。
if (!repoVersionFile.exists()) {
    throw GradleException(
        "找不到仓库根的 VERSION 文件：${repoVersionFile.absolutePath}\n" +
            "  版本号只从这一个文件推导，本文件里的字面量不作数。",
    )
}
val repoVersionRaw = repoVersionFile.readText().trim()
val repoVersionMatch = Regex("^v(\\d+)\\.(\\d+)\\.(\\d+)$").find(repoVersionRaw)
    ?: throw GradleException(
        "VERSION 内容不合法：\"$repoVersionRaw\"（期望形如 v0.46.0，带 v、三段数字）",
    )
val versionParts = repoVersionMatch.groupValues.drop(1).map { part ->
    part.toIntOrNull()
        ?: throw GradleException("VERSION 里的数字段超出 Int 范围：\"$repoVersionRaw\"")
}
val vMajor = versionParts[0]
val vMinor = versionParts[1]
val vPatch = versionParts[2]

// segment 上限：versionCode 是 MAJOR*10000 + MINOR*100 + PATCH，minor/patch 到 100
// 就会进位到上一段，两个不同版本算出同一个号 —— 那正是本段要防的「静默漂移」。
// 真需要三位数的那天，改公式而不是放宽这里。
if (vMinor >= 100 || vPatch >= 100) {
    throw GradleException(
        "VERSION 的次版本/修订号必须小于 100：\"$repoVersionRaw\"\n" +
            "  否则 versionCode = MAJOR*10000 + MINOR*100 + PATCH 会进位撞号。",
    )
}

val derivedVersionCode = vMajor * 10000 + vMinor * 100 + vPatch
val derivedVersionName = repoVersionRaw.removePrefix("v")

// 断言 2：必须严格大于历史上发出去的 6（v0.20.4 的硬编码号）。
// 不大于它，系统会拒绝覆盖安装（INSTALL_FAILED_VERSION_DOWNGRADE 类），
// 老用户只能卸载重装、本地登录态全丢。
val legacyPublishedVersionCode = 6
if (derivedVersionCode <= legacyPublishedVersionCode) {
    throw GradleException(
        "versionCode 必须大于已发布的 $legacyPublishedVersionCode，" +
            "当前 VERSION=$repoVersionRaw 推出 $derivedVersionCode。\n" +
            "  否则老用户无法覆盖安装（系统拒绝降级），只能卸载重装。",
    )
}

// 断言 3：不得低于 android/last-published-code.txt（发布脚本发出的最后一个号）。
// 文件不存在（首次启用本机制 / 全新克隆）时只要求 > 6，由断言 2 兜住。
val lastPublishedCodeFile = rootProject.file("last-published-code.txt")
if (lastPublishedCodeFile.exists()) {
    val lastPublishedRaw = lastPublishedCodeFile.readText().trim()
    val lastPublishedCode = lastPublishedRaw.toIntOrNull()
        ?: throw GradleException(
            "android/last-published-code.txt 内容不是整数：\"$lastPublishedRaw\"\n" +
                "  该文件只应由 deploy/publish-apk.sh 写入。",
        )
    if (derivedVersionCode < lastPublishedCode) {
        throw GradleException(
            "versionCode $derivedVersionCode 低于已发布出去的 $lastPublishedCode" +
                "（android/last-published-code.txt）。\n" +
                "  VERSION=$repoVersionRaw —— 要么忘了升版本，要么在往回退。\n" +
                "  回退发版需要先在真机上确认覆盖安装可行，再手工下调该文件。",
        )
    }
}

android {
    namespace = "com.dangerous.app"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.dangerous.app"
        minSdk = 24
        targetSdk = 35
        // 由上面的 VERSION 推导得出，不要手改（会被覆盖）。
        versionCode = derivedVersionCode
        versionName = derivedVersionName
    }

    signingConfigs {
        if (hasReleaseKeystore) {
            create("release") {
                storeFile = releaseStoreFile
                storePassword = keystoreProps.getProperty("storePassword")
                keyAlias = keystoreProps.getProperty("keyAlias")
                keyPassword = keystoreProps.getProperty("keyPassword")
            }
        }
    }

    buildTypes {
        debug {
            applicationIdSuffix = ".debug"
            versionNameSuffix = "-debug"
        }
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
            if (hasReleaseKeystore) {
                signingConfig = signingConfigs.getByName("release")
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    // 🔴 AGP 9 已移除 android.kotlinOptions（deprecated API 在 AGP 9 直接消失，
    // 报 "Unresolved reference 'kotlinOptions'"）。改用顶层 kotlin { compilerOptions }，
    // 它由 AGP 9 内置的 Kotlin 支持提供，无需 apply Kotlin 插件。
    kotlin {
        compilerOptions {
            jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
        }
    }

    buildFeatures {
        viewBinding = true
        // v0.16.0：设置页与 WebView UA 需要读 BuildConfig.VERSION_NAME。
        // AGP 8+ 默认不再生成 BuildConfig，必须显式打开。
        buildConfig = true
    }

    packaging {
        resources {
            excludes += setOf("/META-INF/{AL2.0,LGPL2.1}")
        }
    }

    // 🔴 不要用 ndk.abiFilters 收窄 ABI：当前没有 C/C++ 代码，
    // 写死会让日后加 NDK 代码时静默丢架构。要收窄等真有原生代码再说。
}

// 版本号已在本文件顶部由 rootProject.file("../VERSION") 注入（v0.46.0 落地），
// 不再需要「预留机制」。
dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("com.google.android.material:material:1.12.0")
    implementation("androidx.constraintlayout:constraintlayout:2.1.4")
    implementation("androidx.recyclerview:recyclerview:1.3.2")
    implementation("androidx.swiperefreshlayout:swiperefreshlayout:1.1.0")

    // 网络
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.squareup.okhttp3:logging-interceptor:4.12.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.8.1")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.6.3")

    // 安全存储：token 不放 SharedPreferences 明文
    implementation("androidx.security:security-crypto:1.1.0-alpha06")

    // 图片加载
    implementation("io.coil-kt:coil:2.6.0")
}
