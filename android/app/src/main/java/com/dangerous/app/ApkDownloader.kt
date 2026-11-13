package com.dangerous.app

import android.content.Context
import android.util.Log
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.File
import java.io.FileOutputStream
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 一次下载的结局。
 *
 * 为什么不是 `Result<File>`：`Result` 只带一个 Throwable，而这里「校验失败」
 * 与「网络失败」对用户是**两句不同的文案**（PRD 9.2：`下载失败，重试` /
 * `安装包校验失败，重新下载`），必须能分辨。用字符串传原因也够，但调用方就要
 * 靠比字符串分派 —— 那是把判据埋进文案里。
 */
sealed class DownloadOutcome {
    /** 下载完成且 sha256 与清单一致，文件已落到目标路径。 */
    data class Success(val file: File) : DownloadOutcome()

    /** 字节到了但摘要不符：包可能被截断、被替换，或清单写错了。文件已删除。 */
    data class CheckFailed(val reason: String) : DownloadOutcome()

    /** 网络 / 磁盘 / HTTP 状态失败。已有分片保留，重试可以续传。 */
    data class Failed(val reason: String) : DownloadOutcome()

    /** 用户主动取消。分片保留，下次可续。 */
    data object Cancelled : DownloadOutcome()
}

/**
 * APK 下载器。
 *
 * 🔴 三条硬约束（每条都对应 PRD 里的一条验收）： *  1. **不申请任何存储权限**：落点是 `getExternalFilesDir("apk")`（应用私有外部
 *     目录，系统天然授予访问权，不需要 `WRITE_EXTERNAL_STORAGE`）。老壳的
 *     `DownloadManager` 之所以静默失败，正是因为它既没设 `setDestination*`、
 *     manifest 也没声明存储权限，`enqueue` 抛异常又被空 catch 吞掉 —— 本类不重犯。
 *  2. **下载完必须算 sha256 比对**：不一致就删文件并告诉用户，绝不让一个半包 /
 *     被替换的包流进安装器。
 *  3. **支持续传**：重试时优先发 `Range: bytes=N-`；服务端不认（返回 200 而不是
 *     206）就老实退回整包重下，而不是把整包 append 到旧分片后面。
 *
 * 进度回调在**调用线程**上触发（下载跑在 IO 线程）。派发到主线程由
 * [UpdateManager] 用 `runOnUiThread` 完成 —— 放在本类里会让它依赖 Looper，
 * 于是最需要被验证的部分（校验 / 续传 / 取消）就只能靠真机手工验。
 */
