package dev.pocketrunner.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import dev.pocketrunner.BuildConfig
import dev.pocketrunner.R
import dev.pocketrunner.ui.MainActivity
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.io.File
import java.net.Inet4Address
import java.net.NetworkInterface
import java.security.SecureRandom

data class ServerState(
    val running: Boolean = false,
    val host: String = "0.0.0.0",
    val port: Int = 8090,
    val lanEnabled: Boolean = true,
    val authEnabled: Boolean = true,
    val lanIp: String = "127.0.0.1",
    val token: String = "",
    val lastError: String? = null
)

class RunnerForegroundService : Service() {

    companion object {
        private const val TAG = "PocketRunnerSvc"
        private const val CHANNEL_ID = "pocket_runner_server"
        private const val NOTIF_ID = 1001

        const val ACTION_START = "dev.pocketrunner.ACTION_START"
        const val ACTION_STOP = "dev.pocketrunner.ACTION_STOP"
        const val ACTION_RESTART = "dev.pocketrunner.ACTION_RESTART"
        const val ACTION_REGENERATE_TOKEN = "dev.pocketrunner.ACTION_REGENERATE_TOKEN"

        const val EXTRA_PORT = "port"
        const val EXTRA_LAN_ENABLED = "lan_enabled"
        const val EXTRA_AUTH_ENABLED = "auth_enabled"

        private const val PREFS = "pocket_runner_prefs"
        private const val KEY_PREFS_VER = "prefs_ver"
        private const val KEY_PORT = "port"
        private const val KEY_LAN = "lan_enabled"
        private const val KEY_AUTH = "auth_enabled"

        private val _state = MutableStateFlow(ServerState())
        val state: StateFlow<ServerState> = _state.asStateFlow()

        fun start(context: Context, port: Int? = null, lanEnabled: Boolean? = null, authEnabled: Boolean? = null) {
            val intent = Intent(context, RunnerForegroundService::class.java).apply {
                action = ACTION_START
                if (port != null) putExtra(EXTRA_PORT, port)
                if (lanEnabled != null) putExtra(EXTRA_LAN_ENABLED, lanEnabled)
                if (authEnabled != null) putExtra(EXTRA_AUTH_ENABLED, authEnabled)
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun restart(context: Context, port: Int, lanEnabled: Boolean, authEnabled: Boolean) {
            val intent = Intent(context, RunnerForegroundService::class.java).apply {
                action = ACTION_RESTART
                putExtra(EXTRA_PORT, port)
                putExtra(EXTRA_LAN_ENABLED, lanEnabled)
                putExtra(EXTRA_AUTH_ENABLED, authEnabled)
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun stop(context: Context) {
            val intent = Intent(context, RunnerForegroundService::class.java).apply {
                action = ACTION_STOP
            }
            context.startService(intent)
        }

        fun regenerateToken(context: Context) {
            val intent = Intent(context, RunnerForegroundService::class.java).apply {
                action = ACTION_REGENERATE_TOKEN
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun detectLanIp(): String {
            return try {
                var fallbackPrivate: String? = null
                val ifaces = NetworkInterface.getNetworkInterfaces()
                while (ifaces.hasMoreElements()) {
                    val iface = ifaces.nextElement()
                    if (!iface.isUp || iface.isLoopback) continue
                    val name = iface.name.lowercase()
                    val addrs = iface.inetAddresses
                    while (addrs.hasMoreElements()) {
                        val addr = addrs.nextElement()
                        if (addr is Inet4Address && !addr.isLoopbackAddress) {
                            val ip = addr.hostAddress ?: continue
                            // Prefer Wi-Fi (wlan*) and 192.168.x.x LAN addresses first
                            if (name.startsWith("wlan") || ip.startsWith("192.168.")) {
                                return ip
                            }
                            if (fallbackPrivate == null && (ip.startsWith("10.") || ip.startsWith("172."))) {
                                fallbackPrivate = ip
                            }
                        }
                    }
                }
                fallbackPrivate ?: "127.0.0.1"
            } catch (_: Exception) {
                "127.0.0.1"
            }
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var processJob: Job? = null
    @Volatile
    private var daemonProcess: Process? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        createNotificationChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val prefs = getSharedPreferences(PREFS, MODE_PRIVATE)
        // Migrate v1 installs (which defaulted to loopback) to v2 LAN-by-default with Bearer auth
        if (prefs.getInt(KEY_PREFS_VER, 1) < 2) {
            prefs.edit()
                .putInt(KEY_PREFS_VER, 2)
                .putBoolean(KEY_LAN, true)
                .putBoolean(KEY_AUTH, true)
                .apply()
        }

        val savedPort = prefs.getInt(KEY_PORT, 8090)
        val savedLan = prefs.getBoolean(KEY_LAN, true)
        val savedAuth = prefs.getBoolean(KEY_AUTH, true)

        val port = intent?.getIntExtra(EXTRA_PORT, savedPort) ?: savedPort
        val lan = intent?.getBooleanExtra(EXTRA_LAN_ENABLED, savedLan) ?: savedLan
        val auth = intent?.getBooleanExtra(EXTRA_AUTH_ENABLED, savedAuth) ?: savedAuth

        when (intent?.action) {
            ACTION_STOP -> {
                stopDaemon()
                stopForeground(STOP_FOREGROUND_REMOVE)
                stopSelf()
                return START_NOT_STICKY
            }
            ACTION_REGENERATE_TOKEN -> {
                val dataDir = File(filesDir, "mcpd").apply { mkdirs() }
                val newTok = generateToken(File(dataDir, "token"))
                val wasRunning = _state.value.running
                _state.value = _state.value.copy(token = newTok)
                if (wasRunning) {
                    startDaemon(port, lan, auth, forceRestart = true)
                }
                return START_STICKY
            }
            ACTION_RESTART -> {
                prefs.edit().putInt(KEY_PORT, port).putBoolean(KEY_LAN, lan).putBoolean(KEY_AUTH, auth).apply()
                startDaemon(port, lan, auth, forceRestart = true)
                return START_STICKY
            }
            else -> {
                prefs.edit().putInt(KEY_PORT, port).putBoolean(KEY_LAN, lan).putBoolean(KEY_AUTH, auth).apply()
                startDaemon(port, lan, auth, forceRestart = false)
                return START_STICKY
            }
        }
    }

    private fun startDaemon(port: Int, lanEnabled: Boolean, authEnabled: Boolean, forceRestart: Boolean) {
        if (!forceRestart && daemonProcess?.isAlive == true) {
            return
        }
        stopDaemon()

        val host = if (lanEnabled) "0.0.0.0" else "127.0.0.1"
        val lanIp = detectLanIp()
        val dataDir = File(filesDir, "mcpd").apply { mkdirs() }
        val token = loadOrCreateToken(File(dataDir, "token"))
        val binary = File(applicationInfo.nativeLibraryDir, "libmcpd.so")

        startInForeground(buildNotification("Starting on $host:$port..."))

        if (!binary.exists()) {
            val err = "Missing libmcpd.so in ${applicationInfo.nativeLibraryDir}"
            Log.e(TAG, err)
            _state.value = ServerState(
                running = false,
                host = host,
                port = port,
                lanEnabled = lanEnabled,
                authEnabled = authEnabled,
                lanIp = lanIp,
                token = token,
                lastError = err
            )
            return
        }

        val dns = detectActiveDns()

        _state.value = ServerState(
            running = true,
            host = host,
            port = port,
            lanEnabled = lanEnabled,
            authEnabled = authEnabled,
            lanIp = lanIp,
            token = token,
            lastError = null
        )

        val displayUrl = if (lanEnabled) "http://$lanIp:$port" else "http://127.0.0.1:$port"
        updateNotification("Running on $displayUrl")

        processJob = scope.launch {
            while (isActive) {
                try {
                    val cmd = mutableListOf(
                        binary.absolutePath,
                        "-host", host,
                        "-port", port.toString(),
                        "-data-dir", dataDir.absolutePath,
                        "-token", token,
                        "-auth=$authEnabled"
                    )
                    if (dns != null) {
                        cmd.add("-dns")
                        cmd.add(dns)
                    }
                    Log.i(TAG, "Starting mcpd: $host:$port (lanIp=$lanIp, auth=$authEnabled, dns=$dns)")
                    val tmpDir = File(dataDir, "tmp").apply { mkdirs() }
                    val pb = ProcessBuilder(cmd)
                        .directory(dataDir)
                        .redirectErrorStream(true)
                    pb.environment()["TMPDIR"] = tmpDir.absolutePath
                    pb.environment()["SSL_CERT_DIR"] = "/apex/com.android.conscrypt/cacerts:/system/etc/security/cacerts"
                    if (BuildConfig.DEFAULT_SEARCH_PROVIDER.isNotBlank()) {
                        pb.environment()["SEARCH_PROVIDER"] = BuildConfig.DEFAULT_SEARCH_PROVIDER
                    }
                    if (BuildConfig.DEFAULT_TAVILY_API_KEY.isNotBlank()) {
                        pb.environment()["TAVILY_API_KEY"] = BuildConfig.DEFAULT_TAVILY_API_KEY
                    }
                    if (BuildConfig.DEFAULT_SERPER_API_KEY.isNotBlank()) {
                        pb.environment()["SERPER_API_KEY"] = BuildConfig.DEFAULT_SERPER_API_KEY
                    }
                    if (BuildConfig.DEFAULT_BRAVE_API_KEY.isNotBlank()) {
                        pb.environment()["BRAVE_API_KEY"] = BuildConfig.DEFAULT_BRAVE_API_KEY
                    }
                    if (BuildConfig.DEFAULT_SEARXNG_URL.isNotBlank()) {
                        pb.environment()["SEARXNG_URL"] = BuildConfig.DEFAULT_SEARXNG_URL
                    }
                    val proc = pb.start()
                    daemonProcess = proc

                    proc.inputStream.bufferedReader().useLines { lines ->
                        lines.forEach { line ->
                            Log.d(TAG, "[mcpd] $line")
                        }
                    }
                    val exitCode = proc.waitFor()
                    Log.w(TAG, "mcpd exited with code $exitCode")
                    if (!isActive) break
                    delay(1500)
                } catch (e: Exception) {
                    if (!isActive) break
                    Log.e(TAG, "mcpd error: ${e.message}", e)
                    _state.value = _state.value.copy(lastError = e.message)
                    delay(2000)
                }
            }
        }
    }

    private fun stopDaemon() {
        processJob?.cancel()
        processJob = null
        try {
            daemonProcess?.destroy()
            daemonProcess?.destroyForcibly()
        } catch (_: Exception) {
        }
        daemonProcess = null
        _state.value = _state.value.copy(running = false)
    }

    override fun onDestroy() {
        stopDaemon()
        scope.cancel()
        super.onDestroy()
    }

    override fun onTimeout(startId: Int, fgsType: Int) {
        Log.w(TAG, "Foreground service timeout reached (startId=$startId, fgsType=$fgsType); stopping cleanly")
        stopDaemon()
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun detectActiveDns(): String? {
        return try {
            val cm = getSystemService(ConnectivityManager::class.java)
            val link = cm?.getLinkProperties(cm.activeNetwork)
            val dns = link?.dnsServers?.firstOrNull { it is Inet4Address }?.hostAddress
                ?: link?.dnsServers?.firstOrNull()?.hostAddress
            dns ?: "1.1.1.1"
        } catch (_: Exception) {
            "1.1.1.1"
        }
    }

    private fun loadOrCreateToken(file: File): String {
        if (file.exists()) {
            val existing = file.readText().trim()
            if (existing.length >= 16) return existing
        }
        return generateToken(file)
    }

    private fun generateToken(file: File): String {
        val bytes = ByteArray(24)
        SecureRandom().nextBytes(bytes)
        val hex = bytes.joinToString("") { "%02x".format(it) }
        file.writeText("$hex\n")
        return hex
    }

    private fun createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(NotificationManager::class.java)
            val ch = NotificationChannel(
                CHANNEL_ID,
                "Pocket Runner Server",
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = "Runs the sandboxed online compiler & MCP server"
            }
            nm.createNotificationChannel(ch)
        }
    }

    private fun buildNotification(text: String): Notification {
        val openIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )
        val stopIntent = PendingIntent.getService(
            this,
            1,
            Intent(this, RunnerForegroundService::class.java).apply { action = ACTION_STOP },
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle("Pocket Runner")
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_stat_pocket_runner)
            .setOngoing(true)
            .setContentIntent(openIntent)
            .addAction(android.R.drawable.ic_media_pause, "Stop", stopIntent)
            .build()
    }

    private fun startInForeground(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(NOTIF_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            startForeground(NOTIF_ID, notification)
        }
    }

    private fun updateNotification(text: String) {
        val nm = getSystemService(NotificationManager::class.java)
        nm.notify(NOTIF_ID, buildNotification(text))
    }
}
