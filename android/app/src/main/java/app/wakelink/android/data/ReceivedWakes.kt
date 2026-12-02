package app.wakelink.android.data

import android.content.Context
import android.content.SharedPreferences
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject

/**
 * A wake kept so its extras can be seen (and heard) later: one this phone
 * received ([ReceivedWakes]) or one this user sent ([SentWakes]).
 */
data class ArchivedWake(
    val triggerId: Long,
    /** Who sent it (received) or who it went to (sent). */
    val peer: String,
    val message: String?,
    /** "custom:<id>:<sha256>" of a recording/audio file, for [app.wakelink.android.sounds.SoundCache]; other sound keys aren't kept. */
    val sound: String? = null,
    /** Base64 content key of an end-to-end encrypted [sound]. */
    val soundKey: String? = null,
    /** "custom:<id>:<sha256>" of the picture, for [app.wakelink.android.sounds.ImageCache]. */
    val image: String?,
    /** Base64 content key of an end-to-end encrypted [image]. */
    val imageKey: String?,
    val at: Long,
    /** Received too late to ring (the phone was off): kept so the user knows someone tried. */
    val missed: Boolean = false,
)

/**
 * The most recent [ArchivedWake]s of one kind, newest first. Device-protected
 * like [SettingsRepository], since the alarm that records received ones can
 * ring before the first unlock.
 */
open class WakeArchive(context: Context, prefsName: String) {

    private val prefs: SharedPreferences = context.applicationContext.createDeviceProtectedStorageContext()
        .getSharedPreferences(prefsName, Context.MODE_PRIVATE)

    val all: Flow<List<ArchivedWake>> = observe { read(it) }

    /** Whether something arrived since the list was last opened. */
    val hasUnseen: Flow<Boolean> = observe { p ->
        (read(p).firstOrNull()?.at ?: 0) > p.getLong(KEY_SEEN_AT, 0)
    }

    suspend fun add(wake: ArchivedWake) = update { list ->
        (listOf(wake) + list.filterNot { it.triggerId == wake.triggerId }).take(MAX_ENTRIES)
    }

    suspend fun remove(triggerId: Long) = update { list -> list.filterNot { it.triggerId == triggerId } }

    suspend fun clear() = update { emptyList() }

    suspend fun markSeen() = withContext(Dispatchers.IO) {
        prefs.edit().putLong(KEY_SEEN_AT, System.currentTimeMillis()).commit()
    }

    private fun <T> observe(read: (SharedPreferences) -> T): Flow<T> = callbackFlow {
        trySend(read(prefs))
        val listener = SharedPreferences.OnSharedPreferenceChangeListener { p, _ -> trySend(read(p)) }
        prefs.registerOnSharedPreferenceChangeListener(listener)
        awaitClose { prefs.unregisterOnSharedPreferenceChangeListener(listener) }
    }.distinctUntilChanged()

    private suspend fun update(change: (List<ArchivedWake>) -> List<ArchivedWake>) = withContext(Dispatchers.IO) {
        synchronized(LOCK) {
            val array = JSONArray()
            change(read(prefs)).forEach { w ->
                array.put(
                    JSONObject()
                        .put("trigger_id", w.triggerId)
                        .put("from", w.peer) // "from" since 0.4: entries were received ones only
                        .putOpt("message", w.message)
                        .putOpt("sound", w.sound)
                        .putOpt("sound_key", w.soundKey)
                        .putOpt("image", w.image)
                        .putOpt("image_key", w.imageKey)
                        .put("received_at", w.at)
                        .put("missed", w.missed)
                )
            }
            prefs.edit().putString(KEY_ENTRIES, array.toString()).commit()
        }
    }

    private fun read(p: SharedPreferences): List<ArchivedWake> {
        val array = runCatching { JSONArray(p.getString(KEY_ENTRIES, null) ?: return emptyList()) }.getOrNull()
            ?: return emptyList()
        return (0 until array.length()).mapNotNull { i ->
            val o = array.optJSONObject(i) ?: return@mapNotNull null
            ArchivedWake(
                triggerId = o.optLong("trigger_id"),
                peer = o.optString("from"),
                message = o.optString("message").ifEmpty { null },
                sound = o.optString("sound").ifEmpty { null },
                soundKey = o.optString("sound_key").ifEmpty { null },
                image = o.optString("image").ifEmpty { null },
                imageKey = o.optString("image_key").ifEmpty { null },
                at = o.optLong("received_at"),
                missed = o.optBoolean("missed"),
            )
        }
    }

    private companion object {
        const val KEY_ENTRIES = "entries"
        const val KEY_SEEN_AT = "seen_at"
        const val MAX_ENTRIES = 30
        val LOCK = Any()
    }
}

/** Wakes this phone received that brought something to look at or listen to, or that came too late to ring. */
class ReceivedWakes(context: Context) : WakeArchive(context, "wakelink_received_de")

/** Wakes this user sent with a recording, picture or message, so they can see what they sent. */
class SentWakes(context: Context) : WakeArchive(context, "wakelink_sent_de")
