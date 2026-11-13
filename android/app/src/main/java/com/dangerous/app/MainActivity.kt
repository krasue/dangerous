package com.dangerous.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.DownloadManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.net.Uri
import android.net.http.SslError
import android.os.Build
import android.os.Bundle
import android.provider.MediaStore
import android.util.Base64
import android.util.Log
import android.view.View
import android.webkit.MimeTypeMap
import android.webkit.SslErrorHandler
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import com.dangerous.app.data.TokenStore
import com.dangerous.app.net.ApiClient
import java.io.File
import java.io.FileOutputStream

/**
 * 方案 A 的容器：把线上 Web 端原样加载进 WebView 同源运行。
 *
 * 关键约定：
 *  - 网页全是 /api/v1 相对路径、WS 由 location.host 派生，加载到哪个 origin
 *    就请求哪个 origin，所以「填域名或 IP」天然成立，服务端零改动。
 *  - DangerousNative 只注入到用户自己配置的 origin；外链一律交系统浏览器。
 *  - 前端新增的桥是渐进增强：旧 dist 下靠三段注入脚本兜底（token / 返回键 / CSV）。
 */
class MainActivity : AppCompatActivity() {

    companion object {
        const val EXTRA_PUSH_CONV = "push_conv"
        private const val TAG = "DangerousMain"
    }

    private lateinit var webView: WebView
    private lateinit var progress: ProgressBar
    private lateinit var errorView: View
    private lateinit var errorText: TextView

    /**
     * v0.46.0：应用内更新的状态机与桥出口。
     *
     * 由本 Activity 持有（而不是全局单例）：状态里含「等用户回来续装」这类
     * 与当前界面强相关的字段，进程内多实例共享会让两个界面互相覆盖。
     * 需要跨进程存活的部分（待装 APK 路径）落在 [Prefs]。
     */
    lateinit var updates: UpdateManager
        private set

    /** 启动时的静默检查只做一次（SPA 内部导航会反复触发 onPageFinished）。 */
    private var startupUpdateChecked = false

    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private var cameraUri: Uri? = null

    /**
     * 本次选图预分配的相机输出文件。
     *
     * 🔴 v0.20.4 为什么要单独存它：旧实现只记 `cameraUri`，结果回调里
     * `cameraUri != null -> arrayOf(cameraUri!!)` 是**无条件**兜底。而
     * `createCameraIntent()` 对每一次图片选择都会预先发一个 URI（为了在
     * 选择器里多给一个「相机」入口），那个文件**可能从未被写入**——用户
     * 其实是从相册选的，只是该 ROM 返回的结果结构 `parseResult` 解析不出来。
     * 于是网页拿到一个 0 字节的 `photo_<毫秒>.jpg`，前端只能报
     * 「选中的「photo_...jpg」是空的（0 字节）」，把原生层的锅算到了网页头上。
     * 现在必须用 length() > 0 证明「真的拍了照」才认。
     */
    private var cameraFile: File? = null

    /** 本次选图网页允许的 MIME（重试单选时要用）。 */
    private var pendingAccept: Array<String> = arrayOf("image/*")

    /** 网页这次要的是不是多选（朋友圈九图）。 */
    private var pendingMultiple = false

    /** 单选重试只能用一次，避免「选不到 → 重开 → 又选不到」无限循环。 */
    private var singleRetryUsed = false

    private var lastBackAt = 0L

    private val fileLauncher =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
            val camFile = cameraFile
            val data = result.data
            cameraUri = null
            cameraFile = null

            if (result.resultCode != RESULT_OK) {
                // 用户取消 / 返回键：必须回调 null，否则下一次点上传毫无反应。
                finishFilePick(null)
                return@registerForActivityResult
            }