class ApkDownloader(
    private val destDir: File,
    /**
     * 仅单测注入（生产恒为 null）：用它替换下面的默认客户端。
     *
     * 为什么留这个缝：校验 / 续传 / 取消这三段逻辑最需要被真跑一遍，而它们全贴着
     * 网络。没有这个缝就只能靠「本地 https 自签服务器 + 真机手工点」，于是
     * 「服务端忽略 Range」这类坏情况永远不会被验证到。用法与本仓库 server 侧
     * app.go 的 manifestSource（同样注明「仅单测使用」）一致。
     */
    clientOverride: OkHttpClient? = null,
) {

    private val cancelRequested = AtomicBoolean(false)

    @Volatile
    private var currentCall: okhttp3.Call? = null

    companion object {
        private const val TAG = "DangerousUpdate"

        /** 分片后缀。只有校验通过的包才会被改名成正式文件名。 */
        private const val PART_SUFFIX = ".part"

        /** 保留最近 7 天的历史包，其余清掉。 */
        private const val KEEP_MS = 7L * 24 * 60 * 60 * 1000

        /**
         * 文件名里允许出现的字符。
         *
         * 🔴 版本名来自**远端文件**，不是常量。不做消毒的话，清单里写
         * `version_name: "../../files/x"` 就能让 `File(destDir, "dangerous-$name.apk")`
         * 跳出目标目录（路径穿越写文件）。这里只放行字母数字与 `.` `_` `-`。
         */
        private val SAFE_NAME = Regex("[^A-Za-z0-9._-]")

        private const val HEX = "0123456789abcdef"

        /** 按 Context 取默认落点。取不到外部目录（极少数机型）时退回内部存储。 */
        fun forContext(context: Context): ApkDownloader {
            val dir = context.getExternalFilesDir("apk") ?: File(context.filesDir, "apk")
            if (!dir.exists() && !dir.mkdirs()) {
                Log.w(TAG, "APK 目录创建失败，仍按该路径尝试：${dir.absolutePath}")
            }
            return ApkDownloader(dir)
        }

        /** 计算文件 sha256（小写 hex）。流式读，不把整个 APK 读进内存。 */
        fun sha256Of(file: File): String {
            val digest = MessageDigest.getInstance("SHA-256")
            file.inputStream().use { input ->
                val buf = ByteArray(64 * 1024)
                while (true) {
                    val n = input.read(buf)
                    if (n <= 0) break
                    digest.update(buf, 0, n)
                }
            }
            val out = StringBuilder(64)
            for (b in digest.digest()) {
                val v = b.toInt() and 0xFF
                out.append(HEX[v ushr 4])
                out.append(HEX[v and 0x0F])
            }
            return out.toString()
        }
    }

    /** 下载用客户端：连接超时短、读超时长、**不设整体超时**（大包慢慢下不该被杀）。 */
    private val client: OkHttpClient = clientOverride ?: OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .writeTimeout(30, TimeUnit.SECONDS)
        .retryOnConnectionFailure(true)
        .build()

    /** 最终文件路径：`dangerous-<versionName>.apk`。 */
    fun destFile(versionName: String): File =
        File(destDir, "dangerous-${sanitize(versionName)}.apk")

    /** 分片路径：同名加 `.part`。续传读它，校验通过才改成正式名。 */
    fun partFile(versionName: String): File =
        File(destDir, "dangerous-${sanitize(versionName)}.apk$PART_SUFFIX")

    private fun sanitize(versionName: String): String {
        val safe = versionName.trim().replace(SAFE_NAME, "_")
        return if (safe.isEmpty()) "unknown" else safe
    }

    /** 取消当前下载。已写入的分片保留，重试可续。 */
    fun cancel() {
        cancelRequested.set(true)
        currentCall?.cancel()
    }

    /**
     * 下载并校验。
     *
     * @param url 必须是 https（清单里已保证，这里再挡一次 —— 它直接进网络栈）。
     * @param expectedSha256 64 位小写 hex。
     * @param expectedSize 清单里的大小，用作进度分母；<=0 时以响应 Content-Length 为准。
     * @param onProgress `(已写字节, 总字节)`，在调用线程触发。
     */
    suspend fun download(
        url: String,
        versionName: String,
        expectedSha256: String,
        expectedSize: Long,
        onProgress: (bytesRead: Long, total: Long) -> Unit,
    ): DownloadOutcome = withContext(Dispatchers.IO) {
        cancelRequested.set(false)
        if (!url.startsWith("https://")) {
            // 不装明文的可执行文件：链路上任何人换掉包，我们就会装一个别人的 App。
            return@withContext DownloadOutcome.Failed("下载地址不是 https，拒绝下载")
        }
        if (!destDir.exists() && !destDir.mkdirs()) {
            return@withContext DownloadOutcome.Failed("无法创建下载目录：${destDir.absolutePath}")
        }
        sweepOldFiles()

        val part = partFile(versionName)
        val dest = destFile(versionName)

        try {
            var offset = if (part.exists()) part.length() else 0L
            if (offset > 0L && expectedSize > 0L && offset > expectedSize) {
                // 分片比清单还大：只可能是上一次清单与这次的包不是同一个。
                Log.i(TAG, "分片比清单大（$offset > $expectedSize），丢弃重下")
                part.delete()
                offset = 0L
            }
            // 上次可能只差最后一步改名（下满了但被中途打断）：不必再请求一次。
            val alreadyComplete = offset > 0L && expectedSize > 0L && offset == expectedSize
            if (alreadyComplete) {
                Log.i(TAG, "分片已完整（$offset 字节），跳过下载直接校验")
            } else {
                val failure = transfer(url, part, offset, expectedSize, onProgress)
                if (failure != null) {
                    // 失败 / 取消：分片按原样保留，下次 Range 续传。
                    return@withContext failure
                }
            }

            // ── 校验 ───────────────────────────────────────────────────
            if (!part.exists()) {
                return@withContext DownloadOutcome.Failed("下载失败：没有生成安装包文件")
            }
            val actual = sha256Of(part)
            if (actual != expectedSha256) {
                // 摘要不符的分片**必须删掉**：留着它，下一次重试的 Range 起点就是
                // 一个坏偏移，永远好不了。
                part.delete()
                Log.w(TAG, "sha256 不符（期望值长度 ${expectedSha256.length}），已删除分片")
                return@withContext DownloadOutcome.CheckFailed("安装包校验失败，已删除，请重新下载")
            }

            if (dest.exists() && !dest.delete()) {
                Log.w(TAG, "旧安装包删不掉，仍尝试覆盖：${dest.absolutePath}")
            }
            if (!part.renameTo(dest)) {
                // rename 在跨文件系统 / 目标被占用时会失败。退化成复制，复制完
                // 仍要复核一次摘要 —— 复制也可能半途而废。
                Log.w(TAG, "改名失败，改用复制：${part.name} → ${dest.name}")
                return@withContext copyInto(part, dest, expectedSha256)
            }
            DownloadOutcome.Success(dest)
        } catch (e: Exception) {
            if (cancelRequested.get()) {
                DownloadOutcome.Cancelled
            } else {
                // 🔴 绝不静默：把异常类型带出去，UI 才有话可说。
                Log.w(TAG, "下载异常：${e.javaClass.simpleName}: ${e.message}")
                DownloadOutcome.Failed("下载失败：${e.javaClass.simpleName}")
            }
        } finally {
            currentCall = null
        }
    }

    /**
     * 把字节搬进 [part]。成功返回 null（由调用方继续校验），失败/取消返回对应结局。
     *
     * 单独抽成一个**普通函数**（不是 suspend lambda）是为了 `return` 语义干净：
     * 里面 `use` 嵌套了四层，靠 `return@use` 会退到**最内层**那个 lambda，
     * 值被丢掉、错误被吞、流程继续往下走到校验 —— 那正是本仓库反复修的
     * 「报错变成静默」。普通函数里的 `return` 一律返回本函数，没有歧义。
     */
    private fun transfer(
        url: String,
        part: File,
        offset: Long,
        expectedSize: Long,
        onProgress: (bytesRead: Long, total: Long) -> Unit,
    ): DownloadOutcome? {
        val requestBuilder = Request.Builder().url(url)
        if (offset > 0L) requestBuilder.header("Range", "bytes=$offset-")
        val call = client.newCall(requestBuilder.build())
        currentCall = call

        call.execute().use { response ->
            var append = false
            var startAt = 0L

            when {
                offset > 0L && response.code == 206 -> {
                    // 服务端认了 Range，接着旧分片往后写。
                    append = true
                    startAt = offset
                }
                offset > 0L -> {
                    // 200（服务端忽略 Range）或 416（区间不成立）都走这里。
                    // 🔴 关键：这时**不能** append —— 把整包接在旧分片后面，
                    // 得到的文件长度是两倍、sha256 一定不对，用户看到的是
                    // 「校验失败」，而真因在这里。
                    Log.i(TAG, "服务端未按 Range 返回（HTTP ${response.code}），整包重下")
                    part.delete()
                    append = false
                    startAt = 0L
                    if (!response.isSuccessful) {
                        return DownloadOutcome.Failed("下载失败：HTTP ${response.code}")
                    }
                }
                !response.isSuccessful -> {
                    return DownloadOutcome.Failed("下载失败：HTTP ${response.code}")
                }
            }

            val body = response.body ?: return DownloadOutcome.Failed("下载失败：响应没有正文")

            // 总长度：清单优先（它是权威），否则用 Content-Length + 起点。
            val total = when {
                expectedSize > 0L -> expectedSize
                body.contentLength() > 0L -> startAt + body.contentLength()
                else -> 0L
            }

            FileOutputStream(part, append).use { out ->
                body.byteStream().use { input ->
                    val buf = ByteArray(64 * 1024)
                    var written = startAt
                    while (true) {
                        if (cancelRequested.get()) return DownloadOutcome.Cancelled
                        val n = input.read(buf)
                        if (n <= 0) break
                        out.write(buf, 0, n)
                        written += n
                        onProgress(written, total)
                    }
                    out.flush()
                }
            }
        }
        if (cancelRequested.get()) return DownloadOutcome.Cancelled
        return null
    }

    /** rename 失败时的退路：流式复制 + 复核摘要。 */
    private fun copyInto(part: File, dest: File, expectedSha256: String): DownloadOutcome {
        return try {
            part.inputStream().use { input ->
                FileOutputStream(dest).use { out -> input.copyTo(out, 64 * 1024) }
            }
            if (sha256Of(dest) != expectedSha256) {
                dest.delete()
                return DownloadOutcome.CheckFailed("安装包校验失败，已删除，请重新下载")
            }
            part.delete()
            DownloadOutcome.Success(dest)
        } catch (e: Exception) {
            Log.w(TAG, "复制安装包失败：${e.javaClass.simpleName}: ${e.message}")
            dest.delete()
            DownloadOutcome.Failed("保存安装包失败：${e.javaClass.simpleName}")
        }
    }

    /** 清掉过期的历史包，避免目录无限增长。失败只记日志，不影响本次下载。 */
    private fun sweepOldFiles() {
        try {
            val cutoff = System.currentTimeMillis() - KEEP_MS
            destDir.listFiles()?.forEach { f ->
                if (f.isFile && f.lastModified() < cutoff) {
                    if (!f.delete()) Log.i(TAG, "旧安装包删不掉：${f.name}")
                }
            }
        } catch (e: Exception) {
            Log.w(TAG, "清理旧安装包失败（不影响下载）：${e.javaClass.simpleName}")
        }
    }
}
