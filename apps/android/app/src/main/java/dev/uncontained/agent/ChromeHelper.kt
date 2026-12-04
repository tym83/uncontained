package dev.uncontained.agent

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.os.Build
import android.util.Log
import java.io.File
import java.net.NetworkInterface
import java.util.concurrent.ConcurrentHashMap

/**
 * Access to Chrome's DevTools socket through Wireless debugging. SELinux
 * lets only adbd connect to an app's socket, so the agent asks adbd to
 * open it, over an adb connection authenticated with a key that the user
 * pairs once. This object finds the Wireless debugging ports over mDNS,
 * keeps the current connection port in a file the agent reads, and runs
 * "uncontained-agent adb pair|exec" for pairing and checks.
 */
object ChromeHelper {
    const val TAG = "uncontained"
    const val CHROME = "com.android.chrome"
    const val PAIRING = "_adb-tls-pairing._tcp"
    const val CONNECT = "_adb-tls-connect._tcp"

    /** Chrome's major version, or "" when it is not installed. */
    fun chromeVersion(ctx: Context): String = try {
        (ctx.packageManager.getPackageInfo(CHROME, 0).versionName ?: "").substringBefore('.')
    } catch (_: Exception) {
        ""
    }

    fun keyDir(ctx: Context) = File(ctx.filesDir, "adb")
    fun portFile(ctx: Context) = File(ctx.filesDir, "adb-port")
    fun paired(ctx: Context) = File(keyDir(ctx), "adbkey").exists()

    private fun agent(ctx: Context, vararg args: String): Pair<Int, String> {
        val bin = File(ctx.applicationInfo.nativeLibraryDir, "libuncontained_agent.so").path
        val p = ProcessBuilder(listOf(bin, "adb") + args).redirectErrorStream(true).start()
        val out = p.inputStream.bufferedReader().readText()
        return p.waitFor() to out.trim()
    }

    fun pair(ctx: Context, port: Int, code: String): Pair<Boolean, String> {
        val (rc, out) = agent(ctx, "pair", "-port", port.toString(), "-code", code, "-key-dir", keyDir(ctx).path,
            "-name", "uncontained@${Build.MODEL.replace(' ', '-')}")
        Log.i(TAG, "pair: $rc $out")
        return (rc == 0) to out
    }

    /**
     * Connects to adbd on the Wireless debugging port and runs `id`; on
     * success the port is kept for the agent. Exit code 3 means the phone
     * does not know the key.
     */
    fun check(ctx: Context, port: Int): Pair<Int, String> {
        val (rc, out) = agent(ctx, "exec", "-port", port.toString(), "-key-dir", keyDir(ctx).path, "id")
        Log.i(TAG, "adb check: $rc $out")
        if (rc == 0) portFile(ctx).writeText(port.toString())
        return rc to out
    }

    /** Ports of this device's adb services found over mDNS, by service type. */
    val ports = ConcurrentHashMap<String, Int>()
    private val listeners = mutableListOf<NsdManager.DiscoveryListener>()

    private fun isLocal(info: NsdServiceInfo): Boolean {
        val host = info.host ?: return false
        if (host.isLoopbackAddress) return true
        return NetworkInterface.getNetworkInterfaces().toList().any { i -> i.inetAddresses.toList().any { it == host } }
    }

    @Synchronized
    fun discover(ctx: Context) {
        if (listeners.isNotEmpty()) return
        val app = ctx.applicationContext
        val nsd = app.getSystemService(Context.NSD_SERVICE) as NsdManager
        for (type in listOf(PAIRING, CONNECT)) {
            val l = object : NsdManager.DiscoveryListener {
                override fun onDiscoveryStarted(t: String) {}
                override fun onDiscoveryStopped(t: String) {}
                override fun onStartDiscoveryFailed(t: String, e: Int) { Log.w(TAG, "nsd $t: $e") }
                override fun onStopDiscoveryFailed(t: String, e: Int) {}
                override fun onServiceLost(info: NsdServiceInfo) {
                    ports.remove(type)
                }
                @Suppress("DEPRECATION")
                override fun onServiceFound(info: NsdServiceInfo) {
                    nsd.resolveService(info, object : NsdManager.ResolveListener {
                        override fun onResolveFailed(i: NsdServiceInfo, e: Int) {}
                        override fun onServiceResolved(i: NsdServiceInfo) {
                            if (!isLocal(i)) return
                            ports[type] = i.port
                            Log.i(TAG, "found $type on port ${i.port}")
                            // A new connection port after Wireless debugging was
                            // turned back on: use it if our key still works.
                            if (type == CONNECT && paired(app) && portFile(app).readTextOrNull() != i.port.toString()) {
                                Thread { check(app, i.port) }.start()
                            }
                        }
                    })
                }
            }
            listeners += l
            nsd.discoverServices(type, NsdManager.PROTOCOL_DNS_SD, l)
        }
    }

    private fun File.readTextOrNull() = try { readText().trim() } catch (_: Exception) { null }
}