            // 复制 + 校验要读全量字节，九张图可能几十 MB，不能压在主线程上（ANR）。
            Thread {
                val uris = resolvePickedUris(data, camFile)
                runOnUiThread {
                    when {
                        uris != null -> finishFilePick(uris)
                        !singleRetryUsed -> {
                            // 🔴 v0.20.4 的关键兜底：这一轮一张都读不出来，
                            // 就退回**单选相册**——那是聊天图片走的路径，已验证在
                            // 这台机器上可用。宁可让用户一张一张加，也不能让他
                            // 对着「传不了照片」束手无策。
                            singleRetryUsed = true
                            Toast.makeText(
                                this,
                                if (pendingMultiple) "没读到图片内容，换单选再试一次"
                                else "没读到图片内容，请重新选择",
                                Toast.LENGTH_LONG,
                            ).show()
                            if (!launchSinglePicker()) {
                                Toast.makeText(this, "没有可用的图片选择器", Toast.LENGTH_LONG).show()
                                finishFilePick(null)
                            }
                        }
                        else -> {
                            Toast.makeText(this, "没读到图片内容，请重新选择", Toast.LENGTH_LONG).show()
                            finishFilePick(null)
                        }
                    }
                }
            }.start()
        }

    /** 把结果交回 WebView。只能调用一次。 */
    private fun finishFilePick(uris: Array<Uri>?) {
        val cb = filePathCallback
        filePathCallback = null
        singleRetryUsed = false
        cb?.onReceiveValue(uris)
    }

    /**
     * 单选相册兜底（与聊天图片完全相同的请求形态：ACTION_GET_CONTENT + type=image）。
     *
     * 刻意**不带**相机入口：相机那条路依赖「外部应用真的把字节写进我们的
     * FileProvider」，写不成就只剩空文件；兜底的意义是给一条确定能读到东西的路。
     */
    private fun launchSinglePicker(): Boolean {
        val types = pendingAccept.filter { it.contains("/") }
            .ifEmpty { listOf("*/*") }
        val base = Intent(Intent.ACTION_GET_CONTENT).apply {
            type = if (types.size == 1) types[0] else "*/*"
            if (types.size > 1) putExtra(Intent.EXTRA_MIME_TYPES, types.toTypedArray())
            addCategory(Intent.CATEGORY_OPENABLE)
        }
        val chooser = Intent(Intent.ACTION_CHOOSER).apply {
            putExtra(Intent.EXTRA_INTENT, base)
            putExtra(Intent.EXTRA_TITLE, "选择图片")
        }
        return try {
            fileLauncher.launch(chooser)
            true
        } catch (e: Exception) {
            false
        }
    }

    /**
     * 把选择器结果整理成可以交给 WebView 的 URI 列表；一张都读不出来返回 null。
     *
     * 三条硬规则，每条都对应一次真实故障：
     *   1. **不再无条件兜底相机文件**（v0.20.4 的核心修复）；
     *   2. 相册来的 content:// 一律复制成本地副本，复制过程就是「强制读出字节」；
     *   3. 读到的字节数为 0 一律丢弃 —— 宁可报「没读到」也不把空文件骗给网页。
     */
    private fun resolvePickedUris(data: Intent?, camFile: File?): Array<Uri>? {
        val out = ArrayList<Uri>()
        for (raw in extractResultUris(data)) {
            // 相机输出的 URI 本来就是我们自己的 FileProvider，无需复制，
            // 但同样要校验文件真有内容。
            if (raw.authority == "$packageName.fileprovider") {
                if (camFile != null && camFile.exists() && camFile.length() > 0L) {
                    if (!out.contains(raw)) out.add(raw)
                }
                continue
            }
            importPickedUri(raw)?.let { if (!out.contains(it)) out.add(it) }
        }
        // 部分相机把结果写在 EXTRA_OUTPUT 里、data 为空：只有照片真落盘才认。
        if (out.isEmpty() && camFile != null && camFile.exists() && camFile.length() > 0L) {
            try {
                out.add(FileProvider.getUriForFile(this, "$packageName.fileprovider", camFile))
            } catch (ignored: Exception) {
            }
        }
        return if (out.isEmpty()) null else out.toTypedArray()
    }

    /**
     * 从选择器结果里尽可能把 URI 挖出来。
     *
     * `WebChromeClient.FileChooserParams.parseResult` 只认 `data.clipData` 与
     * `data.data` 两种形态；部分 ROM 的「文件」类应用（尤其是多选、也就是
     * `EXTRA_ALLOW_MULTIPLE=true` 的场景）会把真正结果塞进 `EXTRA_INTENT`
     * 里，parseResult 拿不到就返回空 —— 旧实现于是退到相机兜底，把「从未
     * 写入的 photo_xxx.jpg」交给网页。这就是「聊天能传、朋友圈不能传」的
     * 由来：聊天图片是单选，朋友圈九图是多选。
     */
    private fun extractResultUris(data: Intent?): List<Uri> {
        if (data == null) return emptyList()
        val out = ArrayList<Uri>()
        fun take(intent: Intent) {
            intent.clipData?.let { cd ->
                for (i in 0 until cd.itemCount) cd.getItemAt(i)?.uri?.let { out.add(it) }
            }
            if (out.isEmpty()) intent.data?.let { out.add(it) }
        }
        take(data)
        if (out.isEmpty()) {
            @Suppress("DEPRECATION")
            val inner = data.getParcelableExtra<Intent>(Intent.EXTRA_INTENT)
            if (inner != null) take(inner)
        }
        return out.filter { it.scheme != null }
    }

    /**
     * 把选到的 `content://` 复制进自己的缓存，再交给 WebView。
     *
     * 为什么不直接把原 URI 交出去：
     *   1. 外部 URI 的读授权只在本次回调期间可靠，WebView 稍后真正读取时可能已失效；
     *   2. 相册/网盘里的「懒加载」素材直接读可能拿到 0 字节，复制会强制它把字节
     *      吐出来 —— 真读不到就是真空，不再把一个 size=0 的 File 骗给网页；
     *   3. 复制后大小是确定的，网页侧 `File.size` 才是真的，不再需要猜。
     *
     * 读不到内容（异常 / 0 字节）→ 返回 null，上层按「这张没选上」处理。
     */
    private fun importPickedUri(src: Uri): Uri? {
        when (src.scheme) {
            "file" -> {
                val f = File(src.path ?: return null)
                if (!f.exists() || f.length() <= 0L) return null
                try {
                    return FileProvider.getUriForFile(this, "$packageName.fileprovider", f)
                } catch (e: Exception) {
                    return null
                }
            }
            "content" -> Unit
            else -> return null
        }
        val dir = File(cacheDir, "picked")
        if (!dir.exists()) dir.mkdirs()
        sweepDir(dir)
        val dest = File(dir, "pick_${System.currentTimeMillis()}_${(0..999).random()}.${extForUri(src)}")
        val copied = try {
            contentResolver.openInputStream(src)?.use { input ->
                FileOutputStream(dest).use { output -> input.copyTo(output) }
            }
            dest.length()
        } catch (e: Exception) {
            -1L
        }
        if (copied <= 0L) {
            dest.delete()
            return null
        }
        return try {
            FileProvider.getUriForFile(this, "$packageName.fileprovider", dest)
        } catch (e: Exception) {
            null
        }
    }

    /** 推断扩展名：优先用 ContentResolver 给的 MIME，其次用原文件名，最后回落 jpg。 */
    private fun extForUri(uri: Uri): String {
        val mime = try {
            contentResolver.getType(uri)
        } catch (e: Exception) {
            null
        }
        val byMime = mime?.let { MimeTypeMap.getSingleton().getExtensionFromMimeType(it) }
        if (!byMime.isNullOrBlank()) return byMime.lowercase()
        val name = uri.lastPathSegment.orEmpty()
        val dot = name.lastIndexOf('.')
        if (dot in 1 until name.length - 1) {
            val cand = name.substring(dot + 1).lowercase()
            if (cand.length <= 5 && cand.all { it.isLetterOrDigit() }) return cand
        }
        return "jpg"
    }

    /** 清掉两小时前的临时产物，避免 cache 无限增长（不影响正在上传的文件）。 */
    private fun sweepDir(dir: File) {
        val cutoff = System.currentTimeMillis() - 2L * 60 * 60 * 1000
        try {
            dir.listFiles()?.forEach { f ->
                if (f.isFile && f.lastModified() < cutoff) f.delete()
            }
        } catch (ignored: Exception) {
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        setupStatusBarInsets()
        ApiClient.configure(this)

        if (!Prefs.hasServer(this)) {
            startActivity(Intent(this, SetupActivity::class.java))
            finish()
            return
        }

        webView = findViewById(R.id.webview)
        progress = findViewById(R.id.progress)
        errorView = findViewById(R.id.error_view)
        errorText = findViewById(R.id.error_text)

        findViewById<Button>(R.id.btn_retry).setOnClickListener {
            errorView.visibility = View.GONE
            webView.reload()
        }
        findViewById<Button>(R.id.btn_settings).setOnClickListener {
            startActivity(Intent(this, SetupActivity::class.java))
        }

        // v0.46.0：更新状态机必须在 setupWebView 之前就位 —— NativeBridge 是
        // 在 setupWebView 里注入的，网页一拿到 DangerousNative 就可能调
        // getClientInfo()，那时 updates 不能还是未初始化状态。
        updates = UpdateManager(this)

        setupWebView()
        loadPage(intent)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        if (::webView.isInitialized) loadPage(intent)
    }

    override fun onResume() {
        super.onResume()
        if (!::webView.isInitialized) return
        val base = Prefs.baseUrl(this)
        val current = webView.url
        if (current == null || !current.startsWith(base)) {
            errorView.visibility = View.GONE
            webView.loadUrl(base)
        }
        // 页面从后台回来 / WebView 被系统重建时再对一次 token，
        // 覆盖 SPA 内部换账号登录、登出等没有页面重载的场景。
        // allowClear=false：onResume 可能早于页面加载完成，此时 localStorage
        // 读出来是空的，绝不能据此清掉已保存的 token 并停掉推送服务。
        syncTokenFromStorage(allowClear = false)
        if (Prefs.needRestart(this) || Prefs.pushEnabled(this)) maybeStartPush()
        // v0.46.0：从「安装未知应用」设置页 / 系统安装器回来时续上待装任务。
        if (::updates.isInitialized) updates.onResume()
    }

    override fun onDestroy() {
        // 取消在途下载与非主线程引用，避免一个指向已销毁 Activity 的协程继续跑。
        if (::updates.isInitialized) updates.detach()
        super.onDestroy()
    }

    /**
     * 把更新事件推给网页（`window.__dangerousUpdate`）。
     *
     * 🔴 `json` 必须由 [UpdateManager] 用 kotlinx.serialization 构造，
     *    本方法只负责把已序列化好的串塞进脚本 —— 这里**不做任何字符串拼接**。
     *    版本说明里一个引号就能让手拼的 JSON 变成语法错误，而
     *    `evaluateJavascript` 对语法错误是静默的（回调里才看得到 null），
     *    表现就是「点了检查更新什么都没发生」。
     */
    fun emitUpdateEvent(json: String) {
        if (!::webView.isInitialized) return
        webView.evaluateJavascript(
            "window.__dangerousUpdate && window.__dangerousUpdate($json)",
            null,
        )
    }

    private fun loadPage(source: Intent?) {
        var url = Prefs.baseUrl(this)
        val conv = source?.getStringExtra(EXTRA_PUSH_CONV)
        if (!conv.isNullOrBlank()) {
            // 复用网页 v0.14.0 已有的冷启动深链，前端零改动。
            url = "$url/?push_conv=${Uri.encode(conv)}"
        }
        webView.loadUrl(url)
    }

    /**
     * v0.17.0：Android 15（targetSdk 35）强制 edge-to-edge，WebView 会画进状态栏，
     * 网页顶栏和信号/电池挤在同一行。这里在原生层按 systemBars 的 top inset
     * 给根布局加 padding，让网页视口整体下移；padding 区域由根布局背景填充，
     * 视觉上就是微信那种「状态栏与顶栏同一块底色」。
     * 网页侧 --safe-top 在安卓被注入脚本强制为 0，避免两套偏移叠加。
     */
    private fun setupStatusBarInsets() {
        WindowCompat.setDecorFitsSystemWindows(window, false)
        val root = findViewById<View>(R.id.root)
        ViewCompat.setOnApplyWindowInsetsListener(root) { v, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars())
            if (v.paddingTop != bars.top) {
                v.setPadding(v.paddingLeft, bars.top, v.paddingRight, v.paddingBottom)
            }
            insets
        }
        applyThemeToSystemBars(systemPrefersDark())
    }

    /** 网页还没加载时的初始主题；页面加载后由 DangerousNative.setTheme 覆盖。 */
    private fun systemPrefersDark(): Boolean {
        val mask = android.content.res.Configuration.UI_MODE_NIGHT_MASK
        return (resources.configuration.uiMode and mask) ==
            android.content.res.Configuration.UI_MODE_NIGHT_YES
    }

    /** 状态栏底色与网页顶栏同色，图标明暗随深浅翻转。 */
    fun applyThemeToSystemBars(dark: Boolean) {
        val root = findViewById<View>(R.id.root)
        root.setBackgroundColor(if (dark) Color.parseColor("#191919") else Color.parseColor("#EDEDED"))
        WindowInsetsControllerCompat(window, window.decorView).isAppearanceLightStatusBars = !dark
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun setupWebView() {
        val s = webView.settings
        s.javaScriptEnabled = true
        s.domStorageEnabled = true
        s.allowFileAccess = true
        s.allowContentAccess = true
        s.mediaPlaybackRequiresUserGesture = true
        s.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
        s.cacheMode = WebSettings.LOAD_DEFAULT
        s.setSupportMultipleWindows(false)
        s.userAgentString = "${s.userAgentString} DangerousAndroid/${BuildConfig.VERSION_NAME}"

        // 网页自己实现了下拉回弹与长按菜单，别让 WebView 的边缘发光与系统选择菜单来抢。
        webView.overScrollMode = View.OVER_SCROLL_NEVER
        webView.addJavascriptInterface(NativeBridge(this), "DangerousNative")

        webView.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val u = request.url
                val base = Uri.parse(Prefs.baseUrl(this@MainActivity))
                if (u.scheme == base.scheme && u.host == base.host && u.port == base.port) return false
                try {
                    startActivity(Intent(Intent.ACTION_VIEW, u))
                } catch (ignored: Exception) {
                }
                return true
            }

            override fun onPageFinished(view: WebView, url: String) {
                progress.visibility = View.GONE
                errorView.visibility = View.GONE
                injectFallbacks()
                syncTokenFromStorage()
                maybeStartPush()
                // v0.46.0：网页就绪后**静默**查一次更新。
                // 为什么放在 onPageFinished 而不是 onCreate：网页要先能接收
                // window.__dangerousUpdate 回调，太早推过去会掉在空处。
                // 为什么只做一次：SPA 内部导航会反复触发 onPageFinished。
                // 为什么必须静默：断网打开 App 不许出现任何错误提示（PRD P0-3）。
                if (!startupUpdateChecked) {
                    startupUpdateChecked = true
                    if (::updates.isInitialized) updates.checkUpdate(silent = true)
                }
            }

            override fun onReceivedError(
                view: WebView,
                request: WebResourceRequest,
                error: WebResourceError,
            ) {
                if (request.isForMainFrame) showError("页面加载失败：${error.description}")
            }

            override fun onReceivedSslError(
                view: WebView,
                handler: SslErrorHandler,
                error: SslError,
            ) {
                // 不强行 proceed：自签证书应由 network_security_config 信任用户 CA，
                // 直接放过等于接受中间人。
                handler.cancel()
                showError("证书不受信任。请把服务器根证书装进系统「用户凭据」，或改用可信 HTTPS / http://IP:端口。")
            }
        }

        webView.webChromeClient = object : WebChromeClient() {
            override fun onProgressChanged(view: WebView, newProgress: Int) {
                progress.progress = newProgress
                progress.visibility = if (newProgress >= 100) View.GONE else View.VISIBLE
            }

            override fun onShowFileChooser(
                view: WebView,
                callback: ValueCallback<Array<Uri>>,
                params: FileChooserParams,
            ): Boolean {
                // WebView 默认会取消所有文件请求；不实现这个方法，
                // 头像 / 聊天图 / 群头像 / 朋友圈九图 / 敏感词 CSV 共 6 处全是死的。
                filePathCallback?.onReceiveValue(null)
                filePathCallback = callback
                cameraUri = null
                cameraFile = null

                // 记下网页这次的诉求：接受哪些 MIME、要不要多选。
                // 单选兜底（launchSinglePicker）要用它重建一个等价的请求。
                val wanted = params.acceptTypes?.filter { it.isNotBlank() } ?: emptyList()
                pendingAccept = if (wanted.isEmpty()) arrayOf("*/*") else wanted.toTypedArray()
                pendingMultiple = params.mode == WebChromeClient.FileChooserParams.MODE_OPEN_MULTIPLE
                singleRetryUsed = false

                val baseIntent = try {
                    params.createIntent()
                } catch (e: Exception) {
                    callback.onReceiveValue(null)
                    filePathCallback = null
                    return false
                }

                val chooser = Intent(Intent.ACTION_CHOOSER)
                chooser.putExtra(Intent.EXTRA_INTENT, baseIntent)
                val accepts = params.acceptTypes?.joinToString(",").orEmpty()
                if (params.isCaptureEnabled || accepts.contains("image")) {
                    createCameraIntent()?.let {
                        chooser.putExtra(Intent.EXTRA_INITIAL_INTENTS, arrayOf(it))
                    }
                }
                chooser.putExtra(Intent.EXTRA_TITLE, "选择文件")

                return try {
                    fileLauncher.launch(chooser)
                    true
                } catch (e: Exception) {
                    callback.onReceiveValue(null)
                    filePathCallback = null
                    false
                }
            }
        }

        webView.setDownloadListener { url, _, _, _, _ ->
            // blob: + a.download 在 WebView 不触发下载，已在 injectFallbacks 里 hook；
            // 这里只处理普通的 http(s) 下载。
            if (url.startsWith("blob:")) return@setDownloadListener
            // 🔴 这是一条**遗留**路径：应用内更新走 DangerousNative.startUpdate()
            //    （自有目录 + sha256 校验 + FileProvider），不经过这里。
            //    留它是为了网页里其他普通文件下载（导出 / 附件）还能用。
            //
            // 🔴 这里原来是 `catch (ignored: Exception) {}`。Android 7–9 上
            //    DownloadManager 需要 WRITE_EXTERNAL_STORAGE 才能落盘，而本 app
            //    **刻意不声明**这个权限（更新不用它），于是 enqueue 抛异常被吞掉，
            //    用户看到的是「点了下载没反应」—— 老壳那个 bug 的原文。
            //    现在至少让它说出来。
            try {
                val req = DownloadManager.Request(Uri.parse(url))
                req.setNotificationVisibility(
                    DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED
                )
                val dm = getSystemService(Context.DOWNLOAD_SERVICE) as DownloadManager
                dm.enqueue(req)
            } catch (e: Exception) {
                Log.w(TAG, "系统下载失败：${e.javaClass.simpleName}: ${e.message}")
                Toast.makeText(
                    this,
                    "系统下载失败（${e.javaClass.simpleName}），请用浏览器打开该链接",
                    Toast.LENGTH_LONG,
                ).show()
            }
        }
    }

    /**
     * 旧 dist 兜底（Pi 上尚未重新构建前端时也能工作）：
     *  1. 注入 CSS 抑制系统长按选择，保住网页自己的长按菜单；
     *  2. hook URL.createObjectURL，把 CSV Blob 转 base64 交给原生保存；
     *  3. hook Storage.setItem/removeItem，把 token 变更实时推给原生层。
     * 物理返回键的兜底（点 .sub-back）在 onBackPressed 里做。
     *
     * 🔴 第 3 条为什么必须有：登录是 React Router 的 navigate()，不会重载页面，
     *    也就不触发 onPageFinished。v0.16.0 只在 onPageFinished 里读一次
     *    localStorage，结果「首次登录当次」原生层拿不到 token —— 要等用户下次
     *    冷启动 App 才同步，推送在那之前完全不工作。新 dist 有 native.ts 会主动
     *    调 bridge，旧 dist 没有，只能靠这个钩子补上。
     */
    private fun injectFallbacks() {
        val js = """
            (function(){
              try {
                var st=document.createElement('style');
                st.textContent='*{-webkit-touch-callout:none;-webkit-user-select:none;user-select:none}input,textarea{-webkit-user-select:text;user-select:text}:root{--safe-top:0px!important}';
                document.head.appendChild(st);
              } catch(e){}
              try {
                if (!window.URL.__dangerousHooked) {
                  var orig=URL.createObjectURL;
                  URL.createObjectURL=function(blob){
                    var u=orig.call(URL,blob);
                    try {
                      if (blob && blob.type && blob.type.indexOf('csv')>=0 &&
                          window.DangerousNative && window.DangerousNative.saveFile) {
                        var r=new FileReader();
                        r.onload=function(){
                          var v=r.result;
                          if (typeof v==='string') {
                            var i=v.indexOf(',');
                            if (i>=0) window.DangerousNative.saveFile(v.slice(i+1),'sensitive-words.csv');
                          }
                        };
                        r.readAsDataURL(blob);
                      }
                    } catch(e){}
                    return u;
                  };
                  window.URL.__dangerousHooked=true;
                }
              } catch(e){}
              try {
                if (!window.__dangerousTokenHooked) {
                  window.__dangerousTokenHooked=true;
                  var n=window.DangerousNative;
                  var KEY='dangerous.token';
                  if (n) {
                    var origSet=Storage.prototype.setItem;
                    Storage.prototype.setItem=function(k,v){
                      try { if (k===KEY && v!=null && n.setToken) n.setToken(String(v)); } catch(e){}
                      return origSet.apply(this, arguments);
                    };
                    var origRemove=Storage.prototype.removeItem;
                    Storage.prototype.removeItem=function(k){
                      try { if (k===KEY && n.clearToken) n.clearToken(); } catch(e){}
                      return origRemove.apply(this, arguments);
                    };
                    var origClear=Storage.prototype.clear;
                    Storage.prototype.clear=function(){
                      try { if (n.clearToken) n.clearToken(); } catch(e){}
                      return origClear.apply(this, arguments);
                    };
                  }
                }
              } catch(e){}
              try {
                var t=document.documentElement.getAttribute('data-theme');
                if (t && window.DangerousNative && window.DangerousNative.setTheme) {
                  window.DangerousNative.setTheme(t);
                }
              } catch(e){}
            })();
        """.trimIndent()
        webView.evaluateJavascript(js, null)
    }

    /** 旧 dist 没有 native.ts 时，直接从 localStorage 把 token 读出来。 */
    private fun syncTokenFromStorage(allowClear: Boolean = true) {
        val js = "(function(){try{return localStorage.getItem('dangerous.token')||''}catch(e){return ''}})()"
        webView.evaluateJavascript(js) { value ->
            val token = value?.trim()?.trim('"')?.takeIf { it.isNotBlank() }
            val current = TokenStore.currentToken()
            if (token != null) {
                if (token != current) TokenStore.saveToken(token)
                maybeStartPush()
            } else if (allowClear && !current.isNullOrBlank()) {
                TokenStore.clearToken()
                stopService(Intent(this, PushService::class.java))
            }
        }
    }

    /** JS Bridge 调过来：登录 / 登出后启停推送服务。 */
    fun onNativeTokenChanged() {
        if (Prefs.pushEnabled(this) && !TokenStore.currentToken().isNullOrBlank()) {
            maybeStartPush()
        } else {
            stopService(Intent(this, PushService::class.java))
        }
    }

    fun maybeStartPush() {
        if (!Prefs.pushEnabled(this)) return
        if (TokenStore.currentToken().isNullOrBlank()) return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) return
        try {
            // 只从前台 Activity 启动，避开 Android 12+ 的后台启动限制。
            val service = Intent(this, PushService::class.java)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                startForegroundService(service)
            } else {
                startService(service)
            }
        } catch (ignored: Exception) {
        }
    }

    private fun createCameraIntent(): Intent? {
        return try {
            val dir = File(cacheDir, "camera")
            if (!dir.exists()) dir.mkdirs()
            sweepDir(dir)
            val file = File(dir, "photo_${System.currentTimeMillis()}.jpg")
            // 预创建：部分相机应用要求 EXTRA_OUTPUT 指向的文件已存在才肯写。
            // 它写不成时**仍可能回 RESULT_OK**，所以结果回调里必须靠 length()>0
            // 判定，绝不能把空文件交给网页（v0.20.4 修的正是这个）。
            try {
                if (!file.exists()) file.createNewFile()
            } catch (ignored: Exception) {
            }
            val uri = FileProvider.getUriForFile(this, "$packageName.fileprovider", file)
            cameraUri = uri
            cameraFile = file
            val i = Intent(MediaStore.ACTION_IMAGE_CAPTURE)
            i.putExtra(MediaStore.EXTRA_OUTPUT, uri)
            i.addFlags(Intent.FLAG_GRANT_WRITE_URI_PERMISSION)
            val targets = packageManager.queryIntentActivities(i, PackageManager.MATCH_DEFAULT_ONLY)
            for (t in targets) {
                grantUriPermission(
                    t.activityInfo.packageName,
                    uri,
                    Intent.FLAG_GRANT_WRITE_URI_PERMISSION,
                )
            }
            i
        } catch (e: Exception) {
            cameraUri = null
            cameraFile = null
            null
        }
    }

    /** 原生保存导出文件（敏感词 CSV），落 cache 后用 FileProvider 分享出去。 */
    fun saveBase64File(base64: String, filename: String) {
        try {
            val bytes = Base64.decode(base64, Base64.DEFAULT)
            val dir = File(cacheDir, "exports")
            if (!dir.exists()) dir.mkdirs()
            val file = File(dir, filename)
            FileOutputStream(file).use { it.write(bytes) }
            val uri = FileProvider.getUriForFile(this, "$packageName.fileprovider", file)
            val send = Intent(Intent.ACTION_SEND).apply {
                type = "text/csv"
                putExtra(Intent.EXTRA_STREAM, uri)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
            startActivity(Intent.createChooser(send, "导出 $filename"))
        } catch (e: Exception) {
            Toast.makeText(this, "保存失败：${e.message}", Toast.LENGTH_LONG).show()
        }
    }

    @Deprecated("Use OnBackPressedDispatcher", level = DeprecationLevel.WARNING)
    override fun onBackPressed() {
        val js = "(function(){" +
            "try{if(window.__dangerousBack&&window.__dangerousBack())return true;" +
            "var b=document.querySelector('.sub-back');if(b){b.click();return true;}}" +
            "catch(e){}return false;})()"
        webView.evaluateJavascript(js) { value ->
            if (value?.trim() == "true") return@evaluateJavascript
            if (webView.canGoBack()) {
                webView.goBack()
            } else {
                val now = System.currentTimeMillis()
                if (now - lastBackAt < 2000) {
                    finish()
                } else {
                    lastBackAt = now
                    Toast.makeText(this, "再按一次退出", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun showError(message: String) {
        errorText.text = message
        errorView.visibility = View.VISIBLE
        progress.visibility = View.GONE
    }
}
