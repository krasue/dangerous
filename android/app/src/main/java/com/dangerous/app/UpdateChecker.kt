package com.dangerous.app

import android.util.Log
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import java.util.concurrent.TimeUnit

/**
 * 服务端 `/dl/latest.json` 的解析结果。
 *
 * 字段名与 [UpdateChecker.parseLatest] 的输入严格对应，不做「猜别名」——
 * 清单是我们自己发的，格式只有一种；猜别名等于把「服务端写错了字段名」
 * 变成「客户端静默认为没有更新」，那种故障没人查得出来。
 */
data class RemoteVersion(
    val code: Int,
    val name: String,
    val size: Long,
    val sha256: String,
    val url: String,
    val notes: String?,
)

/**
 * 版本清单拉取与判新。
 *
 * 🔴 这个类存在的唯一目的是「**绝不谎报有新版本**」。
 *    PRD P1-6：无网络 / 404 / 清单字段缺失时一律静默降级为「检查不到」。
 *    所以 [fetchLatest] 只有两种出口：一个**每一个字段都验过的** RemoteVersion，
 *    或者 null。任何一条不满足就 null —— 宁可让用户少看到一次更新提示，
 *    也不能让他按提示下到一个 404 页面或半个包。
 *
 * 两层拆分是刻意的：
 *  - [parseLatest] 是**纯函数**（不碰网络、不碰 Android API），可以被真正的
 *    JVM 测试逐条喂夹具；
 *  - [fetchLatest] 只负责取字节 + 兜住一切异常。
 *    把校验塞进网络回调里，那些校验分支就只能靠「装到真机上断网试试」来验证。
 */
object UpdateChecker {

    private const val TAG = "DangerousUpdate"

    /** 清单里唯一认识的 schema。将来改格式要递增它，老客户端据此处直接放弃。 */
    private const val SUPPORTED_SCHEMA = 1

    /** 64 位小写 hex。大写 / 带空格 / 长度不对一律不认。 */
    private val SHA256_RE = Regex("^[0-9a-f]{64}$")

