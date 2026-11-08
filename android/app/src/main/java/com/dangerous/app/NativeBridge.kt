package com.dangerous.app

import android.content.Intent
import android.webkit.JavascriptInterface
import com.dangerous.app.data.TokenStore

/**
 * 注入到 WebView 的 JS 对象，名字固定为 DangerousNative。
 *
 * 只挂载在「用户自己填的服务器 origin」上，且所有方法都带 @JavascriptInterface，
 * 低版本 WebView 的反射注入漏洞不适用于此（minSdk 24 / 系统 WebView 可更新）。
 *
 * @JavascriptInterface 的回调运行在 WebView 的 JavaBridge 线程，
 * 凡是碰 UI 或启动 Service 的动作都必须切回主线程。
 */
class NativeBridge(private val activity: MainActivity) {

    @JavascriptInterface
    fun isNative(): Boolean = true

    /** 网页登录成功后同步 token；原生存 Keystore 并据此处启停推送服务。 */
    @JavascriptInterface
    fun setToken(token: String) {
        if (token.isBlank()) return
        TokenStore.saveToken(token)
        activity.runOnUiThread { activity.onNativeTokenChanged() }
    }

    /** 网页登出时清 token 并停掉推送服务。 */
    @JavascriptInterface
    fun clearToken() {
        TokenStore.clearToken()
        activity.runOnUiThread { activity.onNativeTokenChanged() }
    }

    /** 网页设置页「新消息通知（由 App 管理）」入口。 */
    @JavascriptInterface
    fun openSettings() {
        activity.runOnUiThread {
            activity.startActivity(Intent(activity, SetupActivity::class.java))
        }
    }

    /**
     * v0.17.0：网页主题（浅/深）变化时同步原生状态栏底色与图标明暗。
     * 只认 "dark" 为深色，其余一律按浅色处理，避免 JS 侧传脏值。
     */
    @JavascriptInterface
    fun setTheme(theme: String) {
        activity.runOnUiThread { activity.applyThemeToSystemBars(theme == "dark") }
    }

    /** WebView 不支持 blob: + a.download，导出文件改走这里。 */
    @JavascriptInterface
    fun saveFile(base64: String, filename: String) {
        activity.runOnUiThread { activity.saveBase64File(base64, filename) }
    }
}
