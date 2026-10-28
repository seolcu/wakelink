package app.wakelink.android.images

import org.junit.Assert.assertEquals
import org.junit.Test

class ImageFormatTest {
    private fun bytes(vararg b: Int) = ByteArray(b.size) { b[it].toByte() }

    @Test
    fun recognisesKeptFormats() {
        assertEquals(ImageFormat.GIF, sniffImageFormat("GIF89a".toByteArray()))
        assertEquals(ImageFormat.PNG, sniffImageFormat(bytes(0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A)))
        assertEquals(ImageFormat.WEBP, sniffImageFormat("RIFF\u0000\u0000\u0000\u0000WEBP".toByteArray()))
        assertEquals(ImageFormat.JPEG, sniffImageFormat(bytes(0xFF, 0xD8, 0xFF, 0xE0)))
    }

    @Test
    fun fallsBackToJpeg() {
        assertEquals(ImageFormat.JPEG, sniffImageFormat(ByteArray(0)))
        assertEquals(ImageFormat.JPEG, sniffImageFormat("RIFF\u0000\u0000\u0000\u0000WAVE".toByteArray()))
    }
}
