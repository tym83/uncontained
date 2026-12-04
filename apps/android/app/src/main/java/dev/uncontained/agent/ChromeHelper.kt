package dev.uncontained.agent

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.os.Build
import android.util.Log
import java.io.File
import java.net.InetSocketAddress
import java.net.NetworkInterface
import java.net.Socket
import java.security.SecureRandom

/**
 * The Chrome DevTools helper: its port and token, the script that starts it
 * as the shell user, pairing with Wireless debugging (once) and starting
 * the helper over that adb connection. The adb protocol itself is in the
 * Go agent ("uncontained-agent adb pair|exec").
 */
object ChromeHelper {
    const val TAG = "uncontained"
    const val CHROME = "com.android.chrome"
    const val PID_FILE = "/data/local/tmp/uncontained-helper.pid"

    private fun prefs(ctx: Context) = ctx.getSharedPreferences("helper", Context.MODE_PRIVATE)

    fun port(ctx: Context): Int {
        val p = prefs(ctx)
        var port = p.getInt("port", 0)
        if (port == 0) {
            port = 20000 + SecureRandom().nextInt(40000)
            p.edit().putInt("port", port).apply()
        }
        return port
    }

    fun token(ctx: Context): String {
        val p = prefs(ctx)
        var t = p.getString("token", null)
        if (t == null) {
            val b = ByteArray(24).also { SecureRandom().nextBytes(it) }
            t = b.joinToString("") { "%02x".format(it) }
            p.edit().putString("token", t).apply()
        }
        return t
    }

    fun tokenFile(ctx: Context): File = File(ctx.filesDir, "devtools-token").also { it.writeText(token(ctx)) }

    /** Chrome's major version, or "" when it is not installed. */
    fun chromeVersion(ctx: Context): String = try {
        val v = ctx.packageManager.getPackageInfo(CHROME, 0).versionName ?: ""
        v.substringBefore('.')
    } catch (_: Exception) {
        ""
    }

    /** The shell command that (re)starts the helper. */
    fun startCommand(ctx: Context): String {
        val apk = ctx.applicationInfo.sourceDir
        // The helper writes its pid file, so that a restart replaces it
        // (pkill -f would also match this very command line).
        return "kill \$(cat $PID_FILE 2>/dev/null) 2>/dev/null; " +
            "CLASSPATH=$apk setsid app_process /system/bin --nice-name=uncontained-helper " +
            "dev.uncontained.agent.Helper ${port(ctx)} ${token(ctx)} </dev/null >/dev/null 2>&1 & echo started"
    }

    /**
     * Writes the same command as a script that can also be started from a
     * computer over USB: adb shell sh /sdcard/Android/data/dev.uncontained.agent/files/start-helper.sh
     */
    fun writeScript(ctx: Context): File? {
        val dir = ctx.getExternalFilesDir(null) ?: return null
        return File(dir, "start-helper.sh").also {
            it.writeText("#!/system/bin/sh\n# Starts the uncontained Chrome DevTools helper as the shell user.\n${startCommand(ctx)}\n")
        }
    }

    /** "running", "running, Chrome closed" or null when the helper is not reachable. */
    fun probe(ctx: Context): String? = try {
        Socket().use { s ->
            s.connect(InetSocketAddress("127.0.0.1", port(ctx)), 1000)
            s.soTimeout = 2000
            s.getOutputStream().write((token(ctx) + "\n").toByteArray())
            val line = s.getInputStream().bufferedReader().readLine()
            when (line) {
                "OK" -> "running"
                null -> null
                else -> if (line.startsWith("NOCHROME")) "running, Chrome is not open" else null
            }
        }
    } catch (_: Exception) {
        null
    }

    private fun agent(ctx: Context, vararg args: String): Pair<Int, String> {
        val bin = File(ctx.applicationInfo.nativeLibraryDir, "libuncontained_agent.so").path
        val p = ProcessBuilder(listOf(bin, "adb") + args).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        return p.waitFor() to out.trim()
    }

    private fun keyDir(ctx: Context) = File(ctx.filesDir, "adb").path

    fun pair(ctx: Context, port: Int, code: String): Pair<Boolean, String> {
        val (rc, out) = agent(ctx, "pair", "-port", port.toString(), "-code", code, "-key-dir", keyDir(ctx),
            "-name", "uncontained@${Build.MODEL.replace(' ', '-')}")
        Log.i(TAG, "pair: $rc $out")
        return (rc == 0) to out
    }

    /** Starts the helper over Wireless debugging; exit code 3 means "not paired". */
    fun startOverAdb(ctx: Context, port: Int): Pair<Int, String> {
        writeScript(ctx)
        // adbd runs exec: commands with sh -c.
        val (rc, out) = agent(ctx, "exec", "-port", port.toString(), "-key-dir", keyDir(ctx), startCommand(ctx))
        Log.i(TAG, "start helper: $rc $out")
        return rc to out
    }

    /** Ports of this device's adb services found over mDNS, by service type. */
    val ports = java.util.concurrent.ConcurrentHashMap<String, Int>()
    const val PAIRING = "_adb-tls-pairing._tcp"
    const val CONNECT = "_adb-tls-connect._tcp"
    private val listeners = mutableListOf<NsdManager.DiscoveryListener>()

    private fun isLocal(info: NsdServiceInfo): Boolean {
        val host = info.host ?: return false
        return NetworkInterface.getNetworkInterfaces().toList().any { i -> i.inetAddresses.toList().any { it == host } }
    }

    fun discover(ctx: Context) {
        if (listeners.isNotEmpty()) return
        val nsd = ctx.getSystemService(Context.NSD_SERVICE) as NsdManager
        for (type in listOf(PAIRING, CONNECT)) {
            val l = object : NsdManager.DiscoveryListener {
                override fun onDiscoveryStarted(t: String) {}
                override fun onDiscoveryStopped(t: String) {}
                override fun onStartDiscoveryFailed(t: String, e: Int) { Log.w(TAG, "nsd $t: $e") }
                override fun onStopDiscoveryFailed(t: String, e: Int) {}
                override fun onServiceLost(info: NsdServiceInfo) {
                    if (type == PAIRING) ports.remove(type)
                }
                @Suppress("DEPRECATION")
                override fun onServiceFound(info: NsdServiceInfo) {
                    nsd.resolveService(info, object : NsdManager.ResolveListener {
                        override fun onResolveFailed(i: NsdServiceInfo, e: Int) {}
                        override fun onServiceResolved(i: NsdServiceInfo) {
                            if (isLocal(i)) {
                                ports[type] = i.port
                                Log.i(TAG, "found $type on port ${i.port}")
                            }
                        }
                    })
                }
            }
            listeners += l
            nsd.discoverServices(type, NsdManager.PROTOCOL_DNS_SD, l)
        }
    }

    fun stopDiscovery(ctx: Context) {
        val nsd = ctx.getSystemService(Context.NSD_SERVICE) as NsdManager
        listeners.forEach { try { nsd.stopServiceDiscovery(it) } catch (_: Exception) {} }
        listeners.clear()
    }
}
