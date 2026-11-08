// 危险（Dangerous）安卓客户端 · Gradle 设置
//
// 依赖仓库顺序说明：init.gradle 已配腾讯云镜像并置于首位，
// 此处仍显式声明 google()/mavenCentral() 作为兜底 ——
// 换服务器部署时若删掉了 init.gradle，项目仍能独立构建。
pluginManagement {
    repositories {
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    // 🔴 这里刻意不设 RepositoriesMode.FAIL_ON_PROJECT_REPOS。
    //
    // 本机 ~/.gradle/init.gradle 会用 allprojects { repositories { ... } } 注入
    // 腾讯云镜像（maven-public）。若开 FAIL_ON_PROJECT_REPOS，构建直接失败：
    //   "Build was configured to prefer settings repositories over project
    //    repositories but repository 'maven' was added by initialization script"
    //
    // 用默认的 PREFER_PROJECT 行为，两种环境都能工作：
    //   - 有 init.gradle → 项目仓库生效，命中腾讯云镜像（且 init.gradle 里
    //     同时声明了 google() 与 mavenCentral()，兜底不会缺）
    //   - 无 init.gradle → 项目没声明仓库，回落到下面的 settings 仓库
    //     （google() + mavenCentral()），换服务器部署时仍能独立构建
    repositories {
        google()
        mavenCentral()
    }
}

rootProject.name = "Dangerous"
include(":app")
