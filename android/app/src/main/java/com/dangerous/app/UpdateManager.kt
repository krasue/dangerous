package com.dangerous.app

import android.app.PendingIntent
import android.content.Context
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import java.io.File

/**
 * 更新能力的状态机 + 与网页的协议出口。
 *
 * 设计上的三个「只有一个」：
 *  1. **只有一个状态源**（本类）。网页不维护自己的「下载到哪了」，它只读
 *     [stateJson]；原生也不弹自己的对话框，只在发现新版时把数据交给网页。
 *     两套 UI 各自算进度，就会出现两个不一样的百分比 —— 那看起来就是坏了。
 *  2. **只有一条 JSON 出口**（[UpdateWire]）。所有发往网页的负载都由
 *     kotlinx.serialization 构造，绝不用字符串拼接拼 JSON。
 *  3. **只有一个执行线程**（主线程）。状态字段只在主线程读写，
 *     下载跑在 IO 线程但进度回调立刻切回主线程再改状态，因此不需要锁。
 *
 * 状态取值与 PRD 9.2 的七态对应：
 * idle（未获取 / 已是最新）、checking、found、downloading、verifying、ready、
 * installing、failed。
 */
class UpdateManager(private val host: MainActivity) {

    /** 对外暴露的状态。`wire` 是发给网页的字符串，改它等于改协议。 */
    enum class State(val wire: String) {
        Idle("idle"),
        Checking("checking"),
        Found("found"),
        Downloading("downloading"),
        Verifying("verifying"),
        Ready("ready"),
        Installing("installing"),
        Failed("failed"),
    }

