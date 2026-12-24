package dev.pocketrunner.data

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL

data class HealthInfo(
    val status: String,
    val uptimeSec: Long,
    val activeRuns: Int,
    val authEnabled: Boolean,
    val languages: List<String>,
    val codeCompilerEnabled: Boolean,
    val runWasmEnabled: Boolean,
    val searchEnabled: Boolean,
    val fetchUrlContentEnabled: Boolean
)

data class PackInfo(
    val id: String,
    val name: String,
    val version: String,
    val languages: List<String>,
    val sizeBytes: Long,
    val bytesDownloaded: Long,
    val state: String,
    val error: String
)

data class RunResult(
    val language: String,
    val stdout: String,
    val stderr: String,
    val output: String,
    val exitCode: Int,
    val durationMs: Long,
    val timedOut: Boolean,
    val truncated: Boolean,
    val error: String
)

data class SearchConfigInfo(
    val provider: String,
    val searxngUrl: String,
    val hasApiKey: Boolean
)

data class LogEvent(
    val id: Long,
    val timestamp: String,
    val level: String,
    val kind: String,
    val message: String,
    val language: String,
    val durationMs: Long,
    val exitCode: Int,
    val timedOut: Boolean
)

class McpdClient(private val portProvider: () -> Int, private val tokenProvider: () -> String) {

    private fun baseUrl(): String = "http://127.0.0.1:${portProvider()}"

    private fun request(method: String, path: String, body: String? = null, timeoutMs: Int = 20000): String {
        val conn = (URL(baseUrl() + path).openConnection() as HttpURLConnection).apply {
            requestMethod = method
            connectTimeout = 3000
            readTimeout = timeoutMs
            setRequestProperty("Accept", "application/json")
            val tok = tokenProvider()
            if (tok.isNotEmpty()) {
                setRequestProperty("Authorization", "Bearer $tok")
            }
            if (body != null) {
                doOutput = true
                setRequestProperty("Content-Type", "application/json")
            }
        }
        try {
            if (body != null) {
                OutputStreamWriter(conn.outputStream, Charsets.UTF_8).use { it.write(body) }
            }
            val stream = if (conn.responseCode in 200..299) conn.inputStream else conn.errorStream
            return stream?.let { BufferedReader(InputStreamReader(it, Charsets.UTF_8)).use { r -> r.readText() } } ?: ""
        } finally {
            conn.disconnect()
        }
    }

    suspend fun health(): HealthInfo? = withContext(Dispatchers.IO) {
        try {
            val raw = request("GET", "/health", timeoutMs = 2000)
            if (raw.isBlank()) return@withContext null
            val j = JSONObject(raw)
            val langsArr = j.optJSONArray("languages") ?: JSONArray()
            val langs = (0 until langsArr.length()).map { langsArr.getString(it) }
            val tools = j.optJSONObject("tools") ?: JSONObject()
            HealthInfo(
                status = j.optString("status", "unknown"),
                uptimeSec = j.optLong("uptime_sec", 0),
                activeRuns = j.optInt("active_runs", 0),
                authEnabled = j.optBoolean("auth_enabled", true),
                languages = langs,
                codeCompilerEnabled = tools.optBoolean("code_compiler", true),
                runWasmEnabled = tools.optBoolean("run_wasm", true),
                searchEnabled = tools.optBoolean("search", true),
                fetchUrlContentEnabled = tools.optBoolean("fetch_url_content", true)
            )
        } catch (_: Exception) {
            null
        }
    }

    suspend fun updateTools(
        codeCompiler: Boolean,
        runWasm: Boolean,
        search: Boolean,
        fetchUrlContent: Boolean
    ): Boolean = withContext(Dispatchers.IO) {
        try {
            val payload = JSONObject().apply {
                put("code_compiler", codeCompiler)
                put("run_wasm", runWasm)
                put("search", search)
                put("fetch_url_content", fetchUrlContent)
            }.toString()
            request("PATCH", "/v1/tools", payload, timeoutMs = 3000)
            true
        } catch (_: Exception) {
            false
        }
    }

