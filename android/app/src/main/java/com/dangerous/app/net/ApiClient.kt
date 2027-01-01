package com.dangerous.app.net

import android.content.Context
import com.dangerous.app.Prefs
import com.dangerous.app.data.TokenStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.TimeUnit

/**
 * 危险（Dangerous）安卓客户端 · HTTP 客户端。
 *
 * 与 Web 端（web/src/api.ts）保持同一套约定：
 *   - 基址 + /api/v1 前缀
 *   - Authorization: Bearer <token>
 *   - 错误体形状 { error: { code, message } }
 *
 * 🔴 为什么后端不用改：所有接口都是同源 /api/v1 相对路径 + Bearer 头，
 *    没有 cookie、没有 CSRF token、没有 Origin 依赖（WS 也不校验 Origin）。
 *    原生客户端只要拼对基址就能直接用，无需后端加 CORS。
 */
object ApiClient {

    /** 服务端基址：由用户在设置页填写（随部署域名，客户端不预设任何地址）。 */
    var baseUrl: String = Prefs.DEFAULT_BASE_URL

    /** 从本地偏好恢复基址。Activity / Service / Application 启动时各调一次。 */
    fun configure(context: Context) {
        val saved = Prefs.baseUrl(context)
        if (saved.isNotBlank()) baseUrl = saved
    }

    private val json = Json {
        ignoreUnknownKeys = true
        isLenient = true
    }

    private val http: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .writeTimeout(30, TimeUnit.SECONDS)
            // WebSocket 长连：ping 间隔必须小于服务端 25s 心跳的一半，
            // 否则服务端 watchdog 判定断线（见 ws/server.go 心跳逻辑）。
            .pingInterval(20, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    /** 错误：带业务 code，便于 UI 做差异化提示。 */
    class ApiException(val code: String, override val message: String) : Exception(message)

    /**
     * 发请求并解析 JSON。
     *
     * @param path 相对路径，如 "/login"（不要带 /api/v1 前缀）
     */
    suspend fun request(
        path: String,
        method: String = "GET",
        body: JsonElement? = null,
        auth: Boolean = true,
    ): JsonElement = withContext(Dispatchers.IO) {
        val builder = Request.Builder()
            .url(baseUrl.trimEnd('/') + "/api/v1" + path)

        if (auth) {
            TokenStore.currentToken()?.let { token ->
                builder.header("Authorization", "Bearer $token")
            }
        }

        // 🔴 OkHttp 硬性要求 POST/PUT/PATCH 必须带 body，传 null 会直接抛
        //    "method POST must have a request body."。v0.16.0 的 /ws/ticket
        //    正是这样调的，导致推送服务永远取不到票据、WS 连不上、通知全哑。
        //    后端这些接口都不读 body，补一个空 JSON 对象即可。
        val jsonMediaType = "application/json; charset=utf-8".toMediaType()
        val payload = body?.toString()?.toRequestBody(jsonMediaType)
            ?: if (method == "POST" || method == "PUT" || method == "PATCH") {
                "{}".toRequestBody(jsonMediaType)
            } else {
                null
            }

        builder.method(method, payload)

        http.newCall(builder.build()).execute().use { resp ->
            val text = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                // 错误体形状与 Web 端一致：{ "error": { "code", "message" } }
                val err = runCatching {
                    json.parseToJsonElement(text).jsonObject["error"]?.jsonObject
                }.getOrNull()
                val code = err?.get("code")?.jsonPrimitive?.contentOrNull ?: "http_error"
                val msg = err?.get("message")?.jsonPrimitive?.contentOrNull
                    ?: "HTTP ${resp.code}"
                throw ApiException(code, msg)
            }
            if (text.isBlank()) return@withContext json.parseToJsonElement("{}")
            json.parseToJsonElement(text)
        }
    }

    /** 便捷方法。 */
    suspend fun get(path: String, auth: Boolean = true) = request(path, "GET", null, auth)

    suspend fun post(path: String, body: JsonElement? = null, auth: Boolean = true) =
        request(path, "POST", body, auth)

    /**
     * 请求根路径下的端点（不带 /api/v1 前缀）。
     *
     * 🔴 健康检查是特例：后端注册的是 `/healthz` 与 `/api/healthz` 两个别名
     *    （见 httpapi/app.go 的 NewRouter），`/api/v1/healthz` 会 404。
     *    所以健康检查走这个方法，不要硬拼相对路径。
     */
    suspend fun getRoot(path: String, auth: Boolean = true): JsonElement =
        withContext(Dispatchers.IO) {
            val builder = Request.Builder().url(baseUrl.trimEnd('/') + path)
            if (auth) {
                TokenStore.currentToken()?.let { builder.header("Authorization", "Bearer $it") }
            }
            http.newCall(builder.build()).execute().use { resp ->
                val text = resp.body?.string().orEmpty()
                if (!resp.isSuccessful) {
                    throw ApiException("http_error", "HTTP ${resp.code}")
                }
            if (text.isBlank()) json.parseToJsonElement("{}") else json.parseToJsonElement(text)
        }
    }

    /**
     * 供 PushService 复用同一个 OkHttpClient（含 20s pingInterval），
     * 保证原生 WS 与网页 WS 心跳节奏一致，不被服务端 watchdog 判掉线。
     */
    fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket =
        http.newWebSocket(request, listener)
}
