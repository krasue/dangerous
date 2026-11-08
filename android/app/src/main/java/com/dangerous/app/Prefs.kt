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

    /** 首次启动的占位提示值，不是硬编码依赖：用户随时可改。 */
    const val DEFAULT_BASE_URL = "https://<N0_PUBLIC_HOST>"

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
