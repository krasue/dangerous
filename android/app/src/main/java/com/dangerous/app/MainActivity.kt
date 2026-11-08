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
import android.view.View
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

    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private var cameraUri: Uri? = null
    private var lastBackAt = 0L

    private val fileLauncher =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
            val cb = filePathCallback
            filePathCallback = null
            val uris: Array<Uri>? = if (result.resultCode == RESULT_OK) {
                val parsed = try {
                    WebChromeClient.FileChooserParams.parseResult(result.resultCode, result.data)
                } catch (e: Exception) {
                    null
                }
                when {
                    !parsed.isNullOrEmpty() -> parsed
                    cameraUri != null -> arrayOf(cameraUri!!)
                    else -> null
                }
            } else {
                null
            }
            // 取消 / 失败也必须回调，否则下一次点上传会毫无反应。
            cb?.onReceiveValue(uris)
            cameraUri = null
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
            try {
                val req = DownloadManager.Request(Uri.parse(url))
                req.setNotificationVisibility(
                    DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED
                )
                val dm = getSystemService(Context.DOWNLOAD_SERVICE) as DownloadManager
                dm.enqueue(req)
            } catch (ignored: Exception) {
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
            val file = File(dir, "photo_${System.currentTimeMillis()}.jpg")
            val uri = FileProvider.getUriForFile(this, "$packageName.fileprovider", file)
            cameraUri = uri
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