    /**
     * 检查更新用的短超时客户端。
     *
     * 为什么和业务 OkHttp 分开：这是启动路径上的**静默**请求，卡 30 秒会拖着
     * 首屏一起慢；而它失败没有任何后果（下次启动再查），所以短超时是纯收益。
     */
    private val client: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(6, TimeUnit.SECONDS)
            .readTimeout(10, TimeUnit.SECONDS)
            .callTimeout(15, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    private val json = Json { ignoreUnknownKeys = true; isLenient = true }

    /**
     * 拉取 `{baseUrl}/dl/latest.json`。
     *
     * 任何失败（断网 / 404 / 非 JSON / 字段缺失或不合法）返回 null，**绝不抛异常**。
     * 调用方据此把界面留在「未获取到版本信息」，而不是弹一个假的「有新版本」。
     *
     * @param baseUrl 用户配置的服务器地址（不含 /api/v1）。
     */
    suspend fun fetchLatest(baseUrl: String): RemoteVersion? = withContext(Dispatchers.IO) {
        val base = baseUrl.trim().trimEnd('/')
        if (base.isEmpty()) {
            Log.i(TAG, "服务器地址为空，跳过版本检查")
            return@withContext null
        }
        val url = "$base/dl/latest.json"
        var response: okhttp3.Response? = null
        try {
            response = client.newCall(
                Request.Builder()
                    .url(url)
                    .header("Accept", "application/json")
                    .build(),
            ).execute()

            if (!response.isSuccessful) {
                // 404 是最常见的一种（还没上传 latest.json）。不刷警告级日志：
                // 这是正常状态，不是故障。
                Log.i(TAG, "版本清单不可用：HTTP ${response.code} $url")
                return@withContext null
            }
            val body = response.body?.string()
            if (body.isNullOrBlank()) {
                Log.w(TAG, "版本清单为空响应体：$url")
                return@withContext null
            }
            parseLatest(body)
        } catch (e: Exception) {
            // 断网 / DNS 失败 / TLS 失败 / 超时都落在这里。
            // 不 rethrow：静默降级是 PRD 的硬要求（P0-3「检查失败静默，不报错」）。
            Log.w(TAG, "版本检查失败（静默降级）：$url — ${e.javaClass.simpleName}: ${e.message}")
            null
        } finally {
            response?.close()
        }
    }

    /**
     * 解析 `latest.json`。纯函数：同样的输入永远同样的输出，不读写任何外部状态。
     *
     * 判据逐条对应一种真实会发生的坏清单：
     *  1. 顶层不是 JSON 对象 → null（HTML 错误页、nginx 默认页都会被这一步挡住，
     *     否则「网站 404 页面」会被当成「清单」，字段取空后又是一坨误判）；
     *  2. `schema` 存在但不是 1 → null（未来格式，老客户端不该猜）；
     *  3. `version_code` 不是正整数 → null；
     *  4. `version_name` 空白 → null（弹窗要显示它，空串会变成「发现新版本 v」）；
     *  5. `size` 不是正数 → null（进度条要分母）；
     *  6. `sha256` 不是 64 位小写 hex → null（**这是唯一的安全判据**，
     *     库里没有它就没法验包，那就不该下）；
     *  7. `url` 不以 `https://` 开头 → null。
     *     为什么必须 https：下载的是**要装进系统**的可执行文件，明文 http
     *     等于允许链路上任何人替换安装包。服务端是自签名分发，没有商店把关，
     *     这条是最后一道防线。
     */
    fun parseLatest(body: String): RemoteVersion? {
        val root: JsonObject = try {
            json.parseToJsonElement(body).let { element ->
                element as? JsonObject ?: run {
                    Log.w(TAG, "版本清单顶层不是 JSON 对象，放弃")
                    return null
                }
            }
        } catch (e: Exception) {
            // 非 JSON（HTML 错误页 / 空壳）——这是「不认识的响应」，不是「没有更新」。
            Log.w(TAG, "版本清单不是合法 JSON：${e.javaClass.simpleName}")
            return null
        }

        val schema = root.intOf("schema")
        if (schema != null && schema != SUPPORTED_SCHEMA) {
            Log.w(TAG, "版本清单 schema=$schema，本客户端只认 $SUPPORTED_SCHEMA，放弃")
            return null
        }

        val code = root.intOf("version_code")
        if (code == null || code <= 0) {
            Log.w(TAG, "版本清单 version_code 缺失或非正数，放弃")
            return null
        }

        val name = root.str("version_name")?.trim()
        if (name.isNullOrEmpty()) {
            Log.w(TAG, "版本清单 version_name 缺失或空白，放弃")
            return null
        }

        val size = root.longOf("size")
        if (size == null || size <= 0L) {
            Log.w(TAG, "版本清单 size 缺失或非正数，放弃")
            return null
        }

        val sha256 = root.str("sha256")?.trim()
        if (sha256 == null || !SHA256_RE.matches(sha256)) {
            // 不打印整串哈希以外的内容；这里连哈希都不打，只说「格式不合规」，
            // 免得日志里出现一个看起来像真的、其实抄错的指纹。
            Log.w(TAG, "版本清单 sha256 不是 64 位小写 hex，放弃")
            return null
        }

        val url = root.str("url")?.trim()
        if (url == null || !url.startsWith("https://")) {
            Log.w(TAG, "版本清单 url 缺失或不是 https，放弃")
            return null
        }

        return RemoteVersion(
            code = code,
            name = name,
            size = size,
            sha256 = sha256,
            url = url,
            notes = root.str("notes")?.takeIf { it.isNotBlank() },
        )
    }

    /**
     * 服务端版本是否比本地新。
     *
     * 只比 versionCode：版本名是给人看的字符串，`0.46.0` 与 `0.46.0-hotfix`
     * 排序规则一旦靠字符串比较就会出错，而 versionCode 是单调递增的整数。
     */
    fun isNewer(remote: RemoteVersion, localCode: Int): Boolean = remote.code > localCode

    // ── JSON 取值小工具 ────────────────────────────────────────────────
    // 一律 `as? JsonPrimitive`：字段是对象 / 数组时 jsonPrimitive 会**抛异常**，
    // 那会让「服务端把 url 写成对象」变成一次崩溃而不是一次静默降级。
    private fun JsonObject.str(key: String): String? =
        (this[key] as? JsonPrimitive)?.contentOrNull

    private fun JsonObject.intOf(key: String): Int? =
        (this[key] as? JsonPrimitive)?.intOrNull

    private fun JsonObject.longOf(key: String): Long? =
        (this[key] as? JsonPrimitive)?.longOrNull
}

/**
 * 与网页之间的线协议（wire protocol）。
 *
 * 放在本文件而不是 [UpdateManager] 里，是为了**可测**：这四个字段一旦写错一个字，
 * 网页那边就是「永远显示未知状态」，而它跑在 WebView 里、没有任何报错。
 * 跟着 UpdateManager 走的话，它连同 MainActivity 一起只能在真机上肉眼看；
 * 留在这里（只依赖 kotlinx.serialization）就能被真正的 JVM 测试逐条钉住。
 */
internal object UpdateWire {

    private val json = Json { encodeDefaults = true }

    /**
     * `getClientInfo()` 的返回体。
     *
     * 网页靠它判断「我是不是新壳」。老壳（0.20.4）根本没有这个方法，
     * 所以网页的判据是 `typeof DangerousNative.getClientInfo !== 'function'`，
     * 与版本号无关 —— 版本号只用于显示。
     */
    fun clientInfo(versionCode: Int, versionName: String): String = encode(
        buildJsonObject {
            put("versionCode", versionCode)
            put("versionName", versionName)
            put("canSelfUpdate", true)
        },
    )

    /**
     * `getUpdateState()` / `window.__dangerousUpdate(...)` 的返回体。
     *
     * `version` / `error` 用 JsonNull 而不是省略：网页侧 `state.version` 读出来
     * 永远是「字符串或 null」，不需要再区分「键不存在」与「值是 null」两种空。
     */
    fun state(
        state: String,
        progress: Int,
        version: String?,
        error: String?,
        upToDate: Boolean,
    ): String = encode(
        buildJsonObject {
            put("state", state)
            put("progress", progress)
            if (version != null) {
                put("version", version)
            } else {
                put("version", JsonNull)
            }
            if (error != null) {
                put("error", error)
            } else {
                put("error", JsonNull)
            }
            put("upToDate", upToDate)
        },
    )

    /**
     * 统一序列化。用 JsonObject 而不是手拼字符串：版本说明里出现引号、反斜杠、
     * 换行时，手拼的 JSON 会静默变成语法错误，网页侧 `window.__dangerousUpdate`
     * 一个参数都收不到。
     */
    private fun encode(obj: JsonObject): String =
        json.encodeToString(JsonObject.serializer(), obj)
}
