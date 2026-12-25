package me.yetone.alma.chat

import androidx.compose.ui.text.TextRange
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** A picked prompt with a {{blank}} waits in the field with the first one
 *  selected; one without is sent as before (Discord: IceCodeNew). As on iOS. */
class PromptBlankTest {
    @Test fun theFirstBlankIsFound() {
        val t = "fix {{file}} on {{branch}}"
        assertEquals(TextRange(4, 12), PromptBlank.first(t, t))
    }

    /** The field counts UTF-16 units: the emoji are two and eleven, each of
     *  the Chinese characters one. */
    @Test fun emojiAndChineseBeforeTheBlank() {
        val t = "😀👨‍👩‍👧‍👦清理 {{branch name}} 分支"
        assertEquals(TextRange(16, 31), PromptBlank.first(t, t))
        val typed = "请🙏 清理 {{分支}}"
        val r = PromptBlank.first("清理 {{分支}}", typed)!!
        assertEquals("{{分支}}", typed.substring(r.start, r.end))
    }

    @Test fun aBlankTypedBeforeThePromptIsNotItsOwn() {
        assertEquals(TextRange(12, 19), PromptBlank.first("b {{two}}\n", "a {{one}} b {{two}}\n"))
    }

    @Test fun whatIsNoBlank() {
        for (t in listOf("", "  \n", "no blank", "{{}}", "{one}", "{{a\nb}}", "{{" + "x".repeat(81) + "}}")) {
            assertNull(t, PromptBlank.first(t, t))
        }
        assertNull(PromptBlank.first("{{a}}", "something else"))
    }

    @Test fun onlyAPromptWithoutABlankIsSentWhenPicked() {
        assertTrue(PromptInfo("1", "n", "review {{file}}").hasBlank)
        assertFalse(PromptInfo("2", "n", "review the diff").hasBlank)
    }
}
