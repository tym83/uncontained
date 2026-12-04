package dev.uncontained.agent

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.util.Log
import java.io.File

/**
 * Runs the Go agent (shipped as libuncontained_agent.so) as a child process
 * of a foreground service with a persistent notification, and restarts it
 * if it exits. A partial wake lock keeps the CPU running while the screen
 * is off; network access in Doze needs the battery optimization exemption
 * that MainActivity asks for.
 */
class AgentService : Service() {
    @Volatile private var proc: Process? = null
    @Volatile private var running = false
    private var thread: Thread? = null
    private var wake: PowerManager.WakeLock? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        val cfg = Config.load(this)
        val n = notification("Starting agent for ${cfg.server}")
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(1, n)
        }
        if (thread == null && cfg.complete) {
            running = true
            wake = (getSystemService(Context.POWER_SERVICE) as PowerManager)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "uncontained:agent").apply { acquire() }
            thread = Thread { loop(cfg) }.apply { start() }
        }
        return START_STICKY
    }

    private fun loop(cfg: Config) {
        val bin = File(applicationInfo.nativeLibraryDir, "libuncontained_agent.so")
        val dir = filesDir
        File(dir, "token").writeText(cfg.token)
        val args = mutableListOf(
            bin.path, "-server", cfg.server, "-token-file", File(dir, "token").path,
            "-name", cfg.name, "-state-dir", File(dir, "state").path,
            "-status-file", statusFile(this).path, "-labels", "uncontained.dev/device=phone",
        )
        if (cfg.ca.isNotBlank()) {
            File(dir, "ca.crt").writeText(cfg.ca)
            args += listOf("-ca-file", File(dir, "ca.crt").path)
        }
        ChromeHelper.writeScript(this)
        ChromeHelper.discover(this)
        val log = logFile(this)
        while (running) {
            try {
                if (log.length() > 1_000_000) log.delete()
                val chrome = ChromeHelper.chromeVersion(this)
                val full = args + if (chrome.isEmpty()) emptyList() else listOf(
                    "-android-chrome-version", chrome,
                    "-chrome-devtools", "127.0.0.1:${ChromeHelper.port(this)}",
                    "-chrome-devtools-token-file", ChromeHelper.tokenFile(this).path,
                )
                val p = ProcessBuilder(full).directory(dir).redirectErrorStream(true).start()
                proc = p
                update("Agent running as ${cfg.name}")
                // The agent asks for what only the app can do with lines that
                // start with "@uncontained"; everything else goes to the log.
                java.io.FileOutputStream(log, true).use { out ->
                    p.inputStream.bufferedReader().forEachLine { line ->
                        if (line.startsWith("@uncontained ")) command(line.removePrefix("@uncontained "))
                        Log.i("uncontained-agent", line)
                        out.write((line + "\n").toByteArray())
                        out.flush()
                    }
                }
                val code = p.waitFor()
                Log.w(TAG, "agent exited with $code")
            } catch (e: Exception) {
                Log.e(TAG, "agent", e)
            }
            if (running) {
                update("Agent restarting")
                Thread.sleep(5000)
            }
        }
    }

    private fun command(cmd: String) {
        val verb = cmd.substringBefore(' ')
        val arg = cmd.substringAfter(' ', "")
        when (verb) {
            "open-url" -> openInChrome(arg)
            else -> Log.w(TAG, "unknown agent command $cmd")
        }
    }

    /**
     * Opens a page in a new Chrome tab. A background service may start an
     * activity only with "Display over other apps"; without it the page is
     * offered as a full-screen notification that the user taps.
     */
    private fun openInChrome(url: String) {
        val view = Intent(Intent.ACTION_VIEW, android.net.Uri.parse(url))
            .setPackage(ChromeHelper.CHROME)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            .putExtra("create_new_tab", true)
            .putExtra(android.provider.Browser.EXTRA_APPLICATION_ID, "uncontained-" + System.nanoTime())
        if (android.provider.Settings.canDrawOverlays(this)) {
            try {
                startActivity(view)
                return
            } catch (e: Exception) {
                Log.w(TAG, "open $url", e)
            }
        }
        val nm = getSystemService(NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(NotificationChannel(CHANNEL_TABS, "Restored tabs", NotificationManager.IMPORTANCE_HIGH))
        val id = (url.hashCode() and 0x7fffffff) or 0x1000
        val pi = PendingIntent.getActivity(this, id, view, PendingIntent.FLAG_IMMUTABLE)
        nm.notify(id, Notification.Builder(this, CHANNEL_TABS)
            .setContentTitle("Tab moved to this phone")
            .setContentText(url)
            .setSmallIcon(R.drawable.ic_agent)
            .setContentIntent(pi)
            .setFullScreenIntent(pi, true)
            .setAutoCancel(true)
            .build())
    }

    override fun onDestroy() {
        running = false
        proc?.destroy()
        wake?.let { if (it.isHeld) it.release() }
        super.onDestroy()
    }

    private fun update(text: String) {
        (getSystemService(NOTIFICATION_SERVICE) as NotificationManager).notify(1, notification(text))
    }

    private fun notification(text: String): Notification {
        val nm = getSystemService(NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(NotificationChannel(CHANNEL, "Agent", NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        return Notification.Builder(this, CHANNEL)
            .setContentTitle("uncontained")
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_agent)
            .setOngoing(true)
            .setContentIntent(open)
            .build()
    }

    companion object {
        const val TAG = "uncontained"
        const val CHANNEL = "agent"
        const val CHANNEL_TABS = "tabs"
        const val ACTION_STOP = "dev.uncontained.agent.STOP"
        fun statusFile(ctx: Context) = File(ctx.filesDir, "status.json")
        fun logFile(ctx: Context) = File(ctx.filesDir, "agent.log")
    }
}
