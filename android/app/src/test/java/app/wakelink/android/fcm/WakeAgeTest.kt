package app.wakelink.android.fcm

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class WakeAgeTest {
    private val now = 1_800_000_000_000L

    @Test
    fun freshWakeRings() {
        assertFalse(isTooLateToRing(now - 5_000, now))
        assertFalse(isTooLateToRing(now - MAX_WAKE_AGE_MS, now))
    }

    @Test
    fun wakeHeldWhileThePhoneWasOffDoesNot() {
        assertTrue(isTooLateToRing(now - MAX_WAKE_AGE_MS - 1, now))
        assertTrue(isTooLateToRing(now - 3 * 60 * 60 * 1000L, now))
    }

    @Test
    fun unknownSendTimeOrClockAheadStillRings() {
        assertFalse(isTooLateToRing(0, now))
        assertFalse(isTooLateToRing(now + 60_000, now))
    }
}
