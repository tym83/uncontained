package dev.uncontained.agent

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.RemoteInput
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Settings
import kotlin.concurrent.thread

/**
 * One-time pairing with Wireless debugging. The pairing code is shown in a
 * dialog in Settings that closes when the user switches apps, so the code
 * is typed into a notification reply (as Shizuku does) or, in split
 * screen, into the app. Ports come from mDNS; after pairing the helper is
 * started over the same adb connection.
 */
object Pairing {
    private const val CHANNEL = "pairing"
    private const val NOTE = 2
    const val ACTION_CODE = "dev.uncontained.agent.PAIR_CODE"
    const val KEY_CODE = "code"

    @Volatile var state: String = ""
        private set

    private fun notify(ctx: Context, text: String, ask: Boolean) {
        state = text
        val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(NotificationChannel(CHANNEL, "Pairing", NotificationManager.IMPORTANCE_HIGH))
        val b = Notification.Builder(ctx, CHANNEL)
            .setContentTitle("uncontained: Chrome access")
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setSmallIcon(R.drawable.ic_agent)
        if (ask) {
            val reply = PendingIntent.getBroadcast(ctx, 0,
                Intent(ctx, PairReceiver::class.java).setAction(ACTION_CODE),
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE)
            b.addAction(Notification.Action.Builder(null, "Enter pairing code", reply)
                .addRemoteInput(RemoteInput.Builder(KEY_CODE).setLabel("Pairing code").build()).build())
        }
        nm.notify(NOTE, b.build())
    }

    /** Opens Developer options and waits for the code. */
    fun begin(ctx: Context) {
        ChromeHelper.discover(ctx)
        notify(ctx, "In Wireless debugging, tap \"Pair device with pairing code\", then enter the six-digit code here.", true)
        try {
            ctx.startActivity(Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        } catch (_: Exception) {
        }
    }

    /** Pairs with the code and starts the helper; the ports may be given by hand. */
    fun submit(ctx: Context, code: String, pairPort: Int? = null, connectPort: Int? = null): Thread = thread {
        notify(ctx, "Pairing...", false)
        val pp = pairPort ?: waitPort(ChromeHelper.PAIRING)
        if (pp == null) {
            notify(ctx, "Could not find the pairing port. Keep the pairing dialog open and try again.", true)
            return@thread
        }
        val (ok, out) = ChromeHelper.pair(ctx, pp, code.trim())
        if (!ok) {
            notify(ctx, "Pairing failed: $out", true)
            return@thread
        }
        startHelper(ctx, connectPort)
    }

    /** Starts the helper with an existing pairing (after a reboot, if Wireless debugging is on). */
    fun startHelper(ctx: Context, connectPort: Int? = null): Boolean {
        val cp = connectPort ?: waitPort(ChromeHelper.CONNECT)
        if (cp == null) {
            notify(ctx, "Paired, but Wireless debugging is not reachable. Turn it on and tap Re-pair.", false)
            return false
        }
        val (rc, out) = ChromeHelper.startOverAdb(ctx, cp)
        if (rc == 3) {
            notify(ctx, "This phone does not know the app's key yet: enter a pairing code.", true)
            return false
        }
        if (rc != 0) {
            notify(ctx, "Could not start the helper: $out", false)
            return false
        }
        Thread.sleep(1500)
        val ok = ChromeHelper.probe(ctx) != null
        notify(ctx, if (ok) "Chrome access is ready: tabs can now move to and from this phone." else "The helper did not start: $out", false)
        return ok
    }

    /**
     * After a reboot the pairing is still there: try to start the helper
     * over Wireless debugging first, and ask for a code only if that fails.
     */
    fun repair(ctx: Context) {
        if (!java.io.File(ctx.filesDir, "adb/adbkey").exists()) {
            begin(ctx)
            return
        }
        ChromeHelper.discover(ctx)
        thread {
            notify(ctx, "Starting the Chrome helper over Wireless debugging...", false)
            if (!startHelper(ctx)) begin(ctx)
        }
    }

    private fun waitPort(type: String): Int? {
        repeat(20) {
            ChromeHelper.ports[type]?.let { return it }
            Thread.sleep(500)
        }
        return null
    }
}

class PairReceiver : BroadcastReceiver() {
    override fun onReceive(ctx: Context, intent: Intent) {
        val code = RemoteInput.getResultsFromIntent(intent)?.getCharSequence(Pairing.KEY_CODE)?.toString() ?: return
        val pending = goAsync()
        Pairing.submit(ctx.applicationContext, code).also { thread { it.join(); pending.finish() } }
    }
}
