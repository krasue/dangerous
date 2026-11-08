package com.dangerous.app

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.Switch
import android.widget.TextView
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.lifecycleScope
import com.dangerous.app.data.TokenStore
import com.dangerous.app.net.ApiClient
import kotlinx.coroutines.launch
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/**
 * 首启配置页，也是原生设置页（服务器地址 / 消息通知 / 后台保活）。
 *
 * 网页设置页里的「新消息通知（由 App 管理）」通过 DangerousNative.openSettings()
 * 打开这里。地址探测只打 /api/healthz，不写任何服务端数据。
 */
class SetupActivity : AppCompatActivity() {

    private lateinit var input: EditText
    private lateinit var status: TextView
    private lateinit var pushSwitch: Switch

    private val permissionLauncher =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            if (granted) {
                startPush()
            } else {
                pushSwitch.isChecked = false
                Prefs.setPushEnabled(this, false)
                status.text = "通知权限被拒绝，后台提醒不可用。可到系统设置里手动打开。"
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_setup)
        setupStatusBarInsets()
        ApiClient.configure(this)

        input = findViewById(R.id.server_input)
        status = findViewById(R.id.status)
        pushSwitch = findViewById(R.id.push_switch)

        input.setText(Prefs.baseUrl(this))
        pushSwitch.isChecked = Prefs.pushEnabled(this)
        showCurrentStatus()

        pushSwitch.setOnCheckedChangeListener { _, checked ->
            if (checked) {
                if (needNotificationPermission()) {
                    permissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
                } else {
                    startPush()
                }
            } else {
                Prefs.setPushEnabled(this, false)
                stopService(Intent(this, PushService::class.java))
                status.text = "已关闭消息通知"
            }
        }

        findViewById<Button>(R.id.btn_check).setOnClickListener { checkAndSave() }
        findViewById<Button>(R.id.btn_battery).setOnClickListener { openAppSettings() }
        findViewById<Button>(R.id.btn_back).setOnClickListener { backToChat() }
        findViewById<TextView>(R.id.version_info).text =
            "客户端 ${BuildConfig.VERSION_NAME} · 当前 ${Prefs.baseUrl(this)}"
    }

    /** 设置页是原生白底页，同样要让出状态栏，否则标题会被信号/电池压住。 */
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
        WindowInsetsControllerCompat(window, window.decorView).isAppearanceLightStatusBars = true
    }

    private fun showCurrentStatus() {
        status.text = if (Prefs.hasServer(this)) {
            "当前服务器：${Prefs.baseUrl(this)}"
        } else {
            "尚未设置服务器地址"
        }
    }

    private fun needNotificationPermission(): Boolean =
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED

    private fun startPush() {
        Prefs.setPushEnabled(this, true)
        if (TokenStore.currentToken().isNullOrBlank()) {
            status.text = "已开启。登录网页后会自动开始接收消息。"
            return
        }
        try {
            val service = Intent(this, PushService::class.java)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                startForegroundService(service)
            } else {
                startService(service)
            }
            status.text = "已开启消息通知"
        } catch (e: Exception) {
            status.text = "启动失败：${e.message}"
        }
    }

    private fun checkAndSave() {
        val normalized = Prefs.normalize(input.text.toString())
        if (normalized == null) {
            status.text = "地址格式不对：请填域名或 IP，可带 http:// 或 https:// 与端口"
            return
        }
        status.text = "正在检测 $normalized …"
        val previous = ApiClient.baseUrl
        ApiClient.baseUrl = normalized
        lifecycleScope.launch {
            try {
                // 健康检查在 /api/healthz，不在 /api/v1 下（见 android/README.md 踩坑 7）。
                val resp = ApiClient.getRoot("/api/healthz", auth = false).jsonObject
                val version = resp["version"]?.jsonPrimitive?.contentOrNull
                if (version.isNullOrBlank()) {
                    ApiClient.baseUrl = previous
                    status.text = "这个地址能连通，但返回的不是「危险」服务端（缺少 version 字段）"
                    return@launch
                }
                val db = resp["database"]?.jsonPrimitive?.contentOrNull ?: "unknown"
                Prefs.setBaseUrl(this@SetupActivity, normalized)
                status.text = "连接成功：服务端 $version，数据库 $db。返回聊天即可使用。"
                Toast.makeText(this@SetupActivity, "已保存", Toast.LENGTH_SHORT).show()
            } catch (e: Exception) {
                ApiClient.baseUrl = previous
                status.text = classifyError(normalized, e)
            }
        }
    }

    private fun classifyError(url: String, e: Throwable): String {
        val m = e.message.orEmpty()
        return when {
            m.contains("SSL", true) || m.contains("certificate", true) ||
                m.contains("trust anchor", true) ->
                "证书不受信任。自签 HTTPS 请先把根证书装进系统「用户凭据」，或改用 http://IP:端口。"
            m.contains("failed to connect", true) ||
                m.contains("Unable to resolve host", true) ||
                m.contains("timeout", true) || m.contains("ECONNREFUSED", true) ->
                "连不上 $url。检查地址与端口；若填局域网 IP，服务器 nginx 需监听 0.0.0.0（默认只听 127.0.0.1）。"
            m.contains("CLEARTEXT", true) -> "明文 HTTP 被系统拦截，请检查网络安全配置。"
            else -> "检测失败：${m.ifBlank { e.javaClass.simpleName }}"
        }
    }

    private fun openAppSettings() {
        try {
            val i = Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS)
            i.data = Uri.parse("package:$packageName")
            startActivity(i)
        } catch (ignored: Exception) {
            Toast.makeText(this, "请到系统设置里把本应用加入自启动与电池优化白名单", Toast.LENGTH_LONG).show()
        }
    }

    private fun backToChat() {
        if (!Prefs.hasServer(this)) {
            Toast.makeText(this, "请先设置并检测服务器地址", Toast.LENGTH_SHORT).show()
            return
        }
        val i = Intent(this, MainActivity::class.java)
        i.addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        startActivity(i)
        finish()
    }
}
