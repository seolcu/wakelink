package app.wakelink.android.sounds

import android.content.ContentValues
import android.content.Context
import android.media.MediaScannerConnection
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File

/** Copies a recording or audio file someone sent into the phone's Download/WakeLink folder. */
object SoundSaver {
    private const val FOLDER = "WakeLink"

    /** Android 9 and older need WRITE_EXTERNAL_STORAGE for this; newer ones need nothing. */
    val needsStoragePermission: Boolean get() = Build.VERSION.SDK_INT < Build.VERSION_CODES.Q

    /** [from] goes into the file name, so the saved file says whose voice it is. */
    suspend fun save(context: Context, file: File, from: String): Boolean = withContext(Dispatchers.IO) {
        runCatching {
            val format = sniffAudioFormat(ByteArray(12).also { buf -> file.inputStream().use { it.read(buf) } })
            val safeFrom = from.replace(Regex("[\\\\/:*?\"<>|\\p{Cntrl}]"), "_").trim().take(40)
            val name = "wakelink_${safeFrom.ifEmpty { "sound" }}_${System.currentTimeMillis()}.${format.extension}"
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val resolver = context.contentResolver
                val values = ContentValues().apply {
                    put(MediaStore.Downloads.DISPLAY_NAME, name)
                    put(MediaStore.Downloads.MIME_TYPE, format.mime)
                    put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/$FOLDER")
                    put(MediaStore.Downloads.IS_PENDING, 1)
                }
                val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values) ?: return@runCatching false
                try {
                    resolver.openOutputStream(uri)?.use { out -> file.inputStream().use { it.copyTo(out) } }
                        ?: error("no output stream")
                    resolver.update(uri, ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }, null, null)
                } catch (e: Exception) {
                    resolver.delete(uri, null, null)
                    throw e
                }
            } else {
                @Suppress("DEPRECATION")
                val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), FOLDER)
                dir.mkdirs()
                val target = File(dir, name)
                file.copyTo(target)
                MediaScannerConnection.scanFile(context, arrayOf(target.path), arrayOf(format.mime), null)
            }
            true
        }.getOrDefault(false)
    }
}
