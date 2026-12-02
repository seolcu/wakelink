package app.wakelink.android.sounds

/** An audio format a sender's upload may be in, by what [sniffAudioFormat] finds. */
enum class AudioFormat(val mime: String, val extension: String) {
    M4A("audio/mp4", "m4a"),
    MP3("audio/mpeg", "mp3"),
    AAC("audio/aac", "aac"),
    OGG("audio/ogg", "ogg"),
    WAV("audio/wav", "wav"),
    FLAC("audio/flac", "flac"),
    AMR("audio/amr", "amr"),
}

/**
 * Tells the format from a file's first bytes, to name a saved copy. Cached
 * sounds are named by hash with no extension; recordings are MPEG-4 AAC, so
 * anything unrecognised is treated as that.
 */
fun sniffAudioFormat(header: ByteArray): AudioFormat {
    fun startsWith(text: String, at: Int = 0) =
        header.size >= at + text.length && text.indices.all { header[at + it] == text[it].code.toByte() }
    val b0 = header.getOrNull(0)?.toInt()?.and(0xFF)
    val b1 = header.getOrNull(1)?.toInt()?.and(0xFF)
    return when {
        startsWith("ftyp", at = 4) -> AudioFormat.M4A
        startsWith("OggS") -> AudioFormat.OGG
        startsWith("RIFF") && startsWith("WAVE", at = 8) -> AudioFormat.WAV
        startsWith("fLaC") -> AudioFormat.FLAC
        startsWith("#!AMR") -> AudioFormat.AMR
        startsWith("ID3") -> AudioFormat.MP3
        // MPEG audio frame sync: layer bits 00 mean ADTS AAC, anything else is MP1/2/3.
        b0 == 0xFF && b1 != null && b1 and 0xE0 == 0xE0 ->
            if (b1 and 0x06 == 0) AudioFormat.AAC else AudioFormat.MP3
        else -> AudioFormat.M4A
    }
}
