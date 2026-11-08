package com.dangerous.app.data

import android.content.Context
import android.content.SharedPreferences
import androidx.security.crypto.EncryptedSharedPreferences
import androidx.security.crypto.MasterKey

/**
 * 令牌存储。
 *
 * 🔴 为什么不用普通 SharedPreferences：token 是 Bearer 凭证，
 *    明文落盘在 root 设备上等于裸奔。EncryptedSharedPreferences 用
 *    Android Keystore 里的 master key 加密，密钥不出系统。
 *
 * 与 Web 端的差异：Web 端 token 存 localStorage（Web 端无法避免），
 * 原生端有 Keystore，就该用 Keystore。
 */
object TokenStore {

    private const val FILE = "dangerous_secure_prefs"
    private const val KEY_TOKEN = "auth_token"
    private const val KEY_DEVICE_KEY = "device_key"

    private lateinit var prefs: SharedPreferences

    fun init(context: Context) {
        if (::prefs.isInitialized) return
        val app = context.applicationContext
        val masterKey = MasterKey.Builder(app)
            .setKeyScheme(MasterKey.KeyScheme.AES256_GCM)
            .build()
        prefs = EncryptedSharedPreferences.create(
            app,
            FILE,
            masterKey,
            EncryptedSharedPreferences.PrefKeyEncryptionScheme.AES256_SIV,
            EncryptedSharedPreferences.PrefValueEncryptionScheme.AES256_GCM,
        )
    }

    fun currentToken(): String? = prefs.getString(KEY_TOKEN, null)

    fun saveToken(token: String) {
        prefs.edit().putString(KEY_TOKEN, token).apply()
    }

    fun clearToken() {
        prefs.edit().remove(KEY_TOKEN).apply()
    }

    /**
     * 设备标识。
     *
     * 🔴 必须稳定且全局唯一：后端 devices 表按 (account_id, device_key) 幂等注册，
     *    这个 key 同时用于 WS 绑定与推送去重（跳过「正连着 WS 的设备」）。
     *    同一浏览器换账号时不能变，否则会撞上旧的 device_key
     *    （见 v0.12.2 devices_key_uq 坑）。所以这里与账号无关、全局唯一。
     */
    fun deviceKey(): String {
        prefs.getString(KEY_DEVICE_KEY, null)?.let { return it }
        val key = java.util.UUID.randomUUID().toString()
        prefs.edit().putString(KEY_DEVICE_KEY, key).apply()
        return key
    }

    /**
     * 原生 WS 专用 device key（v0.16.0）。
     *
     * 必须与网页 localStorage 里的 dangerous.device_key 不同：hub 是「一个
     * device_key 一条连接」语义，两者相同会互相顶掉，表现为「消息要刷新才出来」
     * （同 v0.12.2 devices_key_uq 那类坑）。前缀符合服务端正则
     * ^[A-Za-z0-9._-]{1,128}$。
     */
    fun nativeDeviceKey(): String = "native-" + deviceKey()
}
