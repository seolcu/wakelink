package app.wakelink.android.images

import android.content.ContentValues
import android.content.Context
import android.media.MediaScannerConnection
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File

/** Copies a received picture into the phone's gallery (Pictures/WakeLink). */
object ImageSaver {
    private const val FOLDER = "WakeLink"

    /** Android 9 and older need WRITE_EXTERNAL_STORAGE for this; newer ones need nothing. */
    val needsStoragePermission: Boolean get() = Build.VERSION.SDK_INT < Build.VERSION_CODES.Q

    suspend fun save(context: Context, file: File): Boolean = withContext(Dispatchers.IO) {
        runCatching {
            val format = sniffImageFormat(ByteArray(12).also { buf -> file.inputStream().use { it.read(buf) } })
            val name = "wakelink_${System.currentTimeMillis()}.${format.extension}"
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val resolver = context.contentResolver
                val values = ContentValues().apply {
                    put(MediaStore.Images.Media.DISPLAY_NAME, name)
                    put(MediaStore.Images.Media.MIME_TYPE, format.mime)
                    put(MediaStore.Images.Media.RELATIVE_PATH, "${Environment.DIRECTORY_PICTURES}/$FOLDER")
                    put(MediaStore.Images.Media.IS_PENDING, 1)
                }
                val uri = resolver.insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values) ?: return@runCatching false
                try {
                    resolver.openOutputStream(uri)?.use { out -> file.inputStream().use { it.copyTo(out) } }
                        ?: error("no output stream")
                    resolver.update(uri, ContentValues().apply { put(MediaStore.Images.Media.IS_PENDING, 0) }, null, null)
                } catch (e: Exception) {
                    resolver.delete(uri, null, null)
                    throw e
                }
            } else {
                @Suppress("DEPRECATION")
                val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_PICTURES), FOLDER)
                dir.mkdirs()
                val target = File(dir, name)
                file.copyTo(target)
                MediaScannerConnection.scanFile(context, arrayOf(target.path), arrayOf(format.mime), null)
            }
            true
        }.getOrDefault(false)
    }
}
