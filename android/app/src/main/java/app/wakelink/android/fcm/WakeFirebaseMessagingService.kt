package app.wakelink.android.fcm

import android.content.Intent
import androidx.core.content.ContextCompat
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import app.wakelink.android.R
import android.util.Log
import app.wakelink.android.WakeLinkApplication
import app.wakelink.android.alarm.AlarmForegroundService
import app.wakelink.android.alarm.RingingActivity
import app.wakelink.android.crypto.DeviceKeys
import app.wakelink.android.crypto.SealedWake
import app.wakelink.android.data.ArchivedWake
import app.wakelink.android.data.ReceivedWakes
import app.wakelink.android.data.SettingsRepository
import app.wakelink.android.data.isUserUnlocked
import app.wakelink.android.inbox.WakeMessageNotifier
import app.wakelink.android.sounds.SoundRef
import app.wakelink.android.sounds.parseSoundRef
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch

/**
 * Receives wake triggers. The server sends a data-only payload (no
 * "notification" key) on purpose -- this app, not the OS's default
 * notification-tray display, must decide exactly how to alert, which is
 * what lets it ring through silent mode / DND at all.
 */
class WakeFirebaseMessagingService : FirebaseMessagingService() {

    override fun onMessageReceived(message: RemoteMessage) {
        if (message.data["type"] != "wake_alarm") return
        val triggerId = message.data["trigger_id"]?.toLongOrNull() ?: return
        val intent = Intent(this, AlarmForegroundService::class.java).apply {
            putExtra(AlarmForegroundService.EXTRA_TRIGGER_ID, triggerId)
        }

        val sealed = message.data["sealed"]
        if (sealed != null) {
            // End-to-end encrypted: only this device's key opens it. Before the
            // first unlock that key is unavailable (or a stale key from before
            // a reinstall may have been used) -- ring anyway, just without the
            // sender's name and choices.
            val wake = if (isUserUnlocked(this)) SealedWake.open(sealed) { DeviceKeys.decrypt(this, it) } else null
            intent.putExtra(AlarmForegroundService.EXTRA_FROM_DISPLAY_NAME, wake?.from?.ifBlank { null } ?: getString(R.string.unknown_sender))
            if (wake != null) {
                intent.putExtra(AlarmForegroundService.EXTRA_SOUND, wake.sound)
                intent.putExtra(AlarmForegroundService.EXTRA_SOUND_KEY, wake.soundKey)
                intent.putExtra(AlarmForegroundService.EXTRA_IMAGE, wake.image)
                intent.putExtra(AlarmForegroundService.EXTRA_IMAGE_KEY, wake.imageKey)
                intent.putExtra(AlarmForegroundService.EXTRA_MESSAGE, wake.message?.take(SealedWake.MAX_MESSAGE_LENGTH))
            }
        } else {
            // From a sender whose app predates end-to-end encryption.
            intent.putExtra(AlarmForegroundService.EXTRA_FROM_DISPLAY_NAME, message.data["from_display_name"] ?: getString(R.string.unknown_sender))
            intent.putExtra(AlarmForegroundService.EXTRA_SOUND, message.data["sound"])
            intent.putExtra(AlarmForegroundService.EXTRA_IMAGE, message.data["image"])
        }
        if (isTooLateToRing(message.sentTime, System.currentTimeMillis())) {
            // Held by FCM while the phone was off or offline: ringing now,
            // maybe hours later, would only alarm the user for nothing.
            // Keep it in the received list and tell them quietly instead.
            Log.i(TAG, "wake $triggerId arrived ${(System.currentTimeMillis() - message.sentTime) / 1000}s late, not ringing")
            recordMissed(triggerId, message.sentTime, intent)
            return
        }
        // Must use startForegroundService (this runs from a background
        // context), and AlarmForegroundService must call startForeground()
        // within the OS's short post-start window.
        try {
            ContextCompat.startForegroundService(this, intent)
        } catch (e: Exception) {
            // Android 12+ refuses background foreground-service starts unless
            // the push kept its high priority (FCM can deprioritize it, and
            // some vendor battery savers block it outright). Never fail
            // silently: show a full-screen alarm notification instead, whose
            // activity starts the service from the foreground.
            Log.w(TAG, "couldn't start alarm service from push, falling back to full-screen notification", e)
            RingingActivity.showFallbackNotification(this, intent)
        }
    }

    private fun recordMissed(triggerId: Long, sentAt: Long, wake: Intent) {
        (application as WakeLinkApplication).appScope.launch {
            val showImages = SettingsRepository(applicationContext).showImages.first()
            val image = wake.getStringExtra(AlarmForegroundService.EXTRA_IMAGE)
                ?.takeIf { showImages && parseSoundRef(it) is SoundRef.Custom }
            val sound = wake.getStringExtra(AlarmForegroundService.EXTRA_SOUND)?.takeIf { parseSoundRef(it) is SoundRef.Custom }
            val missed = ArchivedWake(
                triggerId = triggerId,
                peer = wake.getStringExtra(AlarmForegroundService.EXTRA_FROM_DISPLAY_NAME) ?: getString(R.string.unknown_sender),
                message = wake.getStringExtra(AlarmForegroundService.EXTRA_MESSAGE)?.ifBlank { null },
                sound = sound,
                soundKey = wake.getStringExtra(AlarmForegroundService.EXTRA_SOUND_KEY)?.takeIf { sound != null },
                image = image,
                imageKey = wake.getStringExtra(AlarmForegroundService.EXTRA_IMAGE_KEY)?.takeIf { image != null },
                at = sentAt,
                missed = true,
            )
            ReceivedWakes(applicationContext).add(missed)
            WakeMessageNotifier.post(applicationContext, missed)
        }
    }

    override fun onNewToken(token: String) {
        // Before the first unlock WorkManager (credential-protected) isn't
        // usable; the token gets uploaded on unlock instead (see
        // WakeLinkApplication.onUserUnlocked).
        if (!isUserUnlocked(this)) return
        val request = OneTimeWorkRequestBuilder<TokenUploadWorker>()
            .setInputData(TokenUploadWorker.inputData(token))
            .build()
        WorkManager.getInstance(applicationContext).enqueue(request)
    }

    private companion object {
        const val TAG = "WakeFcm"
    }
}
