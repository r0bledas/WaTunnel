package lat.raudel.watunnel

import android.app.Activity
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Typeface
import android.net.Uri
import android.net.VpnService
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import watunnelcore.Callback
import watunnelcore.Watunnelcore
import java.io.File

class MainActivity : Activity() {
    private lateinit var statusView: TextView
    private lateinit var qrImage: ImageView
    private lateinit var logView: TextView
    private lateinit var vpnBtn: Button
    private val logs = StringBuilder()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(Color.parseColor("#080808"))
            setPadding(40, 64, 40, 40)
        }

        val title = TextView(this).apply {
            text = "WATUNNEL // ZERO-RATE VPN"
            setTextColor(Color.WHITE)
            textSize = 18f
            typeface = Typeface.MONOSPACE
        }
        root.addView(title)

        statusView = TextView(this).apply {
            text = "Status: Idle (Tap Start Engine to pair WhatsApp)"
            setTextColor(Color.parseColor("#AAAAAA"))
            textSize = 13f
            typeface = Typeface.MONOSPACE
            setPadding(0, 16, 0, 24)
        }
        root.addView(statusView)

        qrImage = ImageView(this).apply {
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(540, 540).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = 24
            }
        }
        root.addView(qrImage)

        val btnRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }

        val startBtn = makeBtn("START ENGINE") { startEngine() }
        vpnBtn = makeBtn(if (WaTunnelVpnService.isRunning) "VPN: ON" else "VPN: OFF") { toggleVpn() }
        btnRow.addView(startBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 12 })
        btnRow.addView(vpnBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(btnRow)

        val btnRow2 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 14, 0, 20)
        }
        val testBtn = makeBtn("TEST HTTP") { runTest() }
        val updBtn = makeBtn("UPDATE (GH)") { checkGitHubUpdate() }
        val resetBtn = makeBtn("RESET AUTH") { resetAuth() }
        btnRow2.addView(testBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 8 })
        btnRow2.addView(updBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 8 })
        btnRow2.addView(resetBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(btnRow2)

        val scroll = ScrollView(this)
        logView = TextView(this).apply {
            setTextColor(Color.parseColor("#CCCCCC"))
            textSize = 11.5f
            typeface = Typeface.MONOSPACE
            setBackgroundColor(Color.parseColor("#141414"))
            setPadding(24, 24, 24, 24)
            text = "Ready. Tap START ENGINE -> scan QR with iPhone WhatsApp -> enable VPN.\n"
        }
        scroll.addView(logView)
        root.addView(scroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        setContentView(root)
    }

    override fun onResume() {
        super.onResume()
        vpnBtn.text = if (WaTunnelVpnService.isRunning) "VPN: ON" else "VPN: OFF"
    }

    private fun makeBtn(label: String, onClick: () -> Unit): Button {
        return Button(this).apply {
            text = label
            setTextColor(Color.WHITE)
            setBackgroundColor(Color.parseColor("#202020"))
            typeface = Typeface.MONOSPACE
            textSize = 12f
            setOnClickListener { onClick() }
        }
    }

    private fun appendLog(msg: String) {
        runOnUiThread {
            logs.append(msg).append('\n')
            if (logs.length > 6000) logs.delete(0, logs.length - 4000)
            logView.text = logs.toString()
        }
    }

    private fun renderQR(code: String): Bitmap {
        val matrix = QRCodeWriter().encode(code, BarcodeFormat.QR_CODE, 540, 540)
        val bmp = Bitmap.createBitmap(540, 540, Bitmap.Config.RGB_565)
        for (x in 0 until 540) {
            for (y in 0 until 540) {
                bmp.setPixel(x, y, if (matrix.get(x, y)) Color.BLACK else Color.WHITE)
            }
        }
        return bmp
    }

    private fun startEngine() {
        val dataDir = File(filesDir, "watunnel").absolutePath
        appendLog("Starting embedded whatsmeow engine...")
        Thread {
            try {
                Watunnelcore.start(dataDir, object : Callback {
                    override fun onQR(code: String) {
                        val bmp = renderQR(code)
                        runOnUiThread {
                            qrImage.setImageBitmap(bmp)
                            qrImage.visibility = View.VISIBLE
                            statusView.text = "Status: Scan QR with iPhone WhatsApp -> Linked Devices"
                        }
                    }
                    override fun onStatus(connected: Boolean, jid: String) {
                        runOnUiThread {
                            if (connected) {
                                qrImage.visibility = View.GONE
                                statusView.text = "Status: Connected ($jid) · Proxy 127.0.0.1:8080"
                            } else {
                                statusView.text = "Status: Disconnected"
                            }
                        }
                    }
                    override fun onLog(line: String) {
                        appendLog(line)
                    }
                })
            } catch (e: Exception) {
                appendLog("Start error: ${e.message}")
            }
        }.start()
    }

    private fun toggleVpn() {
        if (WaTunnelVpnService.isRunning) {
            startService(Intent(this, WaTunnelVpnService::class.java).apply { action = WaTunnelVpnService.ACTION_STOP })
            stopService(Intent(this, WaTunnelVpnService::class.java))
            vpnBtn.text = "VPN: OFF"
            appendLog("VPN stopped.")
        } else {
            val prep = VpnService.prepare(this)
            if (prep != null) {
                startActivityForResult(prep, 1001)
            } else {
                onActivityResult(1001, RESULT_OK, null)
            }
        }
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == 1001 && resultCode == RESULT_OK) {
            startService(Intent(this, WaTunnelVpnService::class.java))
            vpnBtn.text = "VPN: ON"
            appendLog("VPN started (127.0.0.1:8080 HTTP proxy active).")
        }
    }

    private fun runTest() {
        appendLog("Testing GET http://example.com via WhatsApp tunnel...")
        Thread {
            val res = Watunnelcore.testFetch("http://example.com")
            appendLog(res)
        }.start()
    }

    private fun checkGitHubUpdate() {
        appendLog("Checking GitHub releases via WhatsApp tunnel...")
        Thread {
            val res = Watunnelcore.checkUpdate("v0.5.0")
            val parts = res.split("|")
            when (parts.firstOrNull()) {
                "UP_TO_DATE" -> appendLog("Already up to date (${parts.getOrNull(1) ?: "v0.5.0"}).")
                "UPDATE" -> {
                    val tag = parts.getOrNull(1) ?: ""
                    val url = parts.getOrNull(2) ?: "https://github.com/r0bledas/WaTunnel/releases/latest"
                    appendLog("New release available: $tag -> opening download...")
                    runOnUiThread {
                        try {
                            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
                        } catch (e: Exception) {
                            appendLog("Open URL failed: ${e.message} ($url)")
                        }
                    }
                }
                else -> appendLog("Update check: $res")
            }
        }.start()
    }

    private fun resetAuth() {
        val dataDir = File(filesDir, "watunnel").absolutePath
        Thread {
            Watunnelcore.resetAuth(dataDir)
            runOnUiThread {
                qrImage.visibility = View.GONE
                statusView.text = "Status: Auth cleared. Tap START ENGINE to pair."
            }
        }.start()
    }
}
