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
 * screen, into the app. Ports come from mDNS or are given by hand.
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

    /** Pairs with the code, then connects; the ports may be given by hand. */
    fun submit(ctx: Context, code: String, pairPort: Int? = null, connectPort: Int? = null): Thread = thread {
        ChromeHelper.discover(ctx)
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
        connect(ctx, connectPort)
    }

    /** Connects with the existing pairing; false if it could not. */
    fun connect(ctx: Context, connectPort: Int? = null): Boolean {
        val cp = connectPort ?: waitPort(ChromeHelper.CONNECT)
        if (cp == null) {
            notify(ctx, "Wireless debugging is not reachable. Turn it on and tap Re-pair.", false)
            return false
        }
        val (rc, out) = ChromeHelper.check(ctx, cp)
        return when (rc) {
            0 -> { notify(ctx, "Chrome access is ready: tabs can now move to and from this phone.", false); true }
            3 -> { notify(ctx, "This phone does not know the app's key yet: enter a pairing code.", true); false }
            else -> { notify(ctx, "Could not connect to Wireless debugging: $out", false); false }
        }
    }

    /**
     * After a reboot the pairing is still there: connect first, and ask for
     * a code only if that fails.
     */
    fun repair(ctx: Context) {
        if (!ChromeHelper.paired(ctx)) {
            begin(ctx)
            return
        }
        ChromeHelper.discover(ctx)
        thread {
            notify(ctx, "Connecting to Wireless debugging...", false)
            if (!connect(ctx)) begin(ctx)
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

/**
 * The pairing code with its ports from a computer over adb, for tests that
 * read the code from the screen:
 * adb shell am broadcast -n dev.uncontained.agent/.PairCommandReceiver --es code 123456 --es pair_port N --es connect_port M
 * Only senders holding DUMP (the shell user, the system) may send it.
 */
class PairCommandReceiver : BroadcastReceiver() {
    override fun onReceive(ctx: Context, intent: Intent) {
        val code = intent.getStringExtra("code") ?: return
        val pending = goAsync()
        Pairing.submit(ctx.applicationContext, code, intent.getStringExtra("pair_port")?.toIntOrNull(),
            intent.getStringExtra("connect_port")?.toIntOrNull()).also { thread { it.join(); pending.finish() } }
    }
}
