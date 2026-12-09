package lat.raudel.watunnel

import android.content.Intent
import android.net.VpnService
import android.os.ParcelFileDescriptor
import android.util.Log

/**
 * Android VpnService that establishes a local TUN interface (no root required),
 * excludes Termux & WhatsApp via addDisallowedApplication() to prevent VPN loops,
 * and hands the TUN fd to a local tun2socks engine pointing at 127.0.0.1:8080.
 */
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

        // Critical: exclude WhatsApp and Termux so tunnel transport packets bypass TUN
        // and stay on the carrier's zero-rated WhatsApp path without looping.
        for (pkg in listOf("com.whatsapp", "com.whatsapp.w4b", "com.termux", packageName)) {
            try {
                builder.addDisallowedApplication(pkg)
            } catch (_: Exception) {
                // Package not installed on this device
            }
        }

        vpnInterface = builder.establish()
        val fd = vpnInterface?.fd ?: -1
        Log.i(TAG, "WaTunnel TUN established (fd=$fd). Point tun2socks -> 127.0.0.1:8080")
    }

    private fun stopTunnel() {
        try {
            vpnInterface?.close()
        } catch (_: Exception) {}
        vpnInterface = null
    }

    override fun onDestroy() {
        stopTunnel()
        super.onDestroy()
    }

    companion object {
        const val TAG = "WaTunnelVpn"
        const val ACTION_STOP = "lat.raudel.watunnel.STOP"
    }
}
