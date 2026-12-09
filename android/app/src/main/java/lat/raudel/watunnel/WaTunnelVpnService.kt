package lat.raudel.watunnel

import android.content.Intent
import android.net.ProxyInfo
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import android.util.Log

class WaTunnelVpnService : VpnService() {
    private var vpnInterface: ParcelFileDescriptor? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopTunnel()
            stopSelf()
            return START_NOT_STICKY
        }
        startTunnel()
        return START_STICKY
    }

    private fun startTunnel() {
        if (vpnInterface != null) return
        val builder = Builder()
            .setSession("WaTunnel Zero-Rate")
            .setMtu(1500)
            .addAddress("10.88.0.2", 32)
            .addRoute("0.0.0.0", 0)
            .addDnsServer("1.1.1.1")

        // Exclude this app (embedded whatsmeow) & WhatsApp so zero-rated transport never loops
        for (pkg in listOf(packageName, "com.whatsapp", "com.whatsapp.w4b")) {
            try {
                builder.addDisallowedApplication(pkg)
            } catch (_: Exception) {}
        }

        // Android 10+ native HTTP proxy routing through our embedded 127.0.0.1:8080 whatsmeow proxy
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            builder.setHttpProxy(ProxyInfo.buildDirectProxy("127.0.0.1", 8080))
        }

        vpnInterface = builder.establish()
        isRunning = vpnInterface != null
        Log.i(TAG, "WaTunnel VPN established (running=$isRunning)")
    }

    private fun stopTunnel() {
        try {
            vpnInterface?.close()
        } catch (_: Exception) {}
        vpnInterface = null
        isRunning = false
    }

    override fun onDestroy() {
        stopTunnel()
        super.onDestroy()
    }

    companion object {
        const val TAG = "WaTunnelVpn"
        const val ACTION_STOP = "lat.raudel.watunnel.STOP"
        @Volatile var isRunning: Boolean = false
    }
}
