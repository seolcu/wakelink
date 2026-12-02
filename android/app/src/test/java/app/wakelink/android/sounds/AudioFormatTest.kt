package app.wakelink.android.sounds

import org.junit.Assert.assertEquals
import org.junit.Test

class AudioFormatTest {
    private fun bytes(vararg b: Int) = ByteArray(b.size) { b[it].toByte() }

    @Test
    fun recognisesCommonFormats() {
        assertEquals(AudioFormat.M4A, sniffAudioFormat("\u0000\u0000\u0000\u0018ftypM4A ".toByteArray()))
        assertEquals(AudioFormat.OGG, sniffAudioFormat("OggS\u0000\u0002".toByteArray()))
        assertEquals(AudioFormat.WAV, sniffAudioFormat("RIFF\u0000\u0000\u0000\u0000WAVE".toByteArray()))
        assertEquals(AudioFormat.FLAC, sniffAudioFormat("fLaC".toByteArray()))
        assertEquals(AudioFormat.AMR, sniffAudioFormat("#!AMR\n".toByteArray()))
        assertEquals(AudioFormat.MP3, sniffAudioFormat("ID3\u0004".toByteArray()))
        assertEquals(AudioFormat.MP3, sniffAudioFormat(bytes(0xFF, 0xFB, 0x90, 0x64)))
        assertEquals(AudioFormat.AAC, sniffAudioFormat(bytes(0xFF, 0xF1, 0x50, 0x80)))
    }

    @Test
    fun fallsBackToM4a() {
        assertEquals(AudioFormat.M4A, sniffAudioFormat(ByteArray(0)))
        assertEquals(AudioFormat.M4A, sniffAudioFormat("RIFF\u0000\u0000\u0000\u0000WEBP".toByteArray()))
    }
}
