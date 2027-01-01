package com.dangerous.app

import android.content.Context
import android.net.Uri

/**
 * 普通偏好：服务器地址、通知开关、服务重启标志。
 *
 * 这里不放 token —— token 一律走 [com.dangerous.app.data.TokenStore] 的
 * EncryptedSharedPreferences（Android Keystore 加密）。
 */
object Prefs {

    private const val FILE = "dangerous_prefs"
    private const val KEY_BASE_URL = "base_url"
    private const val KEY_PUSH_ENABLED = "push_enabled"
    private const val KEY_NEED_RESTART = "need_restart"

    /**
     * v0.46.0：等用户去系统设置里开「安装未知应用」的那个 APK 的路径。
     *
     * 为什么要落盘而不是只放内存：用户去设置页的那一趟，App 进程完全可能被
     * 系统回收（低内存机型上很常见）。回来时如果这个状态只活在内存里，
     * 用户就会看到一个停在「待安装」的界面，而点下去没有任何反应 ——
     * PRD P0-5 要求「回来后自动续上」，所以状态必须能跨进程存活。
     *
     * 空串 = 没有待装任务（不是 null：SharedPreferences 的 String 缺省值就是 null，
     * 用空串可以让「键不存在」与「已清空」在调用侧统一成一次 isNullOrBlank 判断）。
     */
    private const val KEY_PENDING_APK = "pending_install_apk"

    /**
     * 无内置服务器地址：首次启动必须先由用户在设置页填写部署域名（随部署变化，
     * 客户端不预设任何域名、也不必随换域名重新发 APK）。
     */
    const val DEFAULT_BASE_URL = ""

    private fun sp(context: Context) =
        context.applicationContext.getSharedPreferences(FILE, Context.MODE_PRIVATE)

    fun baseUrl(context: Context): String =
        sp(context).getString(KEY_BASE_URL, "").orEmpty()

    fun setBaseUrl(context: Context, url: String) {
        sp(context).edit().putString(KEY_BASE_URL, url).apply()
    }

    fun hasServer(context: Context): Boolean = baseUrl(context).isNotBlank()

    fun pushEnabled(context: Context): Boolean =
        sp(context).getBoolean(KEY_PUSH_ENABLED, false)

    fun setPushEnabled(context: Context, on: Boolean) {
        sp(context).edit().putBoolean(KEY_PUSH_ENABLED, on).apply()
    }

    /** Android 15 前台服务超时后置位，下次打开 App 时由 MainActivity 恢复服务。 */
    fun needRestart(context: Context): Boolean =
        sp(context).getBoolean(KEY_NEED_RESTART, false)

    fun setNeedRestart(context: Context, value: Boolean) {
        sp(context).edit().putBoolean(KEY_NEED_RESTART, value).apply()
    }

    /** 待安装 APK 的绝对路径；空串表示没有待装任务。 */
    fun pendingApk(context: Context): String =
        sp(context).getString(KEY_PENDING_APK, "").orEmpty()

    fun setPendingApk(context: Context, path: String) {
        sp(context).edit().putString(KEY_PENDING_APK, path).apply()
    }

    /**
     * 规范化用户输入的服务器地址。
     *
     * 规则：无 scheme 补 https、去尾斜杠、只接受 http/https、host 必须非空。
     * 返回 null 表示格式不合法，UI 应提示而不是保存。
     *
     * 注意：地址必须指向 nginx 那一层（同时托管前端 dist 并反代 /api/），
     * 不能填后端 :8081 —— 后端不提供静态资源，/assets/ 根绝对路径会 404。
     */
    fun normalize(input: String): String? {
        var s = input.trim()
        if (s.isEmpty()) return null
        if (!s.contains("://")) s = "https://$s"
        val u = Uri.parse(s)
        val scheme = u.scheme?.lowercase()
        if (scheme != "http" && scheme != "https") return null
        if (u.host.isNullOrBlank()) return null
        return s.trimEnd('/')
    }
}
