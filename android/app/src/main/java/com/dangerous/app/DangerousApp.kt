package com.dangerous.app

import android.app.Activity
import android.app.Application
import android.os.Bundle
import com.dangerous.app.data.TokenStore

/**
 * Application：初始化 Keystore，并跟踪「App 是否在前台」。
 *
 * 前台抑制通知用：网页里的 WS 已经把消息渲染出来了，此时原生不该再弹一条系统通知。
 * 用 ActivityLifecycleCallbacks 而不是在 MainActivity 里手写，是因为设置页也是
 * 一个 Activity，切过去时仍应算前台。
 */
class DangerousApp : Application() {

    companion object {
        @Volatile
        @JvmStatic
        var foreground: Boolean = false
            private set
    }

    override fun onCreate() {
        super.onCreate()
        TokenStore.init(this)
        registerActivityLifecycleCallbacks(object : ActivityLifecycleCallbacks {
            override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) {}
            override fun onActivityStarted(activity: Activity) { foreground = true }
            override fun onActivityResumed(activity: Activity) { foreground = true }
            override fun onActivityPaused(activity: Activity) {}
            override fun onActivityStopped(activity: Activity) { foreground = false }
            override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) {}
            override fun onActivityDestroyed(activity: Activity) {}
        })
    }
}
