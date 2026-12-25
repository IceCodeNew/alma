// A blank in a saved prompt, to fill in when it is used:
// "清理 {{branch name}} 分支". The desktop's rule (cmpPromptSlotAt). iOS:
// Chat/PromptBlank.swift.

package me.yetone.alma.chat

import androidx.compose.ui.text.TextRange

object PromptBlank {
    // Android's regex engine (ICU) rejects a bare "}", which the JVM's takes.
    private val blank = Regex("""\{\{[^\{\}\n]{1,80}\}\}""")

    /** The first blank of the [prompt] just put into [text]. The prompt is
     *  looked for from the end: a blank typed before it isn't its own. */
    fun first(prompt: String, text: String): TextRange? {
        val body = prompt.trim()
        if (body.isEmpty() || !blank.containsMatchIn(body)) return null
        val at = text.lastIndexOf(body)
        if (at < 0) return null
        val found = blank.find(text, at) ?: return null
        return TextRange(found.range.first, found.range.last + 1)
    }
}

/** Something in it is still to be filled in: picked, it waits in the field
 *  rather than being sent. */
val PromptInfo.hasBlank: Boolean get() = PromptBlank.first(content, content) != null
