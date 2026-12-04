package dev.uncontained.agent

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.provider.Settings
import android.text.InputType
import android.view.ViewGroup
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import com.google.zxing.integration.android.IntentIntegrator
import org.json.JSONObject

/** Settings (server, token, CA, name), QR or link join, and agent status. */
class MainActivity : Activity() {
    private lateinit var server: EditText
    private lateinit var token: EditText
    private lateinit var name: EditText
    private lateinit var ca: EditText
    private lateinit var status: TextView
    private lateinit var chrome: TextView
    private lateinit var pairCode: EditText
    private lateinit var pairPort: EditText
    private val ui = Handler(Looper.getMainLooper())

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val cfg = Config.load(this)
        val col = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(32, 48, 32, 32) }
        fun field(hint: String, value: String, multi: Boolean = false) = EditText(this).apply {
            this.hint = hint; setText(value)
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS or
                (if (multi) InputType.TYPE_TEXT_FLAG_MULTI_LINE else 0)
            if (multi) maxLines = 4
            col.addView(this)
        }
        col.addView(TextView(this).apply { text = "uncontained agent"; textSize = 22f })
        server = field("API server URL", cfg.server)
        token = field("Token", cfg.token)
        name = field("Machine name", cfg.name)
        ca = field("CA (PEM), empty for a public certificate", cfg.ca, multi = true)
        fun button(label: String, onClick: () -> Unit) = col.addView(Button(this).apply { text = label; setOnClickListener { onClick() } })
        button("Scan QR code") {
            IntentIntegrator(this).setPrompt("Scan the join QR code").setBeepEnabled(false).setOrientationLocked(false).initiateScan()
        }
        button("Save and start") { current().save(this); startAgent() }
        button("Stop") { startService(Intent(this, AgentService::class.java).setAction(AgentService.ACTION_STOP)) }
        status = TextView(this).apply { textSize = 14f; setPadding(0, 24, 0, 0); setTextIsSelectable(true) }
        col.addView(status)

        // Chrome as a Program: tabs move to and from this phone.
        col.addView(TextView(this).apply { text = "Chrome"; textSize = 18f; setPadding(0, 32, 0, 0) })
        chrome = TextView(this).apply { textSize = 14f; setTextIsSelectable(true) }
        col.addView(chrome)
        button("Allow display over other apps") {
            startActivity(Intent(Settings.ACTION_MANAGE_OVERLAY_PERMISSION, Uri.parse("package:$packageName")))
        }
        button("Re-pair with Wireless debugging") { Pairing.repair(applicationContext) }
        pairCode = field("Pairing code (or reply to the notification)", "")
        pairPort = field("Pairing port, if not found automatically", "")
        button("Pair") {
            val code = pairCode.text.toString().trim()
            if (code.isNotEmpty()) Pairing.submit(applicationContext, code, pairPort.text.toString().trim().toIntOrNull())
        }
        setContentView(ScrollView(this).apply { addView(col, ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT) })
        if (Build.VERSION.SDK_INT >= 33) requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)
        handle(intent)
        if (cfg.complete) startAgent()
        refresh()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    @Deprecated("Deprecated in Java")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        val r = IntentIntegrator.parseActivityResult(requestCode, resultCode, data)
        if (r?.contents != null) join(r.contents) else super.onActivityResult(requestCode, resultCode, data)
    }

    private fun handle(intent: Intent?) {
        intent?.dataString?.let { join(it) }
    }

    private fun join(link: String) {
        val cfg = Config.fromLink(link) ?: run { status.text = "Not a join link: $link"; return }
        server.setText(cfg.server); token.setText(cfg.token); name.setText(cfg.name); ca.setText(cfg.ca)
        cfg.save(this)
        startService(Intent(this, AgentService::class.java).setAction(AgentService.ACTION_STOP))
        ui.postDelayed({ startAgent() }, 500)
    }

    private fun current() = Config(server.text.toString().trim(), token.text.toString().trim(), name.text.toString().trim(), ca.text.toString().trim())

    private fun startAgent() {
        val pm = getSystemService(POWER_SERVICE) as PowerManager
        if (!pm.isIgnoringBatteryOptimizations(packageName)) {
            try {
                startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
            } catch (_: Exception) {
            }
        }
        startForegroundService(Intent(this, AgentService::class.java))
    }

    private fun refreshChrome() {
        val version = ChromeHelper.chromeVersion(this)
        val cond = try {
            val cs = JSONObject(AgentService.statusFile(this).readText()).optJSONArray("conditions")
            (0 until (cs?.length() ?: 0)).map { cs!!.getJSONObject(it) }.firstOrNull { it.optString("type") == "ChromeDevTools" }
        } catch (_: Exception) {
            null
        }
        chrome.text = buildString {
            append(if (version.isEmpty()) "Chrome is not installed.\n" else "Chrome $version\n")
            when {
                cond == null -> append("Tabs: waiting for the agent\n")
                cond.optString("status") == "True" -> append("Tabs are saved and restored on this phone.\n")
                else -> append("Tabs can be restored here but not saved: ${cond.optString("message")}\n")
            }
            append("Display over other apps: ${if (Settings.canDrawOverlays(this@MainActivity)) "allowed" else "not allowed, restored tabs arrive as notifications"}\n")
            if (Pairing.state.isNotEmpty()) append(Pairing.state)
        }
    }

    private fun refresh() {
        val f = AgentService.statusFile(this)
        status.text = try {
            val j = JSONObject(f.readText())
            val runs = j.optJSONArray("runs")
            buildString {
                append("Machine: ${j.optString("machine")} (${j.optString("osVersion")})\n")
                append("Server: ${j.optString("server")}\n")
                append("Registered: ${j.optBoolean("registered")}\n")
                append("Last heartbeat: ${j.optString("lastHeartbeat")}  RTT ${j.optLong("rttMilliseconds")} ms\n")
                if (j.optString("error").isNotEmpty()) append("Error: ${j.optString("error")}\n")
                append("Runs:\n")
                for (i in 0 until (runs?.length() ?: 0)) append("  ${runs!!.getString(i)}\n")
            }
        } catch (_: Exception) {
            "Not started"
        }
        refreshChrome()
        ui.postDelayed({ refresh() }, 2000)
    }
}
