// Android 16 Live Updates: an ongoing notification the system may promote
// to a chip in the status bar and the top of the lock screen, so a reply
// under way or an agent waiting on you is seen without opening the shade
// (Discord: fan, asking for HyperOS's island). Xiaomi's own Super Island
// takes a separate grant from Xiaomi; this is the platform's route.
//
// The system promotes only a notification that is ongoing, has a title,
// uses no style or BigText/Progress/Call, isn't colorized, and sits on a
// channel above IMPORTANCE_MIN; the user may still turn it off per app.

package me.yetone.alma.app

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.os.Build
import android.os.Bundle
import androidx.core.app.NotificationCompat
import me.yetone.alma.R

object LiveUpdate {
    // Notification.EXTRA_REQUEST_PROMOTED_ONGOING and EXTRA_SHORT_CRITICAL_TEXT
    // (API 36), set as Notification.Builder sets them.
    private const val EXTRA_PROMOTED = "android.requestPromotedOngoing"
    private const val EXTRA_CHIP = "android.shortCriticalText"

    /** Asks for promotion, with [chip] as the status-bar chip's few words. */
    fun request(b: NotificationCompat.Builder, chip: String?): NotificationCompat.Builder {
        if (Build.VERSION.SDK_INT < 36) return b
        return b.setSmallIcon(mark(Build.MANUFACTURER)).addExtras(Bundle().apply {
            putBoolean(EXTRA_PROMOTED, true)
            chip?.trim()?.takeIf { it.isNotEmpty() }?.let { putString(EXTRA_CHIP, it) }
        })
    }

    /** The mark in the chip, tinted by the system to one colour. Phone
     *  makers draw the chip as a black island with white ink, where a mark
     *  made for dark ink is a negative: white hair round a black face. There
     *  it is mascot_still, white with dark lines: her shirt is white, so the
     *  shoulders show too (the launcher's black dress is lost on the island
     *  and leaves a head without a body). A Pixel's chip is
     *  light with dark ink. */
    internal fun mark(maker: String): Int =
        if (maker.equals("Google", ignoreCase = true)) R.drawable.ic_stat_alma else R.drawable.ic_stat_alma_live

    /** The picture beside the card's words: the app icon the user chose.
     *  Only on Xiaomi's island, which puts the small mark there when there is
     *  none, and cuts it off (Discord: jwaitq). Others show the app's icon by
     *  themselves and would have it twice. */
    fun face(c: Context, maker: String = Build.MANUFACTURER): Bitmap? {
        if (!maker.equals("Xiaomi", ignoreCase = true)) return null
        val res = AppIconManager.current.pickerDrawableRes
        face?.let { (of, picture) -> if (of == res) return picture }
        return runCatching {
            val full = BitmapFactory.decodeResource(c.resources, res, BitmapFactory.Options().apply { inScaled = false; inSampleSize = 2 })
            Bitmap.createScaledBitmap(full, FACE_PX, FACE_PX, true)
        }.getOrNull()?.also { face = res to it }
    }

    private const val FACE_PX = 192
    @Volatile private var face: Pair<Int, Bitmap>? = null
}