    suspend fun runCode(language: String, code: String, stdin: String, timeoutMs: Int): RunResult = withContext(Dispatchers.IO) {
        val payload = JSONObject().apply {
            put("language", language)
            put("code", code)
            put("stdin", stdin)
            put("timeout_ms", timeoutMs)
        }.toString()
        val raw = request("POST", "/v1/run", payload, timeoutMs = timeoutMs + 15000)
        val j = JSONObject(raw)
        RunResult(
            language = j.optString("language", language),
            stdout = j.optString("stdout", ""),
            stderr = j.optString("stderr", ""),
            output = j.optString("output", ""),
            exitCode = j.optInt("exit_code", -1),
            durationMs = j.optLong("duration_ms", 0),
            timedOut = j.optBoolean("timed_out", false),
            truncated = j.optBoolean("truncated", false),
            error = j.optString("error", "")
        )
    }

    suspend fun getSearchConfig(): SearchConfigInfo? = withContext(Dispatchers.IO) {
        try {
            val raw = request("GET", "/v1/search-config", timeoutMs = 3000)
            val j = JSONObject(raw)
            SearchConfigInfo(
                provider = j.optString("provider", "auto"),
                searxngUrl = j.optString("searxng_url", ""),
                hasApiKey = j.optBoolean("has_api_key", false)
            )
        } catch (_: Exception) {
            null
        }
    }

    suspend fun updateSearchConfig(provider: String, searxngUrl: String, apiKey: String): SearchConfigInfo? = withContext(Dispatchers.IO) {
        try {
            val payload = JSONObject().apply {
                put("provider", provider)
                put("searxng_url", searxngUrl)
                if (apiKey.isNotBlank()) put("api_key", apiKey)
            }.toString()
            val raw = request("PATCH", "/v1/search-config", payload, timeoutMs = 3000)
            val j = JSONObject(raw)
            SearchConfigInfo(
                provider = j.optString("provider", provider),
                searxngUrl = j.optString("searxng_url", searxngUrl),
                hasApiKey = j.optBoolean("has_api_key", apiKey.isNotBlank())
            )
        } catch (_: Exception) {
            null
        }
    }

    suspend fun listPacks(): List<PackInfo> = withContext(Dispatchers.IO) {
        try {
            val raw = request("GET", "/v1/packs", timeoutMs = 3000)
            val arr = JSONObject(raw).optJSONArray("packs") ?: JSONArray()
            (0 until arr.length()).map { i ->
                val p = arr.getJSONObject(i)
                val langsArr = p.optJSONArray("languages") ?: JSONArray()
                PackInfo(
                    id = p.getString("id"),
                    name = p.getString("name"),
                    version = p.optString("version", ""),
                    languages = (0 until langsArr.length()).map { langsArr.getString(it) },
                    sizeBytes = p.optLong("size_bytes", 0),
                    bytesDownloaded = p.optLong("bytes_downloaded", 0),
                    state = p.optString("state", "not_installed"),
                    error = p.optString("error", "")
                )
            }
        } catch (_: Exception) {
            emptyList()
        }
    }

    suspend fun installPack(id: String): Boolean = withContext(Dispatchers.IO) {
        try {
            request("POST", "/v1/packs/$id/install", "{}", timeoutMs = 5000)
            true
        } catch (_: Exception) {
            false
        }
    }

    suspend fun deletePack(id: String): Boolean = withContext(Dispatchers.IO) {
        try {
            request("DELETE", "/v1/packs/$id", timeoutMs = 5000)
            true
        } catch (_: Exception) {
            false
        }
    }

    suspend fun listLogs(): List<LogEvent> = withContext(Dispatchers.IO) {
        try {
            val raw = request("GET", "/v1/logs", timeoutMs = 3000)
            val arr = JSONObject(raw).optJSONArray("events") ?: JSONArray()
            (0 until arr.length()).map { i ->
                val e = arr.getJSONObject(i)
                LogEvent(
                    id = e.optLong("id", 0),
                    timestamp = e.optString("timestamp", ""),
                    level = e.optString("level", "info"),
                    kind = e.optString("kind", ""),
                    message = e.optString("message", ""),
                    language = e.optString("language", ""),
                    durationMs = e.optLong("duration_ms", 0),
                    exitCode = e.optInt("exit_code", 0),
                    timedOut = e.optBoolean("timed_out", false)
                )
            }.reversed()
        } catch (_: Exception) {
            emptyList()
        }
    }
}
