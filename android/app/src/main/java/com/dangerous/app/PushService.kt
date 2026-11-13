package com.dangerous.app

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.Uri
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.app.ServiceCompat
import com.dangerous.app.data.TokenStore
import com.dangerous.app.net.ApiClient
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.longOrNull
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.Collections
import java.util.concurrent.ConcurrentHashMap

/**
 * 原生 WebSocket 前台服务 —— 方案 A 的推送通道。
 *
 * 为什么服务端零改动：
 *  - 复用现有 POST /ws/ticket + GET /ws 握手，不新增接口；
 *  - 不设置 Origin 头，coder/websocket 直接放行；
 *  - 服务端 push/dispatcher.go 本就「跳过正连着 WS 的设备」，
 *    这条连接在线时服务端自动不发 Web Push，无需订阅、无需 VAPID。
 *
 * 为什么不是「必达」：Android 12+ 后台启动限制、Android 15 dataSync
 * 每 24h 约 6h 上限、厂商 ROM 省电策略都会杀长连。但服务端
 * message_deliveries + 上线 sync 补推 30 天保证消息不丢，只是提醒晚到。
 */
class PushService : Service() {

    private data class ConvInfo(
        val title: String,
        val muted: Boolean,
        val type: String,
        val convJson: String,
    )

    companion object {
        private const val TAG = "DangerousPush"
        private const val CHANNEL_SERVICE = "dangerous_service"

        /**
         * 「新消息」渠道 id。
         *
         * v0.46.0 起不再是 private：`UpdateManager` 的「下载完成」通知要复用它。
         * 🔴 复用的是**同一个 id**，不是新建一个「应用更新」渠道 —— 通知设置里
         * 多出一个平行分类，用户会以为自己开了两个开关，而我们两个渠道都发过东西时
         * 他会以为消息重复了。
         */
        const val CHANNEL_MESSAGES = "dangerous_messages"

        private const val NOTIF_SERVICE_ID = 9001
        private const val NOTIF_MESSAGE_ID = 9002
        const val ACTION_STOP = "com.dangerous.app.STOP_PUSH"

        /**
         * 建通知渠道。幂等，可任意次数调用。
         *
         * 单独抽成 static 的理由：渠道只在 `onCreate` 里建，于是**从没启动过推送**
         * 的用户（没开通知开关）根本没有渠道，而 API 26+ 往不存在的渠道发通知是
         * 静默丢弃 —— 表现为「下载完成的通知有时有、有时没有」，且只在一部分用户
         * 身上复现。现在推送服务与更新通知都走这一个函数建。
         */
        fun ensureChannels(context: Context) {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
            val nm = context.getSystemService(NotificationManager::class.java) ?: return
            nm.createNotificationChannel(
                NotificationChannel(
                    CHANNEL_SERVICE,
                    "后台连接",
                    NotificationManager.IMPORTANCE_LOW,
                ).apply { description = "保持连接以便接收新消息提醒" }
            )
            nm.createNotificationChannel(
                NotificationChannel(
                    CHANNEL_MESSAGES,
                    "新消息",
                    NotificationManager.IMPORTANCE_HIGH,
                ).apply { description = "聊天消息提醒" }
            )
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val json = Json { ignoreUnknownKeys = true; isLenient = true }

    @Volatile
    private var stopped = false

    @Volatile
    private var started = false

    private var webSocket: WebSocket? = null
    private var reconnectJob: Job? = null
    private var reconnectAttempts = 0
    private var accountId: Long = -1
    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    private val convCache = ConcurrentHashMap<String, ConvInfo>()
    private val seenMessages: MutableSet<String> =
        Collections.newSetFromMap(ConcurrentHashMap<String, Boolean>())

    override fun onCreate() {
        super.onCreate()
        createChannels()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        if (started && !stopped) return START_STICKY
        started = true
        stopped = false

        ApiClient.configure(this)
        if (!Prefs.hasServer(this) || !Prefs.pushEnabled(this) ||
            TokenStore.currentToken().isNullOrBlank()
        ) {
            stopSelf()
            return START_NOT_STICKY
        }

        ServiceCompat.startForeground(
            this,
            NOTIF_SERVICE_ID,
            buildServiceNotification(),
            ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC,
        )
        registerNetworkCallback()
        scope.launch {
            refreshConversations()
            connect()
        }
        return START_STICKY
    }

    /**
     * Android 15（API 35）：dataSync / mediaProcessing 前台服务每 24 小时
     * 累计上限约 6 小时，到点必须停，否则系统判 ANR。
     * stopSelf() 是正常停止，不会触发 START_STICKY 重建；下次用户打开 App
     * 时由 MainActivity.maybeStartPush() 从前台上下文重新启动。
     */
    override fun onTimeout(startId: Int, fgsType: Int) {
        Log.i(TAG, "前台服务达到 Android 15 时长上限，停止并等待下次打开 App 恢复")
        Prefs.setNeedRestart(this, true)
        stopped = true
        stopSelf()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        stopped = true
        scope.cancel()
        try {
            webSocket?.cancel()
        } catch (ignored: Exception) {
        }
        networkCallback?.let {
            try {
                (getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager)
                    .unregisterNetworkCallback(it)
            } catch (ignored: Exception) {
            }
        }
        super.onDestroy()
    }

    // ── 连接 ────────────────────────────────────────────────────────────

    private suspend fun connect() {
        if (stopped) return
        try {
            val resp = ApiClient.post("/ws/ticket", null, true).jsonObject
            val ticket = resp["ticket"]?.jsonPrimitive?.content
            if (ticket.isNullOrBlank()) {
                scheduleReconnect()
                return
            }
            val base = Uri.parse(ApiClient.baseUrl)
            val scheme = if (base.scheme == "https") "wss" else "ws"
            // base.authority 已含端口；同源加载，与网页 WS 指向同一后端。
            val url = "$scheme://${base.authority}/api/v1/ws" +
                "?ticket=${Uri.encode(ticket)}&device_id=${Uri.encode(TokenStore.nativeDeviceKey())}"
            val request = Request.Builder().url(url).build()
            webSocket = ApiClient.newWebSocket(request, object : WebSocketListener() {
                override fun onOpen(webSocket: WebSocket, response: Response) {
                    reconnectAttempts = 0
                    Log.i(TAG, "原生 WS 已连接")
                }

                override fun onMessage(webSocket: WebSocket, text: String) {
                    handleFrame(text)
                }

                override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                    Log.w(TAG, "原生 WS 断开：${t.message}")
                    scheduleReconnect()
                }

                override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                    scheduleReconnect()
                }
            })
        } catch (e: Exception) {
            Log.w(TAG, "取 ticket 失败：${e.message}")
            scheduleReconnect()
        }
    }

