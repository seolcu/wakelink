package app.wakelink.android.images

/** An image format we may have in the cache, by what [sniffImageFormat] finds. */
enum class ImageFormat(val mime: String, val extension: String) {
    JPEG("image/jpeg", "jpg"),
    PNG("image/png", "png"),
    GIF("image/gif", "gif"),
    WEBP("image/webp", "webp"),
}

/**
 * Tells the format from a file's first bytes. Cached pictures are named by
 * hash with no extension, and uploads are JPEG unless they were kept as-is,
 * so anything unrecognised is treated as JPEG.
 */
fun sniffImageFormat(header: ByteArray): ImageFormat {
    fun startsWith(vararg bytes: Int, at: Int = 0) =
        header.size >= at + bytes.size && bytes.indices.all { header[at + it] == bytes[it].toByte() }
    return when {
        startsWith(0x47, 0x49, 0x46, 0x38) -> ImageFormat.GIF // "GIF8"
        startsWith(0x89, 0x50, 0x4E, 0x47) -> ImageFormat.PNG
        startsWith(0x52, 0x49, 0x46, 0x46) && startsWith(0x57, 0x45, 0x42, 0x50, at = 8) -> ImageFormat.WEBP // "RIFF....WEBP"
        else -> ImageFormat.JPEG
    }
}
