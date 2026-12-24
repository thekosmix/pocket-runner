package dev.pocketrunner.ui

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.os.Build
import android.os.Bundle
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.List
import androidx.compose.material.icons.filled.Code
import androidx.compose.material.icons.filled.ContentCopy
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.Download
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Stop
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.pocketrunner.data.*
import dev.pocketrunner.service.RunnerForegroundService
import dev.pocketrunner.service.ServerState
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {

    private val notifPermLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { /* optional notification permission */ }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            notifPermLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
        // Auto-start daemon on app launch for instant localhost readiness
        if (!RunnerForegroundService.state.value.running) {
            RunnerForegroundService.start(this)
        }
        setContent {
            MaterialTheme(colorScheme = darkColorScheme()) {
                PocketRunnerApp()
            }
        }
    }
}

private enum class Tab(val label: String) {
    SERVER("Server"),
    PLAYGROUND("Playground"),
    PACKS("Packs"),
    LOGS("Logs")
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PocketRunnerApp() {
    val context = LocalContext.current
    val serverState by RunnerForegroundService.state.collectAsState()
    var selectedTab by remember { mutableStateOf(Tab.SERVER) }
    var health by remember { mutableStateOf<HealthInfo?>(null) }
    var packs by remember { mutableStateOf<List<PackInfo>>(emptyList()) }
    var logs by remember { mutableStateOf<List<LogEvent>>(emptyList()) }

    val client = remember {
        McpdClient(
            portProvider = { RunnerForegroundService.state.value.port },
            tokenProvider = { RunnerForegroundService.state.value.token }
        )
    }

    LaunchedEffect(serverState.running, serverState.port, selectedTab) {
        while (true) {
            if (serverState.running) {
                health = client.health()
                if (selectedTab == Tab.PACKS) {
                    packs = client.listPacks()
                }
                if (selectedTab == Tab.LOGS) {
                    logs = client.listLogs()
                }
            } else {
                health = null
            }
            delay(if (selectedTab == Tab.PACKS || selectedTab == Tab.LOGS) 1200 else 2500)
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = {
                    Column {
                        Text("Pocket Runner", fontWeight = FontWeight.Bold)
                        val displayAddr = if (serverState.lanEnabled) "${serverState.lanIp}:${serverState.port}" else "127.0.0.1:${serverState.port}"
                        Text(
                            if (health != null) "Online • http://$displayAddr" else if (serverState.running) "Starting..." else "Stopped",
                            style = MaterialTheme.typography.labelSmall,
                            color = if (health != null) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                }
            )
        },
        bottomBar = {
            NavigationBar {
                NavigationBarItem(
                    selected = selectedTab == Tab.SERVER,
                    onClick = { selectedTab = Tab.SERVER },
                    icon = { Icon(Icons.Default.Settings, contentDescription = "Server") },
                    label = { Text("Server") }
                )
                NavigationBarItem(
                    selected = selectedTab == Tab.PLAYGROUND,
                    onClick = { selectedTab = Tab.PLAYGROUND },
                    icon = { Icon(Icons.Default.Code, contentDescription = "Playground") },
                    label = { Text("Playground") }
                )
                NavigationBarItem(
                    selected = selectedTab == Tab.PACKS,
                    onClick = { selectedTab = Tab.PACKS },
                    icon = { Icon(Icons.Default.Download, contentDescription = "Packs") },
                    label = { Text("Packs") }
                )
                NavigationBarItem(
                    selected = selectedTab == Tab.LOGS,
                    onClick = { selectedTab = Tab.LOGS },
                    icon = { Icon(Icons.AutoMirrored.Filled.List, contentDescription = "Logs") },
                    label = { Text("Logs") }
                )
            }
        }
    ) { padding ->
        Box(modifier = Modifier.padding(padding).fillMaxSize()) {
            when (selectedTab) {
                Tab.SERVER -> ServerTab(context, serverState, health, client) { health = it }
                Tab.PLAYGROUND -> PlaygroundTab(health, client)
                Tab.PACKS -> PacksTab(packs, client) { packs = it }
                Tab.LOGS -> LogsTab(logs)
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ServerTab(
    context: Context,
    state: ServerState,
    health: HealthInfo?,
    client: McpdClient,
    onHealthUpdated: (HealthInfo?) -> Unit
) {
    val scope = rememberCoroutineScope()
    var portText by remember(state.port) { mutableStateOf(state.port.toString()) }
    var revealToken by remember { mutableStateOf(false) }
    var searchProvider by remember { mutableStateOf("auto") }
    var searxngUrl by remember { mutableStateOf("") }
    var searchApiKey by remember { mutableStateOf("") }
    var hasSavedApiKey by remember { mutableStateOf(false) }

    LaunchedEffect(health != null) {
        if (health != null) {
            client.getSearchConfig()?.let { sc ->
                searchProvider = sc.provider
                searxngUrl = sc.searxngUrl
                hasSavedApiKey = sc.hasApiKey
            }
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        // Status & Start/Stop Card
        ElevatedCard(modifier = Modifier.fillMaxWidth()) {
            Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column {
                        Text(
                            if (health != null) "Server Running" else if (state.running) "Starting Daemon..." else "Server Stopped",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.Bold
                        )
                        val endpoint = if (state.lanEnabled) "http://${state.lanIp}:${state.port}" else "http://127.0.0.1:${state.port}"
                        Text(endpoint, fontFamily = FontFamily.Monospace, fontSize = 13.sp)
                    }
                    Button(
                        onClick = {
                            if (state.running) {
                                RunnerForegroundService.stop(context)
                            } else {
                                val p = portText.toIntOrNull()?.coerceIn(1024, 65535) ?: 8090
                                RunnerForegroundService.start(context, port = p, lanEnabled = state.lanEnabled, authEnabled = state.authEnabled)
                            }
                        },
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (state.running) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.primary
                        )
                    ) {
                        Icon(if (state.running) Icons.Default.Stop else Icons.Default.PlayArrow, null)
                        Spacer(Modifier.width(6.dp))
                        Text(if (state.running) "Stop" else "Start")
                    }
                }

                if (health != null) {
                    Text(
                        "Languages: ${health.languages.joinToString(", ")}  •  Active runs: ${health.activeRuns}  •  Uptime: ${health.uptimeSec}s",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }
                if (state.lastError != null) {
                    Text(state.lastError, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                }
            }
        }

        // Network & Auth Card
        ElevatedCard(modifier = Modifier.fillMaxWidth()) {
            Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Text("Network & Auth", style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text("Bind LAN (0.0.0.0)")
                        Text(
                            if (state.lanEnabled) "Accessible at http://${state.lanIp}:${state.port}" else "Loopback only (127.0.0.1)",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                    Switch(
                        checked = state.lanEnabled,
                        onCheckedChange = { enabled ->
                            val p = portText.toIntOrNull()?.coerceIn(1024, 65535) ?: 8090
                            RunnerForegroundService.restart(context, port = p, lanEnabled = enabled, authEnabled = state.authEnabled)
                        }
                    )
                }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text("Require Bearer Token on LAN")
                        Text(
                            if (state.authEnabled) "LAN clients must send Authorization: Bearer" else "Open on LAN (trusted home Wi-Fi only)",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                    Switch(
                        checked = state.authEnabled,
                        onCheckedChange = { enabled ->
                            val p = portText.toIntOrNull()?.coerceIn(1024, 65535) ?: 8090
                            RunnerForegroundService.restart(context, port = p, lanEnabled = state.lanEnabled, authEnabled = enabled)
                        }
                    )
                }
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(
                        value = portText,
                        onValueChange = { portText = it.filter { c -> c.isDigit() } },
                        label = { Text("Port") },
                        singleLine = true,
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                        modifier = Modifier.weight(1f)
                    )
                    FilledTonalButton(onClick = {
                        val p = portText.toIntOrNull()?.coerceIn(1024, 65535) ?: 8090
                        RunnerForegroundService.restart(context, port = p, lanEnabled = state.lanEnabled, authEnabled = state.authEnabled)
                    }) {
                        Text("Apply")
                    }
                }
            }
        }

        // Bearer Token & MCP Config Card
        ElevatedCard(modifier = Modifier.fillMaxWidth()) {
            Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Text("Auth & MCP Connection", style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
                val shownTok = if (revealToken) state.token else "•".repeat(state.token.length.coerceAtMost(24))
                Text(shownTok.ifEmpty { "(not initialized)" }, fontFamily = FontFamily.Monospace, fontSize = 12.sp)
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedButton(onClick = { revealToken = !revealToken }) {
                        Text(if (revealToken) "Hide" else "Reveal")
                    }
                    OutlinedButton(onClick = {
                        copyText(context, "Bearer Token", state.token)
                    }) {
                        Icon(Icons.Default.ContentCopy, null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(4.dp))
                        Text("Token")
                    }
                    OutlinedButton(onClick = {
                        RunnerForegroundService.regenerateToken(context)
                    }) {
                        Icon(Icons.Default.Refresh, null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(4.dp))
                        Text("Rotate")
                    }
                }
                Button(
                    modifier = Modifier.fillMaxWidth(),
                    onClick = {
                        val host = if (state.lanEnabled) state.lanIp else "127.0.0.1"
                        val headersBlock = if (state.authEnabled) {
                            """
                                  "headers": {
                                    "Authorization": "Bearer ${state.token}"
                                  }"""
                        } else {
                            """
                                  "headers": {}"""
                        }
                        val snippet = """
                            {
                              "mcpServers": {
                                "pocket-runner": {
                                  "transport": "http",
                                  "url": "http://$host:${state.port}/mcp",
                            $headersBlock
                                }
                              }
                            }
                        """.trimIndent()
                        copyText(context, "MCP JSON", snippet)
                    }
                ) {
                    Icon(Icons.Default.ContentCopy, null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.width(8.dp))
                    Text("Copy OlliteRT-WebUI MCP JSON")
                }
            }
        }

        // Built-in MCP Tools Toggles Card
        if (health != null) {
            ElevatedCard(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text("Built-in MCP Tools (/mcp)", style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
                    ToolToggleRow("code_compiler (Go/JS/C/SQL/jq/Py/PHP/Ruby)", health.codeCompilerEnabled) { v ->
                        scope.launch {
                            client.updateTools(v, health.runWasmEnabled, health.searchEnabled, health.fetchUrlContentEnabled)
                            onHealthUpdated(client.health())
                        }
                    }
                    ToolToggleRow("run_wasm (raw WASI binaries, off by default)", health.runWasmEnabled) { v ->
                        scope.launch {
                            client.updateTools(health.codeCompilerEnabled, v, health.searchEnabled, health.fetchUrlContentEnabled)
                            onHealthUpdated(client.health())
                        }
                    }
                    ToolToggleRow("search (Web search)", health.searchEnabled) { v ->
                        scope.launch {
                            client.updateTools(health.codeCompilerEnabled, health.runWasmEnabled, v, health.fetchUrlContentEnabled)
                            onHealthUpdated(client.health())
                        }
                    }
                    ToolToggleRow("fetch_url_content (SSRF-guarded)", health.fetchUrlContentEnabled) { v ->
                        scope.launch {
                            client.updateTools(health.codeCompilerEnabled, health.runWasmEnabled, health.searchEnabled, v)
                            onHealthUpdated(client.health())
                        }
                    }
                }
            }

            // Search Provider Card
            ElevatedCard(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("Search Provider (MCP search)", style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
                    Text(
                        "Pick Tavily (1,000/mo free, includes summary + /extract fallback on 403), Serper (2,500 free Google queries), Brave, or SearXNG for full web search.",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalArrangement = Arrangement.spacedBy(4.dp)
                    ) {
                        listOf(
                            "auto" to "Auto",
                            "tavily" to "Tavily",
                            "serper" to "Serper",
                            "brave" to "Brave",
                            "searxng" to "SearXNG"
                        ).forEach { (id, label) ->
                            FilterChip(
                                selected = searchProvider == id,
                                onClick = { searchProvider = id },
                                label = { Text(label, fontSize = 12.sp) }
                            )
                        }
                    }
                    if (searchProvider == "searxng") {
                        OutlinedTextField(
                            value = searxngUrl,
                            onValueChange = { searxngUrl = it },
                            label = { Text("SearXNG Base URL (e.g. http://192.168.1.10:8888)") },
                            singleLine = true,
                            modifier = Modifier.fillMaxWidth()
                        )
                    }
                    if (searchProvider == "brave" || searchProvider == "tavily" || searchProvider == "serper") {
                        OutlinedTextField(
                            value = searchApiKey,
                            onValueChange = { searchApiKey = it },
                            label = { Text(if (hasSavedApiKey) "API Key (saved — enter to replace)" else "API Key") },
                            singleLine = true,
                            modifier = Modifier.fillMaxWidth()
                        )
                    }
                    FilledTonalButton(
                        onClick = {
                            scope.launch {
                                val updated = client.updateSearchConfig(searchProvider, searxngUrl, searchApiKey)
                                if (updated != null) {
                                    searchProvider = updated.provider
                                    searxngUrl = updated.searxngUrl
                                    hasSavedApiKey = updated.hasApiKey
                                    searchApiKey = ""
                                    Toast.makeText(context, "Search provider set to ${updated.provider}", Toast.LENGTH_SHORT).show()
                                }
                            }
                        }
                    ) {
                        Text("Save Search Provider")
                    }
                }
            }
        }
    }
}

@Composable
private fun ToolToggleRow(label: String, checked: Boolean, onCheckedChange: (Boolean) -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically
    ) {
        Text(label, style = MaterialTheme.typography.bodyMedium)
        Switch(checked = checked, onCheckedChange = onCheckedChange)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun PlaygroundTab(health: HealthInfo?, client: McpdClient) {
    val scope = rememberCoroutineScope()
    var language by remember { mutableStateOf("go") }
    var code by remember {
        mutableStateOf(
            """package main
import "fmt"
func main() {
    var name string
    fmt.Scan(&name)
    if name == "" { name = "World" }
    fmt.Printf("Hello from Android Go sandbox, %s!\n", name)
}"""
        )
    }
    var stdin by remember { mutableStateOf("Pixel") }
    var timeoutMs by remember { mutableStateOf(8000) }
    var running by remember { mutableStateOf(false) }
    var result by remember { mutableStateOf<RunResult?>(null) }
    var errMsg by remember { mutableStateOf<String?>(null) }

    val presets = remember {
        listOf(
            Triple("go", "Go", Pair("""package main
import "fmt"
func main() {
    var name string
    fmt.Scan(&name)
    if name == "" { name = "World" }
    fmt.Printf("Hello from Android Go sandbox, %s!\n", name)
}""", "Pixel")),
            Triple("js", "JS", Pair("""const name = readInput().trim() || "World";
const nums = [-2, 1, -3, 4, -1, 2, 1, -5, 4];
let best = nums[0], cur = nums[0];
for (let i = 1; i < nums.length; i++) {
  cur = Math.max(nums[i], cur + nums[i]);
  best = Math.max(best, cur);
}
console.log(`Hello ${'$'}{name}! Max subarray sum = ${'$'}{best}`);""", "Pixel")),
            Triple("c", "C", Pair("""#include <stdio.h>
int main() {
    int n = 10, sum = 0;
    for (int i = 1; i <= n; i++) sum += i * i;
    printf("Sum of squares 1..%d = %d\n", n, sum);
    return 0;
}""", "")),
            Triple("sql", "SQL", Pair("""CREATE TABLE scores (name TEXT, pts INT);
INSERT INTO scores VALUES ('Ada', 98), ('Linus', 95), ('Grace', 99);
SELECT name, pts, RANK() OVER (ORDER BY pts DESC) AS rnk FROM scores;""", "")),
            Triple("jq", "jq", Pair(""".items | map(select(.qty > 1) | {name, total: (.qty * .price)})""", """{"items":[{"name":"apple","qty":3,"price":2},{"name":"pen","qty":1,"price":5},{"name":"book","qty":2,"price":12}]}""")),
            Triple("py", "Python", Pair("""import math, sys
name = sys.stdin.read().strip() or "World"
print(f"Hello from Python WASI, {name}! sqrt(144)={math.isqrt(144)}")""", "Pixel")),
            Triple("php", "PHP", Pair("""<?php
${'$'}nums = [3, 1, 4, 1, 5, 9];
echo "PHP " . PHP_VERSION . " sum=" . array_sum(${'$'}nums) . "\n";""", "")),
            Triple("ruby", "Ruby", Pair("""name = (STDIN.read || "").strip
name = "World" if name.empty?
puts "Hello from Ruby #{RUBY_VERSION}, #{name}! sum=#{(1..10).sum}" """, "Pixel"))
        )
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(6.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp)
        ) {
            presets.forEach { (id, label, sample) ->
                FilterChip(
                    selected = language == id,
                    onClick = {
                        language = id
                        code = sample.first
                        stdin = sample.second
                    },
                    label = { Text(label, fontSize = 12.sp) }
                )
            }
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.End,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Button(
                enabled = !running && health != null,
                onClick = {
                    running = true
                    errMsg = null
                    scope.launch {
                        try {
                            result = client.runCode(language, code, stdin, timeoutMs)
                        } catch (e: Exception) {
                            errMsg = e.message ?: "Run failed"
                        } finally {
                            running = false
                        }
                    }
                }
            ) {
                Icon(Icons.Default.PlayArrow, null)
                Spacer(Modifier.width(4.dp))
                Text(if (running) "Running..." else "Run")
            }
        }

        OutlinedTextField(
            value = code,
            onValueChange = { code = it },
            label = { Text("Source Code (strict sandbox: no local files, no network)") },
            textStyle = LocalTextStyle.current.copy(fontFamily = FontFamily.Monospace, fontSize = 13.sp),
            minLines = 8,
            maxLines = 16,
            modifier = Modifier.fillMaxWidth()
        )

        OutlinedTextField(
            value = stdin,
            onValueChange = { stdin = it },
            label = { Text("Stdin (optional)") },
            textStyle = LocalTextStyle.current.copy(fontFamily = FontFamily.Monospace, fontSize = 13.sp),
            minLines = 2,
            maxLines = 4,
            modifier = Modifier.fillMaxWidth()
        )

        if (errMsg != null) {
            Text(errMsg!!, color = MaterialTheme.colorScheme.error)
        }

        result?.let { r ->
            ElevatedCard(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        Text(
                            "Exit: ${r.exitCode}",
                            fontWeight = FontWeight.Bold,
                            color = if (r.exitCode == 0) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.error
                        )
                        Text("${r.durationMs} ms", color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (r.timedOut) Text("TIMED OUT", color = MaterialTheme.colorScheme.error, fontWeight = FontWeight.Bold)
                        if (r.truncated) Text("TRUNCATED", color = MaterialTheme.colorScheme.tertiary)
                    }
                    HorizontalDivider()
                    Text(
                        r.output.ifBlank { "(no output)" },
                        fontFamily = FontFamily.Monospace,
                        fontSize = 13.sp,
                        modifier = Modifier
                            .fillMaxWidth()
                            .background(MaterialTheme.colorScheme.surfaceVariant)
                            .padding(10.dp)
                    )
                }
            }
        }
    }
}

@Composable
private fun PacksTab(packs: List<PackInfo>, client: McpdClient, onRefresh: (List<PackInfo>) -> Unit) {
    val scope = rememberCoroutineScope()
    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        item {
            Text(
                "Verified On-Demand Runtime Packs",
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.Bold
            )
            Text(
                "Packs are verified via SHA-256 and run inside the WASI sandbox with zero host file or network access.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant
            )
        }
        items(packs, key = { it.id }) { pack ->
            ElevatedCard(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(pack.name, fontWeight = FontWeight.Bold)
                            Text(
                                "v${pack.version} • ${"%.1f".format(pack.sizeBytes / (1024.0 * 1024.0))} MB • ${pack.state}",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant
                            )
                        }
                        when (pack.state) {
                            "installed" -> OutlinedButton(onClick = {
                                scope.launch {
                                    client.deletePack(pack.id)
                                    onRefresh(client.listPacks())
                                }
                            }) {
                                Icon(Icons.Default.Delete, null, modifier = Modifier.size(16.dp))
                                Spacer(Modifier.width(4.dp))
                                Text("Remove")
                            }
                            "downloading", "verifying" -> CircularProgressIndicator(modifier = Modifier.size(24.dp))
                            else -> Button(onClick = {
                                scope.launch {
                                    client.installPack(pack.id)
                                    onRefresh(client.listPacks())
                                }
                            }) {
                                Icon(Icons.Default.Download, null, modifier = Modifier.size(16.dp))
                                Spacer(Modifier.width(4.dp))
                                Text("Install")
                            }
                        }
                    }
                    if (pack.state == "downloading" && pack.sizeBytes > 0) {
                        val progress = (pack.bytesDownloaded.toFloat() / pack.sizeBytes.toFloat()).coerceIn(0f, 1f)
                        LinearProgressIndicator(progress = { progress }, modifier = Modifier.fillMaxWidth())
                    }
                    if (pack.error.isNotBlank()) {
                        Text(pack.error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
        }
    }
}

@Composable
private fun LogsTab(logs: List<LogEvent>) {
    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp)
    ) {
        if (logs.isEmpty()) {
            item {
                Text("No events yet.", modifier = Modifier.padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        items(logs, key = { it.id }) { ev ->
            ElevatedCard(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(
                            ev.kind.uppercase(),
                            fontWeight = FontWeight.Bold,
                            fontSize = 11.sp,
                            color = MaterialTheme.colorScheme.primary
                        )
                        if (ev.language.isNotBlank()) {
                            Text(ev.language, fontSize = 11.sp, fontFamily = FontFamily.Monospace)
                        }
                        Spacer(Modifier.weight(1f))
                        Text(ev.timestamp.takeLast(9), fontSize = 11.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    Text(ev.message, fontFamily = FontFamily.Monospace, fontSize = 12.sp)
                }
            }
        }
    }
}

private fun copyText(context: Context, label: String, text: String) {
    val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
    cm.setPrimaryClip(ClipData.newPlainText(label, text))
    Toast.makeText(context, "Copied $label", Toast.LENGTH_SHORT).show()
}
