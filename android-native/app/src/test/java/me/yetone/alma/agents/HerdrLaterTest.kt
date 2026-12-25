package me.yetone.alma.agents

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import me.yetone.alma.networking.Backend
import me.yetone.alma.networking.BackendSocket
import me.yetone.alma.networking.HttpResponse
import me.yetone.alma.relay.RelayResponseHead
import me.yetone.alma.relay.TunnelBody
import me.yetone.alma.support.JsonValue
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant

class HerdrLaterTest {
    private class FakeLaterBackend : Backend {
        override val displayName = "Test Mac"
        override val isEncrypted = false
        val later = LinkedHashMap<String, Long>()
        var failPut = false
        var lastPut: JsonValue? = null

        override suspend fun request(method: String, path: String, headers: Map<String, String>, body: ByteArray?): HttpResponse {
            if (path.startsWith("/api/herdr/later")) {
                if (method == "PUT") {
                    val parsed = body?.let { JsonValue.parse(it) }
                    lastPut = parsed
                    if (failPut) return HttpResponse(500, emptyMap(), ByteArray(0))
                    val tabsObj = parsed?.get("tabs")?.obj
                    if (tabsObj != null) {
                        later.clear()
                        for ((k, v) in tabsObj) {
                            v.long?.takeIf { it > 0 }?.let { later[k] = it }
                        }
                    } else {
                        val tab = parsed?.get("tab")?.string
                        val until = parsed?.get("until")?.long
                        if (tab != null) {
                            if (until != null && until > 0) later[tab] = until else later.remove(tab)
                        }
                    }
                }
                return HttpResponse(200, mapOf("content-type" to "application/json"), JsonValue.of("tabs" to later).encoded())
            }
            return HttpResponse(404, emptyMap(), ByteArray(0))
        }

        override suspend fun stream(method: String, path: String, headers: Map<String, String>, body: ByteArray?): Pair<RelayResponseHead, TunnelBody> {
            throw UnsupportedOperationException()
        }

        override suspend fun socket(path: String): BackendSocket {
            throw UnsupportedOperationException()
        }

        override suspend fun shutdown() {}
    }

    private fun snap(vararg tabIds: String): HerdrSnapshot {
        val tabs = tabIds.map { JsonValue.of("tab_id" to it, "workspace_id" to "w1", "label" to it, "agent_status" to "done") }
        val panes = tabIds.map { JsonValue.of("pane_id" to "p$it", "workspace_id" to "w1", "tab_id" to it, "agent" to "claude", "agent_status" to "done") }
        return HerdrSnapshot.from(JsonValue.of(
            "workspaces" to listOf(JsonValue.of("workspace_id" to "w1", "label" to "alma")),
            "tabs" to tabs, "panes" to panes,
        ))
    }

    @Test fun syncApplySetCancelAndRollback() {
        val backend = FakeLaterBackend()
        val model = AgentsModel(backend, CoroutineScope(Dispatchers.Unconfined))
        assertNull(model.later)

        val t1 = Instant.ofEpochMilli(1_900_000_000_000L)
        assertTrue(model.apply(JsonValue.of("type" to "later", "tabs" to mapOf("tab-1" to t1.toEpochMilli()))))
        assertEquals(t1, model.later?.get("tab-1"))

        val t2 = Instant.ofEpochMilli(1_900_003_600_000L)
        model.setLater("tab-2", t2)
        assertEquals(t2, model.later?.get("tab-2"))
        assertEquals(t2.toEpochMilli(), backend.later["tab-2"])

        model.setLater("tab-1", null)
        assertNull(model.later?.get("tab-1"))
        assertFalse(backend.later.containsKey("tab-1"))

        backend.failPut = true
        model.setLater("tab-fail", t2)
        assertNull(model.later?.get("tab-fail"))
        assertEquals(t2, model.later?.get("tab-2"))
    }

    @Test fun fleetScopesLaterAcrossComputers() {
        val b1 = FakeLaterBackend()
        val b2 = FakeLaterBackend()
        val m1 = AgentsModel(b1, CoroutineScope(Dispatchers.Unconfined)).apply { devShow(snap("t1"), live = true) }
        val m2 = AgentsModel(b2, CoroutineScope(Dispatchers.Unconfined)).apply { devShow(snap("t1"), live = true) }
        val t1 = Instant.ofEpochMilli(1_900_000_000_000L)
        val t2 = Instant.ofEpochMilli(1_900_007_200_000L)
        assertTrue(m1.apply(JsonValue.of("type" to "later", "tabs" to mapOf("t1" to t1.toEpochMilli()))))
        assertTrue(m2.apply(JsonValue.of("type" to "later", "tabs" to mapOf("t1" to t2.toEpochMilli()))))

        val fleet = AgentFleet(listOf(
            AgentFleet.Member("mac", "Mac", m1, null),
            AgentFleet.Member("studio", "Studio", m2, "studio"),
        ))
        val scopedT1 = HerdrScope.scoped("t1", "studio")
        assertTrue(fleet.keepsLater("t1"))
        assertTrue(fleet.keepsLater(scopedT1))
        assertEquals(t1, fleet.later?.get("t1"))
        assertEquals(t2, fleet.later?.get(scopedT1))

        val studioTab = fleet.snapshot.tab(scopedT1)!!
        fleet.setLater(studioTab, null)
        assertEquals(t1, m1.later?.get("t1"))
        assertNull(m2.later?.get("t1"))
    }
}
