plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "lat.raudel.watunnel"
    compileSdk = 34

    defaultConfig {
        applicationId = "lat.raudel.watunnel"
        minSdk = 26
        targetSdk = 34
        versionCode = 5
        versionName = "0.4.1"
    }

    signingConfigs {
        getByName("debug") {
            storeFile = file("watunnel-debug.keystore")
            storePassword = "watunnel123"
            keyAlias = "watunnel"
            keyPassword = "watunnel123"
        }
    }

    buildTypes {
        debug {
            signingConfig = signingConfigs.getByName("debug")
        }
        release {
            isMinifyEnabled = false
        }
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
    implementation(files("libs/watunnelcore.aar"))
    implementation("com.google.zxing:core:3.5.3")
}
