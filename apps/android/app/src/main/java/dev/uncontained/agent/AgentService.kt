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
        val log = logFile(this)
        while (running) {
            try {
                if (log.length() > 1_000_000) log.delete()
                val p = ProcessBuilder(args).directory(dir).redirectErrorStream(true)
                    .redirectOutput(ProcessBuilder.Redirect.appendTo(log)).start()
                proc = p
                update("Agent running as ${cfg.name}")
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
        const val ACTION_STOP = "dev.uncontained.agent.STOP"
        fun statusFile(ctx: Context) = File(ctx.filesDir, "status.json")
        fun logFile(ctx: Context) = File(ctx.filesDir, "agent.log")
    }
}
