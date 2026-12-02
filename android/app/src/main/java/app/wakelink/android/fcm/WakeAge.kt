package app.wakelink.android.fcm

/**
 * How old a wake push may be and still ring. A phone that was switched off
 * (or had a flat battery) gets the push once it's back on, possibly hours
 * later; a sudden alarm then is only confusing. Matches the server's FCM
 * TTL (`wakeTTL` in server/internal/fcm/firebase.go), which makes FCM drop
 * such pushes itself -- this check covers pushes sent before that TTL existed
 * and servers that don't set it.
 */
const val MAX_WAKE_AGE_MS = 10 * 60 * 1000L

/**
 * Whether a push FCM sent at [sentAtMs] (RemoteMessage.sentTime) is too old to
 * ring at [nowMs]. An unknown send time (0) counts as fresh: never silence a
 * wake on a guess.
 */
fun isTooLateToRing(sentAtMs: Long, nowMs: Long): Boolean =
    sentAtMs > 0 && nowMs - sentAtMs > MAX_WAKE_AGE_MS