    private fun scheduleReconnect() {
        if (stopped) return
        reconnectJob?.cancel()
        reconnectJob = scope.launch {
            val attempt = reconnectAttempts++
            val wait = (1000L shl minOf(attempt, 5)).coerceAtMost(30_000L)
            delay(wait)
            try {
                webSocket?.cancel()
            } catch (ignored: Exception) {
            }
            connect()
        }
    }

    private fun registerNetworkCallback() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                if (stopped) return
                reconnectJob?.cancel()
                scope.launch {
                    try {
                        webSocket?.cancel()
                    } catch (ignored: Exception) {
                    }
                    reconnectAttempts = 0
                    refreshConversations()
                    connect()
                }
            }
        }
        networkCallback = cb
        try {
            cm.registerDefaultNetworkCallback(cb)
        } catch (ignored: Exception) {
        }
    }

    // ── 帧处理 ──────────────────────────────────────────────────────────

    private fun handleFrame(text: String) {
        val frame = runCatching { json.parseToJsonElement(text).jsonObject }.getOrNull() ?: return
        when (frame["type"]?.jsonPrimitive?.content) {
            "hello" -> {
                val d = frame["data"]?.jsonObject
                accountId = d?.get("account_id")?.jsonPrimitive?.longOrNull ?: -1
                scope.launch { refreshConversations() }
            }
            "ping" -> {
                val ts = frame["ts"]?.jsonPrimitive?.content.orEmpty()
                val pong = "{\"v\":1,\"type\":\"pong\",\"ts\":\"$ts\",\"data\":{\"ts\":\"$ts\"}}"
                try {
                    webSocket?.send(pong)
                } catch (ignored: Exception) {
                }
            }
            // sync_start / sync_batch / sync_end 是上线补推的历史消息，
            // 必须忽略：否则每次重连都会把 30 天窗口的消息刷成一屏通知。
            "message" -> frame["data"]?.jsonObject?.let { onMessageFrame(it) }
            else -> Unit
        }
    }

    private fun onMessageFrame(d: JsonObject) {
        val messageId = d["message_id"]?.jsonPrimitive?.content ?: return
        if (!seenMessages.add(messageId)) return
        if (seenMessages.size > 500) {
            synchronized(seenMessages) { seenMessages.clear() }
        }

        val senderId = d["sender"]?.jsonObject?.get("id")?.jsonPrimitive?.longOrNull ?: -1
        if (accountId > 0 && senderId == accountId) return
        if (d["recalled"]?.jsonPrimitive?.booleanOrNull == true) return
        if (DangerousApp.foreground) return

        val convKey = d["conversation_key"]?.jsonPrimitive?.content ?: return
        val info = convCache[convKey]
        if (info?.muted == true) return

        val kind = d["kind"]?.jsonPrimitive?.content ?: "text"
        var body = if (kind == "image") "[图片]" else d["text"]?.jsonPrimitive?.content.orEmpty()
        val sender = d["sender"]?.jsonObject
        val senderName = sender?.get("nickname")?.jsonPrimitive?.contentOrNull
            ?.takeIf { it.isNotBlank() }
            ?: sender?.get("username")?.jsonPrimitive?.content.orEmpty()
        if (info?.type == "room" && senderName.isNotBlank()) body = "$senderName：$body"

        showMessageNotification(
            tag = convKey,
            title = info?.title?.takeIf { it.isNotBlank() } ?: "危险",
            body = body.ifBlank { "你有一条新消息" },
            convJson = info?.convJson.orEmpty(),
        )
    }

    // ── 会话缓存（拿标题 / 免打扰 / 深链参数）────────────────────────────

    private suspend fun refreshConversations() {
        try {
            val arr = ApiClient.get("/conversations").jsonObject["conversations"]?.jsonArray
                ?: return
            val map = HashMap<String, ConvInfo>()
            for (element in arr) {
                val c = element.jsonObject
                val key = c["conversation_key"]?.jsonPrimitive?.content ?: continue
                val type = c["conversation_type"]?.jsonPrimitive?.content ?: "direct"
                val muted = c["muted"]?.jsonPrimitive?.booleanOrNull ?: false
                val room = c["room"]?.jsonObject
                val peer = c["peer"]?.jsonObject

                val title: String
                val convJson: String
                if (type == "room") {
                    val rid = room?.get("id")?.jsonPrimitive?.longOrNull ?: -1
                    title = room?.get("name")?.jsonPrimitive?.content ?: "聊天群"
                    convJson = if (rid > 0) {
                        "{\"type\":\"room\",\"room_id\":$rid,\"title\":\"${esc(title)}\"}"
                    } else ""
                } else {
                    val pid = peer?.get("id")?.jsonPrimitive?.longOrNull ?: -1
                    title = peer?.get("nickname")?.jsonPrimitive?.contentOrNull
                        ?.takeIf { it.isNotBlank() }
                        ?: peer?.get("username")?.jsonPrimitive?.content ?: "私聊"
                    convJson = if (pid > 0) {
                        "{\"type\":\"direct\",\"peer_id\":$pid,\"title\":\"${esc(title)}\"}"
                    } else ""
                }
                map[key] = ConvInfo(title, muted, type, convJson)
            }
            convCache.clear()
            convCache.putAll(map)
        } catch (e: Exception) {
            // 缓存保留旧值，网络抖动不该让通知标题退化成「危险」。
        }
    }

    private fun esc(s: String): String = s
        .replace("\\", "\\\\")
        .replace("\"", "\\\"")
        .replace("\n", "\\n")
        .replace("\r", "\\r")

    // ── 通知 ────────────────────────────────────────────────────────────

    private fun createChannels() {
        // 实现只有一份，见 companion 的 ensureChannels（更新通知也调它）。
        ensureChannels(this)
    }

    private fun buildServiceNotification() = NotificationCompat.Builder(this, CHANNEL_SERVICE)
        .setSmallIcon(R.drawable.ic_stat_dangerous)
        .setContentTitle(getString(R.string.service_notification_title))
        .setContentText(getString(R.string.service_notification_body))
        .setPriority(NotificationCompat.PRIORITY_LOW)
        .setOngoing(true)
        .setContentIntent(
            PendingIntent.getActivity(
                this,
                0,
                Intent(this, MainActivity::class.java),
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
        )
        .build()

    private fun showMessageNotification(
        tag: String,
        title: String,
        body: String,
        convJson: String,
    ) {
        val intent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            // 复用网页 v0.14.0 的 /?push_conv= 冷启动深链，前端零改动。
            if (convJson.isNotBlank()) putExtra(MainActivity.EXTRA_PUSH_CONV, convJson)
        }
        val requestCode = tag.hashCode() and 0x7fffffff
        val pi = PendingIntent.getActivity(
            this,
            requestCode,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(this, CHANNEL_MESSAGES)
            .setSmallIcon(R.drawable.ic_stat_dangerous)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setCategory(NotificationCompat.CATEGORY_MESSAGE)
            .setAutoCancel(true)
            .setContentIntent(pi)
            .build()

        try {
            // tag 用 conversation_key：同一会话的通知互相替换，不刷屏。
            NotificationManagerCompat.from(this).notify(tag, NOTIF_MESSAGE_ID, notification)
        } catch (e: SecurityException) {
            // POST_NOTIFICATIONS 未授予时静默跳过，别把服务搞崩。
        }
    }
}
