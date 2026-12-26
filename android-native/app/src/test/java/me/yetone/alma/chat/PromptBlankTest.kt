package me.yetone.alma.chat

import androidx.compose.ui.text.TextRange
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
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

    @Test fun aPickedPromptTakesTheRunsPlace() {
        val at = ComposerTrigger.detect("please /rev")!!
        val waits = PickedPrompt(PromptInfo("1", "n", "review {{file}}"), "please /rev now", at)
        assertEquals("please review {{file}} now", waits.text)
        assertEquals(TextRange(14, 22), waits.blank?.range)
        val twice = PickedPrompt(PromptInfo("1", "n", "review {{file}}"), "/rev review {{file}}", ComposerTrigger.Slash("rev", 0))
        assertEquals("the one just picked", TextRange(7, 15), twice.blank?.range)
        val sent = PickedPrompt(PromptInfo("2", "n", "review the diff"), "please /rev", at)
        assertEquals("please review the diff", sent.text)
        assertNull("without a blank it is sent", sent.blank)
    }

    /** Its references are chips; the selection is for the text with them. */
    @Test fun aPickedPromptsReferences() {
        val picked = PickedPrompt(PromptInfo("1", "n", "Compare @[main.go](alma://file/m) with {{file}}"), "/", ComposerTrigger.Slash("", 0))
        assertEquals("Compare @main.go with {{file}}", picked.text)
        assertEquals(listOf("main.go"), picked.references.map { it.label })
        assertEquals("{{file}}", picked.text.substring(picked.blank!!.range.start, picked.blank!!.range.end))
    }

    /** As on the desktop (cmpSlashJoinTail). */
    @Test fun whatFollowsAPickStays() {
        assertEquals("ask " to " briefly", ComposerTrigger.At("no", 4).around("ask @no briefly"))
        assertEquals("a b", ComposerTrigger.join("a ", " b"))
        assertEquals("a b", ComposerTrigger.join("a", "b"))
        assertEquals("a\nb", ComposerTrigger.join("a", "\nb"))
        assertEquals("b", ComposerTrigger.join("", "b"))
        assertEquals("a ", ComposerTrigger.join("a ", ""))
    }
}
