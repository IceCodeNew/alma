package me.yetone.alma.chat

import androidx.activity.compose.BackHandler
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.text.TextRange
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.concurrent.CopyOnWriteArrayList
import me.yetone.alma.agents.AgentCommand
import me.yetone.alma.agents.AgentPendingTabView
import me.yetone.alma.agents.AgentRoute
import me.yetone.alma.agents.PendingTabs
import me.yetone.alma.app.AppModel
import me.yetone.alma.app.LocalApp
import me.yetone.alma.design.ProvideGlass
import me.yetone.alma.networking.Backend
import me.yetone.alma.networking.BackendSocket
import me.yetone.alma.networking.HttpResponse
import me.yetone.alma.networking.ThreadEvent
import me.yetone.alma.support.JsonValue
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/** A saved prompt picked from the "/" list, in the chat's composer and in a
 *  new Herdr tab's: its blank waits selected, and is filled in where it is. */
@RunWith(AndroidJUnit4::class)
class PromptPickTest {
    @get:Rule val rule = createComposeRule()

    /** A computer with three saved prompts and one file to mention. */
    private class Mac : Backend {
        override val displayName = "Mac mini"
        override val isEncrypted = true
        val searched = CopyOnWriteArrayList<String>()

        override suspend fun request(method: String, path: String, headers: Map<String, String>, body: ByteArray?): HttpResponse {
            val json = when (path.substringBefore('?')) {
                "/api/prompts" -> """[{"id":"1","name":"Summary","content":"Summarize {{file}} briefly"},
                    {"id":"2","name":"Asking","content":"Ask @{{person}} about it"},
                    {"id":"3","name":"Tidy","content":"Tidy the diff"}]"""
                "/api/skills" -> """{"skills":[]}"""
                "/api/plugins/commands" -> "[]"
                "/api/refs/kinds" -> """{"kinds":[{"kind":"file","label":"Files"}]}"""
                "/api/refs/search" -> {
                    searched += Regex("[?&]q=([^&]*)").find(path)?.groupValues?.get(1).orEmpty()
                    """{"results":[{"uri":"alma://file/notes","kind":"file","title":"notes.md"}]}"""
                }
                else -> return HttpResponse(404, mapOf("content-type" to "application/json"), "{}".toByteArray())
            }
            return HttpResponse(200, mapOf("content-type" to "application/json"), json.toByteArray())
        }

        override suspend fun stream(method: String, path: String, headers: Map<String, String>, body: ByteArray?) = throw IllegalStateException("offline")
        override suspend fun socket(path: String): BackendSocket = throw IllegalStateException("offline")
        override suspend fun shutdown() {}
    }

    private fun field() = rule.onNode(hasSetTextAction())
    private fun text() = field().fetchSemanticsNode().config.getOrNull(SemanticsProperties.EditableText)?.text
    private fun selection() = field().fetchSemanticsNode().config.getOrNull(SemanticsProperties.TextSelectionRange)
    private fun shown(what: String) = rule.onAllNodesWithText(what, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()
    private fun pick(row: String) {
        rule.waitUntil(5_000) { shown(row) }
        rule.onNodeWithText(row, useUnmergedTree = true).performClick()
        rule.waitForIdle()
    }

    private fun chat(): Mac {
        val mac = Mac()
        val app = AppModel()
        app.useBackendForTesting(mac)
        val model = ThreadModel.draft("picking", null, app, lazy = true)
        model.handle(ThreadEvent.local("thread_generating", JsonValue.parse("""{"isGenerating":false}""")!!))
        rule.setContent {
            BackHandler(true) {}
            CompositionLocalProvider(LocalApp provides app) { ProvideGlass { ChatView(app, model) } }
        }
        rule.waitForIdle()
        field().performClick()
        field().performTextInput("/")
        return mac
    }

    @Test fun aMentionFillsTheBlankAndTheRestStays() {
        val mac = chat()
        pick("Summary")
        assertEquals("Summarize {{file}} briefly", text())
        assertEquals(TextRange(10, 18), selection())
        field().performTextInput("@")
        pick("notes.md")
        assertEquals("what follows the blank is not searched for", listOf(""), mac.searched.toList())
        assertEquals("Summarize @notes.md briefly", text())
        assertEquals(TextRange(20), selection())
    }

    @Test fun anAtInThePromptOpensNoList() {
        val mac = chat()
        pick("Asking")
        assertEquals("Ask @{{person}} about it", text())
        assertEquals(TextRange(5, 15), selection())
        // Past the search's debounce.
        Thread.sleep(400)
        rule.waitForIdle()
        assertTrue("searched ${mac.searched}", mac.searched.isEmpty())
    }

    @Test fun oneWithoutABlankIsSent() {
        chat()
        pick("Tidy")
        rule.waitUntil(5_000) { text().isNullOrEmpty() }
    }

    /** The computer didn't answer for its prompts at the first "/": they are
     *  asked for again at the next, and one picked waits in the field. */
    @Test fun aNewTabsComposer() {
        var asked = 0
        val t = PendingTabs.begin(
            "alma", "", nav = null, lazy = true,
            loadCommands = { listOf(AgentCommand("review", "Look it over")) },
            loadPrompts = { asked += 1; if (asked == 1) null else listOf(PromptInfo("1", "Summary", "Summarize {{file}} briefly")) },
        ) { _, _, _ -> null }
        val app = AppModel()
        rule.setContent {
            CompositionLocalProvider(LocalApp provides app) { ProvideGlass { AgentPendingTabView(AgentRoute.NEW_PREFIX + t.id) } }
        }
        rule.waitForIdle()
        assertEquals("not before \"/\" is typed", 0, asked)
        field().performTextInput("/")
        rule.waitUntil(5_000) { shown("/review") }
        assertEquals(1, asked)
        assertTrue(!shown("Summary"))
        rule.runOnIdle { t.draft = "" }
        rule.waitForIdle()
        field().performTextInput("/")
        pick("Summary")
        assertEquals(2, asked)
        assertEquals("Summarize {{file}} briefly", text())
        assertEquals(TextRange(10, 18), selection())
        field().performTextInput("a.kt")
        rule.waitForIdle()
        assertEquals("Summarize a.kt briefly", t.draft)
        assertEquals("selected once", TextRange(14), selection())
        PendingTabs.clear()
    }
}
