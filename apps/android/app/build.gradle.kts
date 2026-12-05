plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "dev.uncontained.agent"
    compileSdk = 35
    defaultConfig {
        applicationId = "dev.uncontained.agent"
        minSdk = 26
        // 28, as Termux does: since targetSdk 29 an app may not execute
        // files it wrote to its own data directory (W^X), and the agent
        // runs container images as programs unpacked there. Android 14
        // and 15 install apps with targetSdk 28; compileSdk stays current,
        // so newer APIs are still used where the device has them.
        targetSdk = 28
        versionCode = (System.getenv("VERSION_CODE") ?: "1").toInt()
        versionName = System.getenv("VERSION_NAME") ?: "0.1.0-dev"
        ndk { abiFilters += listOf("arm64-v8a", "x86_64") }
    }
    signingConfigs {
        // CI signs with a key from secrets when present, else the debug key.
        create("ci") {
            val ks = System.getenv("ANDROID_KEYSTORE")
            if (ks != null) {
                storeFile = file(ks)
                storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
                keyAlias = System.getenv("ANDROID_KEY_ALIAS")
                keyPassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
            }
        }
    }
    buildTypes {
        release {
            isMinifyEnabled = false
            signingConfig = if (System.getenv("ANDROID_KEYSTORE") != null) signingConfigs.getByName("ci") else signingConfigs.getByName("debug")
        }
    }
    packaging {
        // The agent is an executable shipped as lib*.so: it must be
        // extracted to nativeLibraryDir to be started.
        jniLibs { useLegacyPackaging = true }
    }
    lint {
        // targetSdk 28 is deliberate (see defaultConfig); the app is not
        // distributed through Google Play.
        disable += listOf("ExpiredTargetSdkVersion", "OldTargetApi")
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions { jvmTarget = "17" }
}

dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
}
