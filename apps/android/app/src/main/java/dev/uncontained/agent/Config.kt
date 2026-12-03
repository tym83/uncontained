package dev.uncontained.agent

import android.content.Context
import android.net.Uri
import android.os.Build
import android.util.Base64

/** What the agent needs to join: kept in private app storage. */
data class Config(val server: String, val token: String, val name: String, val ca: String) {
    val complete get() = server.isNotBlank() && token.isNotBlank()

    fun save(ctx: Context) {
        ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit()
            .putString("server", server).putString("token", token)
            .putString("name", name).putString("ca", ca).apply()
    }

    companion object {
        private const val PREFS = "uncontained"

        fun load(ctx: Context): Config {
            val p = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            return Config(
                p.getString("server", "") ?: "", p.getString("token", "") ?: "",
                p.getString("name", "") ?: defaultName(), p.getString("ca", "") ?: "",
            )
        }

        fun defaultName(): String =
            Build.MODEL.lowercase().replace(Regex("[^a-z0-9-]+"), "-").trim('-').ifEmpty { "android" }

        /** Parses uncontained://join?server=..&token=..&name=..[&ca=base64url PEM]. */
        fun fromLink(link: String): Config? {
            val u = Uri.parse(link.trim())
            if (u.scheme != "uncontained" || u.host != "join") return null
            val server = u.getQueryParameter("server") ?: return null
            val token = u.getQueryParameter("token") ?: return null
            val ca = u.getQueryParameter("ca")?.let {
                String(Base64.decode(it, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP))
            } ?: ""
            return Config(server, token, u.getQueryParameter("name") ?: defaultName(), ca)
        }
    }
}