    companion object {
        private const val TAG = "DangerousUpdate"

        /** 「下载完成」通知的 id（与 PushService 的 9001/9002 不冲突）。 */
        private const val NOTIF_DOWNLOADED_ID = 9003

        /** 兜底文案：任何没被显式分类的失败都不许变成空白。 */
        private const val FALLBACK_ERROR = "更新失败，请稍后重试"
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    private val appContext: Context = host.applicationContext

    private val downloader = ApkDownloader.forContext(appContext)

    // ── 状态（写入只在主线程；读取可能来自 JS Bridge 线程）───────────
    // 🔴 全部 @Volatile：getClientInfo()/getUpdateState() 是**同步**的
    //    @JavascriptInterface 方法，跑在 WebView 的 JavaBridge 线程上，直接读
    //    这几个字段。不加 volatile 的话可能读到一个陈旧的 progress（网页会看到
    //    进度卡住），排查起来是「偶发、只在真机上」，最费时间的那一类。
    @Volatile
    private var state: State = State.Idle

    @Volatile
    private var progress: Int = 0

    @Volatile
    private var remote: RemoteVersion? = null

    @Volatile
    private var error: String? = null

    /**
     * 「上次检查的结论是已是最新」。
     *
     * 为什么需要这个额外的布尔：`idle` 同时承担「还没查过」和「查过，已最新」
     * 两种含义（协议里的八个状态是固定的），而网页要显示「已是最新」而不是
     * 一直转圈。与其让网页去猜「version 是不是等于我自己」，不如原生直接说清。
     * 这是对既有字段的**追加**，不影响只认四个字段的网页。
     */
    private var upToDate: Boolean = false

    private var downloadJob: Job? = null

    // ── 协议出口 ──────────────────────────────────────────────────────

    /**
     * `getClientInfo()` 的返回体，见 [UpdateWire.clientInfo]。
     *
     * 网页靠它判断「我是不是新壳」：老壳（0.20.4）根本没有这个方法，
     * 所以网页那边的判据是 `typeof DangerousNative.getClientInfo !== 'function'`。
     */
    fun clientInfoJson(): String =
        UpdateWire.clientInfo(BuildConfig.VERSION_CODE, BuildConfig.VERSION_NAME)

    /** `getUpdateState()` 的返回体。字段名与 PRD 约定一致。 */
    fun stateJson(): String =
        UpdateWire.state(
            state = state.wire,
            progress = progress,
            version = remote?.name,
            error = error,
            upToDate = upToDate,
        )

    // ── 检查更新 ──────────────────────────────────────────────────────

    /**
     * 检查更新。
     *
     * @param silent true = 启动时的静默检查：**失败什么都不做**（不报错、不打扰），
     *        只有「确实有新版本」才通知网页（PRD P0-3 / P1-6）。
     *        false = 用户手动点「检查更新」：无论结果如何都给出明确状态
     *        （PRD 6「用户手动点检查更新，永远立即给结果」）。
     */
    fun checkUpdate(silent: Boolean) {
        host.runOnUiThread {
            when (state) {
                State.Checking, State.Downloading, State.Verifying, State.Installing -> {
                    // 已经在忙，别叠加请求：两个 checking 会让后回来的那个覆盖先回来的结果。
                    Log.i(TAG, "忽略重复的检查请求（当前 ${state.wire}）")
                    return@runOnUiThread
                }
                else -> Unit
            }
            state = State.Checking
            error = null
            if (!silent) publish()

            scope.launch {
                val base = Prefs.baseUrl(appContext)
                val fetched = UpdateChecker.fetchLatest(base)
                applyCheckResult(fetched, silent)
            }
        }
    }

    private fun applyCheckResult(fetched: RemoteVersion?, silent: Boolean) {
        host.runOnUiThread {
            if (fetched == null) {
                // 🔴 静默降级：断网 / 404 / 清单坏了都走这里。
                // 静默检查时**一个字都不发**给网页 —— 断网打开 App 必须毫无异样。
                remote = null
                upToDate = false
                progress = 0
                state = State.Idle
                error = null
                if (silent) {
                    Log.i(TAG, "静默检查未取到版本信息，不打扰用户")
                } else {
                    state = State.Failed
                    error = "未获取到版本信息（网络或服务端不可用）"
                    publish()
                }
                return@runOnUiThread
            }

            remote = fetched
            if (UpdateChecker.isNewer(fetched, BuildConfig.VERSION_CODE)) {
                state = State.Found
                upToDate = false
                error = null
                publish()
            } else {
                state = State.Idle
                upToDate = true
                error = null
                publish()
            }
        }
    }

    // ── 下载 → 校验 → 安装 ────────────────────────────────────────────

    /** `startUpdate()`：内部状态机跑完「下载 → 校验 → 安装」。 */
    fun startUpdate() {
        host.runOnUiThread {
            when (state) {
                State.Downloading, State.Verifying, State.Installing -> {
                    Log.i(TAG, "忽略重复的更新请求（当前 ${state.wire}）")
                    return@runOnUiThread
                }
                else -> Unit
            }
            val target = remote
            if (target == null) {
                fail("还没有可用的版本信息，请先检查更新")
                return@runOnUiThread
            }
            downloadJob?.cancel()
            state = State.Downloading
            progress = 0
            error = null
            publish()
            downloadJob = scope.launch { runDownload(target) }
        }
    }

    private suspend fun runDownload(target: RemoteVersion) {
        var lastPercent = -1
        val outcome = downloader.download(
            url = target.url,
            versionName = target.name,
            expectedSha256 = target.sha256,
            expectedSize = target.size,
        ) { read, total ->
            // 🔴 这个回调在 IO 线程触发。状态字段只在主线程改，所以先切回来。
            host.runOnUiThread {
                if (state != State.Downloading && state != State.Verifying) return@runOnUiThread
                val percent = if (total > 0L) {
                    ((read * 100L) / total).toInt().coerceIn(0, 100)
                } else {
                    0
                }
                if (percent != lastPercent) {
                    lastPercent = percent
                    progress = percent
                    if (percent >= 100 && state == State.Downloading) {
                        // 字节到齐了，但还没算摘要 —— 这一步会花一点点时间，
                        // 不给个状态的话按钮会僵在「下载中 100%」。
                        state = State.Verifying
                    }
                    publish()
                }
            }
        }

        host.runOnUiThread {
            when (outcome) {
                is DownloadOutcome.Success -> {
                    progress = 100
                    state = State.Ready
                    error = null
                    publish()
                    // P1-4：下载完成发一条通知（复用 PushService 已有的「新消息」渠道）。
                    notifyDownloaded(target, outcome.file)
                    // 下载→校验→安装是同一次点击里跑完的；需要授权时会停在 ready 等用户回来。
                    installNow(outcome.file)
                }
                is DownloadOutcome.CheckFailed -> fail(outcome.reason)
                is DownloadOutcome.Failed -> fail(outcome.reason)
                DownloadOutcome.Cancelled -> {
                    progress = 0
                    state = State.Idle
                    error = null
                    publish()
                }
            }
        }
    }

    /**
     * 唤起安装器（必要时先要权限，并记住「等用户回来续装」）。
     *
     * 这个函数可以在两种时机被调：用户点「下载并安装」之后，以及用户从
     * 「安装未知应用」设置页回来之后（[onResume]）。两条路都必须走同一份逻辑，
     * 否则「回来后自动续上」与「手动点安装」会各自演化出不同的判据。
     */
    private fun installNow(apk: File) {
        if (!apk.exists() || apk.length() <= 0L) {
            fail("安装包不存在或为空，请重新下载")
            return
        }
        val outcome = ApkInstaller.launch(appContext, apk)
        when (outcome) {
            InstallOutcome.Launched -> {
                // 已经交给系统安装器，不再需要「等回来续装」。
                Prefs.setPendingApk(appContext, "")
                state = State.Installing
                progress = 100
                error = null
                publish()
            }
            InstallOutcome.NeedPermission -> {
                // 记住待装文件：用户去设置页点「允许」、返回 App 时 [onResume] 自动续上，
                // 不需要他再点一遍「安装」。
                Prefs.setPendingApk(appContext, apk.absolutePath)
                state = State.Ready
                progress = 100
                error = null
                publish()
                if (!ApkInstaller.openUnknownSourcesSettings(appContext)) {
                    fail("这台设备打不开「安装未知应用」设置页，请到系统设置里手动允许本应用安装应用")
                }
            }
            is InstallOutcome.Failed -> fail(outcome.reason)
        }
        Log.i(TAG, "安装尝试结果：${outcome.javaClass.simpleName}")
    }

    /**
     * 每次回到前台调一次。
     *
     * 两个职责，都对应「用户以为坏了」的场景：
     *  1. 刚从「安装未知应用」设置页回来且已授权 → **自动续装**，别让他再点一遍；
     *  2. 刚从系统安装器回来但没装成（用户取消）→ 把 `installing` 退回 `ready`，
     *     否则界面会永远停在「安装中」，而实际上什么都没在装。
     */
    fun onResume() {
        host.runOnUiThread {
            val pending = Prefs.pendingApk(appContext)
            if (pending.isNullOrBlank()) {
                if (state == State.Installing) {
                    Log.i(TAG, "从安装器回来但仍未安装完成，退回 ready 让用户可重试")
                    state = State.Ready
                    publish()
                }
                return@runOnUiThread
            }

            val apk = File(pending)
            if (!apk.exists()) {
                Prefs.setPendingApk(appContext, "")
                fail("安装包已被系统清理，请重新下载")
                return@runOnUiThread
            }
            if (!ApkInstaller.canInstallPackages(appContext)) {
                // 用户去了设置页但没允许。保持静默：他可能只是想先看看，
                // 反复弹「你还没允许」等于把他往外推。
                Log.i(TAG, "仍在等「安装未知应用」授权，暂不续装")
                return@runOnUiThread
            }
            Log.i(TAG, "已获得安装权限，自动续装：${apk.name}")
            installNow(apk)
        }
    }

    /** 统一失败出口。空文案不许流到网页（否则界面上什么都没说）。 */
    private fun fail(message: String) {
        state = State.Failed
        error = message.ifBlank { FALLBACK_ERROR }
        publish()
    }

    private fun publish() {
        host.emitUpdateEvent(stateJson())
    }

    /** Activity 销毁时收尾：取消下载协程与在途请求，避免泄漏一个指向死 Activity 的引用。 */
    fun detach() {
        downloadJob?.cancel()
        downloader.cancel()
        scope.cancel()
    }

    // ── 通知（P1-4）──────────────────────────────────────────────────

    /**
     * 「下载完成，点击安装」。
     *
     * 🔴 复用 [PushService.CHANNEL_MESSAGES]，**不新建渠道**：通知设置里多出一个
     *    「应用更新」分类，与已有的「新消息」并列，用户会以为自己开了两个开关。
     *    渠道不存在时（从未启动过推送服务）由 [PushService.ensureChannels] 补建 ——
     *    补的是同一个 id，不是第二个渠道。
     */
    private fun notifyDownloaded(target: RemoteVersion, apk: File) {
        val installIntent = ApkInstaller.buildInstallIntent(appContext, apk)
        if (installIntent == null) {
            // 装不了就别发一条点不动的通知。
            Log.w(TAG, "安装 Intent 构造失败，跳过「下载完成」通知")
            return
        }
        PushService.ensureChannels(appContext)
        val pendingIntent = PendingIntent.getActivity(
            appContext,
            NOTIF_DOWNLOADED_ID,
            installIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(appContext, PushService.CHANNEL_MESSAGES)
            .setSmallIcon(R.drawable.ic_stat_dangerous)
            .setContentTitle("下载完成")
            .setContentText("点击安装 v${target.name}")
            .setStyle(NotificationCompat.BigTextStyle().bigText("点击安装 v${target.name}"))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setAutoCancel(true)
            .setContentIntent(pendingIntent)
            .build()
        try {
            NotificationManagerCompat.from(appContext)
                .notify(NOTIF_DOWNLOADED_ID, notification)
        } catch (e: SecurityException) {
            // Android 13+ 未授予 POST_NOTIFICATIONS。更新提示本来就走 App 内弹窗，
            // 这里少一条通知不影响可用性，记一行日志即可。
            Log.i(TAG, "没有通知权限，跳过「下载完成」通知：${e.javaClass.simpleName}")
        }
    }
}
