package com.dangerous.app

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.util.Log
import androidx.core.content.FileProvider
import java.io.File

/**
 * 唤起系统安装器的结局。
 *
 * 三态而不是布尔：`false` 无法区分「权限没开（要去设置页）」和「装失败了（要说明原因）」，
 * 而这两件事对用户是两段完全不同的操作。
 */
sealed class InstallOutcome {
    /** 系统安装器已被唤起（用户接下来会看到系统自己的确认弹窗）。 */
    data object Launched : InstallOutcome()

    /** 未开启「安装未知应用」：调用方应把用户送到系统设置页，并记住「等他回来续装」。 */
    data object NeedPermission : InstallOutcome()

    /** 真的失败：必须把原因交给用户看。 */
    data class Failed(val reason: String) : InstallOutcome()
}

/**
 * 把下载好的 APK 交给系统安装器。
 *
 * 🔴 本类里**一个空 catch 都不许有**（这也是这个功能存在的意义之一）：
 *    老壳的 `DownloadManager.enqueue` 抛异常被 `catch (ignored: Exception) {}` 吞掉，
 *    用户看到的是「点了没反应」，我们查了两天才知道异常被吃了。
 *    这里每一条失败路径都必须带上人能看懂的原因回到 UI。
 *
 * 为什么不需要存储权限：APK 落在应用私有外部目录（`getExternalFilesDir("apk")`），
 * 通过 `FileProvider` 以 content:// URI 交给安装器，安装器拿到的是**读该 URI 的临时授权**，
 * 而不是「访问整个存储」的权限。
 */
object ApkInstaller {

    private const val TAG = "DangerousUpdate"

    private const val MIME_APK = "application/vnd.android.package-archive"

    /**
     * 当前是否允许安装未知来源应用。
     *
     * Android 8.0（API 26）起是「按应用逐个授权」的运行时开关；
     * 24/25 只有系统级开关、应用无从查询也无从跳转，一律按「可用」处理。
     */
    fun canInstallPackages(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return true
        return context.packageManager.canRequestPackageInstalls()
    }

    /**
     * 构造「安装这个包」的 Intent。构造不出来返回 null（原因已写日志）。
     *
     * 单独暴露是为了让「下载完成」通知的点击也能复用同一个 Intent ——
     * 通知里再拼一份 Intent 就等于有两处需要同步改的 flags 与 MIME。
     */
    fun buildInstallIntent(context: Context, apk: File): Intent? {
        if (!apk.exists()) {
            Log.w(TAG, "安装包不存在：${apk.absolutePath}")
            return null
        }
        if (apk.length() <= 0L) {
            Log.w(TAG, "安装包是 0 字节：${apk.absolutePath}")
            return null
        }
        val uri: Uri = try {
            FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", apk)
        } catch (e: IllegalArgumentException) {
            // 最常见的原因：res/xml/file_paths.xml 没有覆盖这个目录。
            // 这条以前只能靠「点了没反应」来发现，现在至少日志里有一句人话。
            Log.e(TAG, "FileProvider 不认这个路径（检查 res/xml/file_paths.xml）：${apk.absolutePath}", e)
            return null
        }
        return Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, MIME_APK)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
    }

    /**
     * 跳「安装未知应用」授权页（本应用的那一页，不是系统总列表）。
     *
     * @return false 表示这台机器上没有这个设置页（少数深度定制 ROM），
     *         调用方应改给文字指引，而不是让用户对着一个没反应的按钮。
     */
    fun openUnknownSourcesSettings(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return false
        val intent = Intent(
            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.parse("package:${context.packageName}"),
        ).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        return try {
            context.startActivity(intent)
            true
        } catch (e: ActivityNotFoundException) {
            Log.w(TAG, "系统没有「安装未知应用」设置页：${e.javaClass.simpleName}")
            false
        } catch (e: Exception) {
            Log.w(TAG, "打不开「安装未知应用」设置页：${e.javaClass.simpleName}: ${e.message}")
            false
        }
    }

    /**
     * 唤起安装器。
     *
     * 顺序刻意如此：**先查权限再拼 Intent**。反过来的话，未授权时用户会被送到
     * 系统安装器的「已阻止」提示，他得自己找到设置路径 —— 那是把系统错误
     * 当成我们的引导。
     */
    fun launch(context: Context, apk: File): InstallOutcome {
        if (!canInstallPackages(context)) return InstallOutcome.NeedPermission
        val intent = buildInstallIntent(context, apk)
            ?: return InstallOutcome.Failed("安装包无效（不存在、为空或路径未授权）")
        return try {
            context.startActivity(intent)
            InstallOutcome.Launched
        } catch (e: ActivityNotFoundException) {
            // 一台没有 PackageInstaller 的机器（企业管控 / 极端定制 ROM）。
            Log.w(TAG, "没有可处理 apk 的安装器：${e.javaClass.simpleName}")
            InstallOutcome.Failed("这台设备没有可用的安装器，可能被系统策略禁用")
        } catch (e: Exception) {
            Log.w(TAG, "唤起安装器失败：${e.javaClass.simpleName}: ${e.message}")
            InstallOutcome.Failed("唤起安装器失败：${e.javaClass.simpleName}")
        }
    }
}
