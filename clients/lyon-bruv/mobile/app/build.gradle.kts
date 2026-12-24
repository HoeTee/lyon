plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

val appVersionName = (project.findProperty("LYON_VERSION_NAME") as String?)
    ?.trim()
    ?.removePrefix("v")
    ?.ifEmpty { null }
    ?: "0.2.0"

val appVersionCode = (project.findProperty("LYON_VERSION_CODE") as String?)
    ?.toIntOrNull()
    ?: 2

val defaultServerUrl = (project.findProperty("LYON_SERVER_URL") as String?)
    ?.trim()
    ?.ifEmpty { null }
    ?: "https://king-ly-u-1.tailcb461f.ts.net:8443/"

android {
    namespace = "com.lyonbot.app"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.lyonbot.app"
        minSdk = 26
        targetSdk = 35
        versionCode = appVersionCode
        versionName = appVersionName
        buildConfigField("String", "DEFAULT_SERVER_URL", "\"$defaultServerUrl\"")
    }

    signingConfigs {
        val ksPath = System.getenv("ANDROID_KEYSTORE_PATH")
        if (!ksPath.isNullOrBlank() && file(ksPath).exists()) {
            create("release") {
                storeFile = file(ksPath)
                storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD") ?: "lyonbot-release"
                keyAlias = System.getenv("ANDROID_KEY_ALIAS") ?: "lyonbot"
                keyPassword = System.getenv("ANDROID_KEY_PASSWORD") ?: "lyonbot-release"
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = false
            isShrinkResources = false
            val relSigning = signingConfigs.findByName("release")
            signingConfig = relSigning ?: signingConfigs.getByName("debug")
        }
    }

    buildFeatures {
        buildConfig = true
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("androidx.browser:browser:1.8.0")
}
