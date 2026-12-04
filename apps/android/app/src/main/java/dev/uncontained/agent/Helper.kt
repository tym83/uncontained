package dev.uncontained.agent

import android.net.LocalSocket
import android.net.LocalSocketAddress
import java.io.InputStream
import java.io.OutputStream
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.security.MessageDigest
import kotlin.concurrent.thread

/**
 * Runs as the shell user, started with
 * `CLASSPATH=<apk> app_process /system/bin dev.uncontained.agent.Helper <port> <token>`
 * (see [ChromeHelper.startCommand]). Chrome serves DevTools on the abstract
 * socket chrome_devtools_remote and accepts only shell, root and itself, so
 * this process proxies it to 127.0.0.1:<port>. A client first sends the
 * token and a newline; the helper answers "OK" and then relays bytes both
 * ways, "NOCHROME" when Chrome's socket is not there, or closes the
 * connection on a wrong token.
 */
object Helper {
    @JvmStatic
    fun main(args: Array<String>) {
        val port = args[0].toInt()
        val token = args[1].toByteArray()
        val server = ServerSocket(port, 16, InetAddress.getByName("127.0.0.1"))
        try { java.io.File(ChromeHelper.PID_FILE).writeText(android.os.Process.myPid().toString()) } catch (_: Exception) {}
        System.out.println("uncontained helper listening on 127.0.0.1:$port")
        while (true) {
            val s = server.accept()
            thread(isDaemon = true) { serve(s, token) }
        }
    }

    private fun readLine(input: InputStream, max: Int): ByteArray? {
        val buf = java.io.ByteArrayOutputStream()
        while (buf.size() <= max) {
            val b = input.read()
            if (b < 0) return null
            if (b == '\n'.code) return buf.toByteArray()
            buf.write(b)
        }
        return null
    }

    private fun serve(s: Socket, token: ByteArray) {
        s.use { client ->
            client.soTimeout = 10_000
            val got = readLine(client.getInputStream(), 256) ?: return
            if (!MessageDigest.isEqual(got, token)) return
            client.soTimeout = 0
            val chrome = LocalSocket()
            try {
                chrome.connect(LocalSocketAddress("chrome_devtools_remote", LocalSocketAddress.Namespace.ABSTRACT))
            } catch (e: Exception) {
                val why = (e.message ?: e.javaClass.simpleName).replace('\n', ' ')
                client.getOutputStream().write("NOCHROME $why\n".toByteArray())
                return
            }
            client.getOutputStream().write("OK\n".toByteArray())
            chrome.use {
                val t = thread(isDaemon = true) { pipe(chrome.inputStream, client.getOutputStream()) }
                pipe(client.getInputStream(), chrome.outputStream)
                try { chrome.shutdownOutput() } catch (_: Exception) {}
                t.join(30_000)
            }
        }
    }

    private fun pipe(from: InputStream, to: OutputStream) {
        val buf = ByteArray(16 * 1024)
        try {
            while (true) {
                val n = from.read(buf)
                if (n < 0) break
                to.write(buf, 0, n)
                to.flush()
            }
        } catch (_: Exception) {
        }
    }
}
