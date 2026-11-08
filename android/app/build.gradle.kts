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

android {
    namespace = "com.dangerous.app"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.dangerous.app"
        minSdk = 24
        targetSdk = 35
        versionCode = 4
        versionName = "0.16.2"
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

// 版本号由构建注入，与 dangerous-src/VERSION 保持同步的机制在此预留。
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
