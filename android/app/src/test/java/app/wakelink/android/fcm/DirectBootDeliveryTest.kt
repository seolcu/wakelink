package app.wakelink.android.fcm

import org.junit.Test

class DirectBootDeliveryTest {
    /**
     * Before the first unlock after a reboot, FCM delivers only to the
     * direct-boot-aware receiver from firebase-messaging-directboot. Without
     * that artifact the directBootAware alarm path is never reached.
     */
    @Test
    fun directBootReceiverIsBundled() {
        Class.forName(
            "com.google.firebase.messaging.directboot.FirebaseMessagingDirectBootReceiver",
            false,
            javaClass.classLoader,
        )
    }
}
