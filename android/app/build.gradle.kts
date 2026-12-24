import java.io.File

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")
}

// Read optional gitignored ../.env (at repo root) ONLY for local debug builds.
// Release builds and CI builds NEVER embed local .env API keys into the APK.
fun loadRepoDotEnv(): Map<String, String> {
    if (System.getenv("CI").equals("true", ignoreCase = true)) return emptyMap()
    val map = mutableMapOf<String, String>()
    val envFile = File(rootProject.projectDir.parentFile, ".env")
    if (!envFile.exists()) return map
    envFile.readLines().forEach { raw ->
        val line = raw.trim()
        if (line.isEmpty() || line.startsWith("#")) return@forEach
        val idx = line.indexOf('=')
        if (idx <= 0) return@forEach
        val k = line.substring(0, idx).trim()
        val v = line.substring(idx + 1).trim().trim('"', '\'')
        if (k.isNotEmpty()) map[k] = v
    }
    return map
}

fun quoteForBuildConfig(v: String?): String {
    val safe = (v ?: "").replace("\\", "\\\\").replace("\"", "\\\"")
    return "\"$safe\""
}

val repoEnv = loadRepoDotEnv()
val releaseKeystorePath = System.getenv("ANDROID_KEYSTORE_PATH") ?: ""
val hasReleaseSigning = releaseKeystorePath.isNotBlank() && File(releaseKeystorePath).exists()

val propVersionName = (project.findProperty("versionName") as String?)?.trim()?.takeIf { it.isNotEmpty() }
val propVersionCode = (project.findProperty("versionCode") as String?)?.trim()?.toIntOrNull()

android {
    namespace = "dev.pocketrunner"
    compileSdk = 36

    defaultConfig {
        applicationId = "dev.pocketrunner"
        minSdk = 26
        targetSdk = 36
        versionCode = propVersionCode ?: 5
        versionName = propVersionName ?: "1.3.1"

        // Safe empty defaults so release builds never leak local .env secrets
        buildConfigField("String", "DEFAULT_SEARCH_PROVIDER", "\"\"")
        buildConfigField("String", "DEFAULT_TAVILY_API_KEY", "\"\"")
        buildConfigField("String", "DEFAULT_SERPER_API_KEY", "\"\"")
        buildConfigField("String", "DEFAULT_BRAVE_API_KEY", "\"\"")
        buildConfigField("String", "DEFAULT_SEARXNG_URL", "\"\"")

        ndk {
            abiFilters += listOf("arm64-v8a")
        }
    }

    signingConfigs {
        if (hasReleaseSigning) {
            create("release") {
                storeFile = File(releaseKeystorePath)
                storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD") ?: ""
                keyAlias = System.getenv("ANDROID_KEY_ALIAS") ?: ""
                keyPassword = System.getenv("ANDROID_KEY_PASSWORD") ?: ""
            }
        }
    }

    buildTypes {
        debug {
            // Local developer convenience only (skipped when CI=true)
            buildConfigField("String", "DEFAULT_SEARCH_PROVIDER", quoteForBuildConfig(repoEnv["SEARCH_PROVIDER"]))
            buildConfigField("String", "DEFAULT_TAVILY_API_KEY", quoteForBuildConfig(repoEnv["TAVILY_API_KEY"]))
            buildConfigField("String", "DEFAULT_SERPER_API_KEY", quoteForBuildConfig(repoEnv["SERPER_API_KEY"]))
            buildConfigField("String", "DEFAULT_BRAVE_API_KEY", quoteForBuildConfig(repoEnv["BRAVE_API_KEY"]))
            buildConfigField("String", "DEFAULT_SEARXNG_URL", quoteForBuildConfig(repoEnv["SEARXNG_URL"]))
        }
        release {
            isMinifyEnabled = false
            if (hasReleaseSigning) {
                signingConfig = signingConfigs.getByName("release")
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    packaging {
        jniLibs {
            useLegacyPackaging = true
        }
    }
}

dependencies {
    val composeBom = platform("androidx.compose:compose-bom:2025.03.00")
    implementation(composeBom)

    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.lifecycle:lifecycle-runtime-ktx:2.8.7")
    implementation("androidx.activity:activity-compose:1.10.1")
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.ui:ui-tooling-preview")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.material:material-icons-extended")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.9.0")
}
