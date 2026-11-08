package com.dangerous.app

import android.os.Bundle
import android.widget.Button
import android.widget.EditText
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.lifecycle.lifecycleScope
import com.dangerous.app.data.TokenStore
import com.dangerous.app.net.ApiClient
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/**
 * 危险（Dangerous）安卓客户端 · 主界面（骨架验证用）。
 *
 * 这一版只做三件事，但都是真打真连：
 *   1. 调 /api/v1/healthz 验证网络与服务可达
 *   2. 调 /api/v1/login 验证认证链路与错误处理
 *   3. 调 /api/v1/me 验证 Bearer 鉴权
 *
 * 目的是把「客户端 ↔ 后端」这条链路在骨架阶段就打通，
 * 免得界面写完了才发现协议对不上。
 */
class MainActivity : AppCompatActivity() {

    private companion object {
        const val TAG = "DangerousApp"
    }

    private lateinit var statusView: TextView
    private lateinit var usernameInput: EditText
    private lateinit var passwordInput: EditText

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        TokenStore.init(this)
        setContentView(R.layout.activity_main)

        statusView = findViewById(R.id.status)
        usernameInput = findViewById(R.id.username)
        passwordInput = findViewById(R.id.password)

        findViewById<Button>(R.id.btn_health).setOnClickListener { checkHealth() }
        findViewById<Button>(R.id.btn_login).setOnClickListener { login() }
    }

    private fun checkHealth() {
        android.util.Log.i(TAG, "checkHealth 被点击，开始请求 ${ApiClient.baseUrl}/api/healthz")
        statusView.text = "正在检查服务…"
        lifecycleScope.launch {
            // 🔴 健康检查不在 /api/v1 下 —— 后端注册的是 /healthz 与 /api/healthz
            // 两个别名（见 httpapi/app.go）。/api/v1/healthz 会 404。
            runCatching { ApiClient.getRoot("/api/healthz", auth = false) }
                .onSuccess {
                    android.util.Log.i(TAG, "健康检查成功：$it")
                    statusView.text = "服务正常：$it"
                }
                .onFailure {
                    android.util.Log.e(TAG, "健康检查失败：${it.message}", it)
                    statusView.text = "连接失败：${it.message}"
                }
        }
    }

    private fun login() {
        val username = usernameInput.text.toString().trim()
        val password = passwordInput.text.toString()
        if (username.isEmpty() || password.isEmpty()) {
            statusView.text = "请填写用户名和密码"
            return
        }
        statusView.text = "正在登录…"
        lifecycleScope.launch {
            runCatching {
                val body = buildJsonObject {
                    put("username", JsonPrimitive(username))
                    put("password", JsonPrimitive(password))
                }
                ApiClient.post("/login", body, auth = false)
            }.onSuccess { resp ->
                // 后端登录响应结构：{ token, account: {...}, must_change_password }
                // （见 httpapi/auth.go 的 loginResponse）
                val obj = resp.jsonObject
                val token = obj["token"]?.jsonPrimitive?.contentOrNull
                if (token.isNullOrBlank()) {
                    statusView.text = "登录响应异常：$resp"
                    return@onSuccess
                }
                TokenStore.saveToken(token)

                // 🔴 首登强制改密：must_change_password 为 true 时必须跳改密页，
                //    否则用户能进主界面但很多接口会被拒。
                val mustChange = obj["must_change_password"]?.jsonPrimitive?.contentOrNull == "true"
                statusView.text = if (mustChange) {
                    "登录成功（首次登录需修改密码）"
                } else {
                    "登录成功，token 已存入 Keystore 加密存储"
                }
                Toast.makeText(this@MainActivity, "登录成功", Toast.LENGTH_SHORT).show()
            }.onFailure { e ->
                val msg = (e as? ApiClient.ApiException)?.message ?: e.message
                statusView.text = "登录失败：$msg"
            }
        }
    }
}
