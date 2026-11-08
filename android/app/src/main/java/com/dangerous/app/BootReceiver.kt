package com.dangerous.app

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.Build
import com.dangerous.app.data.TokenStore

/**
 * 开机 / 应用更新后尽力恢复推送服务。
 *
 * Android 12+ 禁止从后台启动前台服务，Android 15 还禁止 BOOT_COMPLETED 启动
 * dataSync 类型 FGS，所以这里**不承诺成功**：捕获异常后由用户下次打开 App 时
 * 由 MainActivity 检测 Prefs.needRestart() 并恢复。
 *
 * 这是「尽力可达」的一部分，不是可靠投递机制。消息本身由服务端
 * message_deliveries + 上线 sync 补推兜底，不会丢。
 */
class BootReceiver : BroadcastReceiver() {

    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED,
            Intent.ACTION_LOCKED_BOOT_COMPLETED,
            Intent.ACTION_MY_PACKAGE_REPLACED -> Unit
            else -> return
        }
        if (!Prefs.hasServer(context) || !Prefs.pushEnabled(context)) return
        if (TokenStore.currentToken().isNullOrBlank()) return

        try {
            val service = Intent(context, PushService::class.java)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(service)
            } else {
                context.startService(service)
            }
        } catch (ignored: Exception) {
            // ForegroundServiceStartNotAllowedException 等：静默，等用户打开 App。
        }
    }
}
