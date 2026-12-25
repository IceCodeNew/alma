// Root screen: the thread list. Search, swipe actions, a new-chat button
// and a quiet connection line under the title. Port of Threads/ThreadsView.swift.

package me.yetone.alma.threads

import me.yetone.alma.design.lift
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.ui.graphics.graphicsLayer
import kotlinx.coroutines.CoroutineStart
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.expandVertically
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.material3.pulltorefresh.rememberPullToRefreshState
import androidx.compose.runtime.*
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.input.pointer.positionChange
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.layout.positionInWindow
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.unit.DpOffset
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import me.yetone.alma.personal.openBotDM
import me.yetone.alma.personal.personalOverview
import me.yetone.alma.support.DevFlags
import me.yetone.alma.agents.AgentRoute
import me.yetone.alma.app.AppModel
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.DisposableEffect
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.foundation.layout.offset
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.graphics.compositeOver
import me.yetone.alma.app.RouteBadge
import me.yetone.alma.artifacts.ScreenLiveModel
import me.yetone.alma.artifacts.ScreenLiveView
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import me.yetone.alma.app.recentChats
import me.yetone.alma.chat.ChatThread
import me.yetone.alma.chat.ChatView
import me.yetone.alma.chat.ComposerReferences
import me.yetone.alma.design.*
import me.yetone.alma.settings.Feature
import me.yetone.alma.settings.SettingsView
import me.yetone.alma.settings.shows
import me.yetone.alma.support.Defaults
import me.yetone.alma.support.Haptics

/** `key` is what Defaults keeps ("threads.layout"), the same words as iOS. */
enum class ThreadsLayout(val label: String, val key: String) {
    Recents("Recents", "recents"), Projects("Projects", "projects"), Gtd("GTD", "gtd");
    companion object { fun of(key: String?) = entries.firstOrNull { it.key == key } ?: Recents }
}

private val gutter = Theme.Spacing.gutter
/** Kept across launches: the split view's list as the reader left it. */
private const val SIDEBAR_PUT_AWAY = "threads.sidebarPutAway"
private val iconColumn = 24.dp
private val iconSpacing = 12.dp
private val cardGap = 12.dp

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ThreadsView(app: AppModel) {
    val pairingId = app.pairing?.id
    val safeMode = me.yetone.alma.support.LaunchGuard.safeMode
    val hasLiveThread: (String) -> Boolean = { id -> app.openThreadModel(id) != null }
    val fallback = remember(pairingId) {
        if (app.consumeNavRestore() && !safeMode && !DevFlags.isDevLaunch &&
            app.requestedThreadId == null && app.pendingIntent == null && app.composerIntent == null
        ) {
            app.stageSubagentRestore(NavRestore.loadSubagent(pairingId))
            NavRestore.load(pairingId)?.also {
                me.yetone.alma.settings.LaunchPage.launched = true
            }
        } else {
            null
        }
    }
    val path = rememberNavPath(
        initial = { NavRestore.sanitizeIds(fallback?.ids.orEmpty(), safeMode, hasLiveThread) },
        restore = { NavRestore.sanitizeIds(it, safeMode, hasLiveThread) },
    )
    // Two columns in a window of regular width (a tablet, an open foldable):
    // the list beside the open page, as on an iPad.
    val wide = me.yetone.alma.design.isRegularWidth()
    // Home is the personal conversation (search opens this list); off, or
    // in two columns, the list is home as before.
    val personalOn = Defaults.string("home.personal") != "false"
    // Safe mode (LaunchGuard) opens on the list: Alma's conversation may be
    // what crashed.
    // herdr is set up on the computer and not turned off in Use: the
    // phone's own (Settings → Use), else the computer's.
    // Alma, herdr or both, as last seen on this computer until this
    // launch's settings and herdr's answer are in: the app opens on the page
    // it will stay on, not Alma's with every tab and then a jump (Discord:
    // royce). Never seen: Alma's, as before herdr answers.
    val use = me.yetone.alma.settings.PhoneUse
    val shownKey = use.shownKey(pairingId)
    var shownKept by remember(shownKey) { mutableStateOf(Defaults.string(shownKey)) }
    val shownLive = if (use.choice == use.COMPUTER && !app.settingsKnown) null else use.shown(app.settings, app.agents?.available)
    LaunchedEffect(shownKey, shownLive) {
        if (shownLive != null && shownLive != shownKept) { shownKept = shownLive; Defaults.set(shownKey, shownLive) }
    }
    val shown = shownLive ?: shownKept ?: use.ALMA
    val herdrShown = shown != use.ALMA
    // Use herdr only (the phone's, or the computer's, desktop hds_off.go;
    // Discord: royce): the phone opens on herdr and has no Alma side. Only
    // while herdr is there to show, so the app never opens on nothing.
    val herdrOnly = shown == use.HERDR
    val personalHome = !wide && personalOn && !safeMode && !herdrOnly
    // Two columns (a tablet, a foldable open like a book): the list stays
    // home and the personal conversation is its first row, so it is never
    // out of reach.
    val personalEntryShown = wide && personalOn
    // The id is stored when the personal page first opens. Beside the list
    // nothing opens it at launch, so ask the computer which conversation is
    // Alma's (a read) rather than listing it as a plain chat until tapped.
    var fetchedPersonal by remember(app.pairing?.id) { mutableStateOf<String?>(null) }
    val personalId = if (personalOn) me.yetone.alma.personal.PersonalThread.devThread
        ?: me.yetone.alma.personal.PersonalThread.stored(app.pairing?.id) ?: fetchedPersonal else null
    LaunchedEffect(personalEntryShown, app.pairing?.id, app.api) {
        if (!personalEntryShown || personalId != null) return@LaunchedEffect
        val api = app.api ?: return@LaunchedEffect
        val id = runCatching { api.personalOverview()?.threadId }.getOrNull() ?: return@LaunchedEffect
        me.yetone.alma.personal.PersonalThread.store(id, app.pairing?.id)
        fetchedPersonal = id
    }
    var query by remember { mutableStateOf("") }
    var searchFocused by remember { mutableStateOf(false) }
    // The split view's list can be put away, for a foldable held upright or
    // a small tablet in portrait where a 300dp column is half the screen.
    // Kept across launches: it is how the reader likes this window.
    var listPutAway by remember { mutableStateOf(Defaults.bool(SIDEBAR_PUT_AWAY)) }
    fun putAwayList(away: Boolean) {
        Haptics.selection()
        listPutAway = away
        Defaults.set(SIDEBAR_PUT_AWAY, away)
    }
    var reordering by remember { mutableStateOf(false) }
    var creatingProject by remember { mutableStateOf(false) }
    /** The project whose More Folders sheet is open. */
    var foldersOf by remember { mutableStateOf<String?>(null) }
    // The computer's screen, in a sheet (3777afab: Control Computer beside Settings).
    var desktop by remember { mutableStateOf<ScreenLiveModel?>(null) }
    // Kept-alive phone dual-pane host (Alma chats | herdr agents): switching
    // slides smoothly in graphicsLayer without pushing/popping or tearing down
    // either list.
    var phoneSide by rememberSaveable(
        stateSaver = Saver(
            save = { it.name },
            restore = { name ->
                if (!safeMode && name == SidebarSide.Herdr.name) SidebarSide.Herdr else SidebarSide.Alma
            },
        ),
    ) { mutableStateOf(if (safeMode) SidebarSide.Alma else (fallback?.side ?: if (herdrOnly) SidebarSide.Herdr else SidebarSide.Alma)) }
    var herdrWarmed by remember { mutableStateOf(phoneSide == SidebarSide.Herdr) }
    var draggingSide by remember { mutableStateOf(false) }
    val sideSlide = remember { Animatable(if (phoneSide == SidebarSide.Herdr) 1f else 0f) }
    LaunchedEffect(pairingId, path.ids, phoneSide) {
        if (DevFlags.isDevLaunch) return@LaunchedEffect
        val ids = NavRestore.persistableIds(path.ids) { id -> app.openThreadModel(id)?.threadId }
        NavRestore.save(pairingId, ids, phoneSide)
        val savedSub = NavRestore.loadSubagent(pairingId)
        val personalId = me.yetone.alma.personal.PersonalThread.stored(pairingId)
        if (savedSub != null && !NavRestore.subagentMatchesRoute(savedSub.route, ids, personalId)) {
            NavRestore.clearSubagent(pairingId)
        }
    }
    // Another computer picked while the chat list was open: its list, not
    // its home (this view is new for each computer). Discord: Been.
    LaunchedEffect(Unit) {
        if (app.landOnChatList) {
            app.landOnChatList = false
            if (personalHome && path.ids.isEmpty()) path.set(listOf(me.yetone.alma.personal.PersonalRoute.THREADS))
        }
    }
    LaunchedEffect(path.ids) { app.chatListOpen = path.ids.firstOrNull() == me.yetone.alma.personal.PersonalRoute.THREADS }
    // A phone's chat list is a page over Alma's conversation; unfolded to two
    // columns the list is the left column, so that page goes, or the right
    // side drew a second list beside it (Discord: ɴᴇᴋᴏ, Galaxy Z Fold 7).
    if (wide && path.ids.firstOrNull() == me.yetone.alma.personal.PersonalRoute.THREADS) {
        SideEffect { if (path.ids.firstOrNull() == me.yetone.alma.personal.PersonalRoute.THREADS) path.set(path.ids.drop(1)) }
    }
    LaunchedEffect(Unit) {
        when (DevFlags.env("ALMA_DEV_SCREEN")) {
            "settings", "features", "addmac", "appicon", "voiceinput", "termfont", "scheme", "connlog" -> app.settingsOpen = true
            "projectorder" -> reordering = true
            "newproject" -> creatingProject = true
            // ALMA_DEV_PROJECT_FOLDERS=<project id>: its More Folders sheet, for a headless run.
            "projectfolders" -> foldersOf = DevFlags.env("ALMA_DEV_PROJECT_FOLDERS") ?: "*"
            "agents" -> path.push(AgentRoute.HOME)
        }
        // ALMA_DEV_AGENTS: start on the herdr list (iOS's name for it).
        if (path.isEmpty && DevFlags.env("ALMA_DEV_AGENTS") != null) path.push(AgentRoute.HOME)
        DevFlags.env("ALMA_DEV_PANE")?.takeIf { it.isNotEmpty() }?.let { path.push(AgentRoute.HOME); path.push(AgentRoute.pane(it)) }
        // `direct` / `relay` pin the road glyph (RouteTitle.kt), not a page.
        DevFlags.env("ALMA_DEV_ROUTE")?.takeIf { it.isNotEmpty() && it != "direct" && it != "relay" }?.let { path.push(AgentRoute.HOME); path.push(it) }
    }
    var rename by remember { mutableStateOf(RenameDraft()) }
    var picking by remember { mutableStateOf<Set<String>?>(null) }
    var layout by remember {
        // Dev: ALMA_DEV_LAYOUT=projects|recents|gtd opens on that tab without touching the saved choice.
        val dev = DevFlags.env("ALMA_DEV_LAYOUT")
        mutableStateOf(ThreadsLayout.of(dev ?: Defaults.string("threads.layout")))
    }
    var collapsed by remember { mutableStateOf(Defaults.stringList("threads.collapsedProjects")?.toSet() ?: emptySet()) }
    // Each project's chat filters (ProjectChatFilter), kept per phone.
    var projectFilters by remember { mutableStateOf(ProjectChatFilter.decode(Defaults.string(ProjectChatFilter.KEY))) }
    // The projects the Projects layout keeps to, as the desktop sidebar's
    // footer filter (Discord: EC); empty shows them all.
    /** Where Projects was scrolled to (first item, its offset), and the
     *  layout the list was last placed for (Discord: Been). */
    var projectsPlace by remember { mutableStateOf<Pair<Int, Int>?>(null) }
    var placedLayout by remember { mutableStateOf(layout) }
    var projectScope by remember { mutableStateOf(Defaults.string("threads.projectScope").orEmpty().split(',').filter { it.isNotEmpty() }.toSet()) }
    var scopeMenu by remember { mutableStateOf(false) }
    // The Mac sidebar's workspace the Projects layout keeps to ("" for
    // all): the strip under the layout switch (Discord: EC).
    var spaceId by remember { mutableStateOf(Defaults.string("threads.space").orEmpty()) }
    val spacesNow = app.settings.spaces
    val currentSpace = spacesNow.firstOrNull { it.id == spaceId }
    val pickSpace = { id: String ->
        Haptics.selection()
        spaceId = id; Defaults.set("threads.space", id)
        // A workspace replaces any one-off pick from the menu, as on the desktop.
        projectScope = emptySet(); Defaults.set("threads.projectScope", "")
    }
    // Cards unfolded past the recent five, for this look at the list only.
    var revealed by remember { mutableStateOf(emptySet<String>()) }
    var refreshing by remember { mutableStateOf(false) }
    var refreshRound by remember { mutableStateOf(0) }
    var newMenu by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val context = LocalContext.current

    /** The stack for a chat opened while the chat list is showing. On a
     *  phone whose home is Alma's conversation the list is a page over it:
     *  the chat goes over the list, so Back returns to Recents, Projects or
     *  GTD, not to home (Discord: deentu). As iOS's `overList`. */
    fun overList(id: String): List<String> {
        val list = me.yetone.alma.personal.PersonalRoute.THREADS
        return if (personalHome && path.ids.firstOrNull() == list) listOf(list, id) else listOf(id)
    }

    fun openRequestedThread() {
        val id = app.requestedThreadId ?: return
        app.requestedThreadId = null
        val push = app.requestedPush
        app.requestedPush = false
        app.settingsOpen = false
        // Already open (the reply's notification, tapped after waiting on
        // the chat with the phone locked): stay where it is, the way back
        // with it. Made the one page over home, Back skipped the list.
        val open = path.ids.indexOf(id)
        if (open >= 0) {
            val kept = path.ids.take(open + 1)
            if (path.ids != kept) path.set(kept)
            return
        }
        // Opened from a page (a card in Alma's conversation): over that
        // page, so Back returns to it.
        if (push) {
            if (path.ids.lastOrNull() != id) path.push(id)
            return
        }
        // The personal conversation is home itself, not a page over it.
        if (personalHome && id == personalId) {
            if (!path.isEmpty) path.set(emptyList())
            return
        }
        // Beside the list it is the pinned Alma row's page.
        if (personalEntryShown && id == personalId) {
            val home = listOf(me.yetone.alma.personal.PersonalRoute.HOME)
            if (path.ids != home) path.set(home)
            return
        }
        // herdr's list itself (All Computers, from the device menu): as
        // the switch over the list opens it.
        if (id == AgentRoute.HOME) {
            if (!wide) {
                herdrWarmed = true
                phoneSide = SidebarSide.Herdr
                val base = if (personalHome) listOf(me.yetone.alma.personal.PersonalRoute.THREADS) else emptyList()
                if (path.ids != base) path.set(base)
            } else {
                val target = agentsPath(path.ids, overList = personalHome)
                if (path.ids != target) path.set(target)
            }
            return
        }
        val overAgents = id.startsWith(AgentRoute.PANE_PREFIX) || id == AgentRoute.SPACES || id == AgentRoute.ALL_AGENTS ||
            id == AgentRoute.BOARDS || id == AgentRoute.LEGION || id.startsWith(AgentRoute.BOARD_PREFIX)
        val target = if (overAgents) listOf(AgentRoute.HOME, id) else overList(id)
        if (path.ids != target) path.set(target)
    }
    LaunchedEffect(app.requestedThreadId) { openRequestedThread() }
    // A reply's compose link (support/ComposeLink.kt): its chat opens over
    // the page it was tapped on, so Back returns there, with the words in
    // its composer after any draft of its own, to read and send. As iOS.
    LaunchedEffect(app.composeLink) {
        val c = app.composeLink ?: return@LaunchedEffect
        app.composeLink = null
        app.settingsOpen = false
        val last = path.ids.lastOrNull()
        val here = when {
            last != null && app.openThreadModel(last) != null -> last
            path.isEmpty && personalHome || last == me.yetone.alma.personal.PersonalRoute.HOME -> personalId
            else -> null
        }
        val id = when (val t = c.target) {
            me.yetone.alma.support.ComposeLink.Target.New -> app.newDraftThread()
            is me.yetone.alma.support.ComposeLink.Target.Thread -> t.id
            me.yetone.alma.support.ComposeLink.Target.Here -> here ?: app.newDraftThread()
        }
        if (c.text.isNotEmpty()) app.shareDraft = me.yetone.alma.chat.ShareDraft(id, c.text)
        // The chat on screen takes the words where it is.
        if (id == here) return@LaunchedEffect
        app.requestedPush = true
        app.requestedThreadId = id
    }
    // A launcher shortcut or Home Screen widget lands on its page, whatever
    // was open, the way a tapped notification does. New Chat focuses the
    // draft composer; Alma / Voice open Alma's conversation (and focus or listen).
    LaunchedEffect(app.pendingIntent) {
        val p = app.pendingIntent ?: return@LaunchedEffect
        app.pendingIntent = null
        if (p.expired) return@LaunchedEffect
        app.settingsOpen = false
        when (p.action) {
            me.yetone.alma.app.PendingShortcut.Action.NewChat -> {
                path.set(listOf(app.newDraftThread()))
                app.composerIntent = p
            }
            me.yetone.alma.app.PendingShortcut.Action.PersonalChat,
            me.yetone.alma.app.PendingShortcut.Action.VoiceChat -> {
                if (personalHome) {
                    if (!path.isEmpty) path.set(emptyList())
                } else {
                    val home = listOf(me.yetone.alma.personal.PersonalRoute.HOME)
                    if (path.ids != home) path.set(home)
                }
                app.composerIntent = p
            }
            me.yetone.alma.app.PendingShortcut.Action.Agents -> {
                if (!wide) {
                    herdrWarmed = true
                    phoneSide = SidebarSide.Herdr
                    val base = if (personalHome) listOf(me.yetone.alma.personal.PersonalRoute.THREADS) else emptyList()
                    if (path.ids != base) path.set(base)
                } else {
                    val target = agentsPath(path.ids, overList = personalHome)
                    if (path.ids != target) path.set(target)
                }
            }
        }
    }
    // Set to open on herdr, a cold launch goes straight to the agent that
    // was open last, over herdr's list (back leads there).
    LaunchedEffect(Unit) {
        if (me.yetone.alma.settings.LaunchPage.launched) return@LaunchedEffect
        me.yetone.alma.settings.LaunchPage.launched = true
        val page = Defaults.string(me.yetone.alma.settings.LaunchPage.KEY)
        if (page != me.yetone.alma.settings.LaunchPage.HERDR && page != me.yetone.alma.settings.LaunchPage.CHATS) return@LaunchedEffect
        // herdr is no launch page while the phone uses Alma only.
        if (page == me.yetone.alma.settings.LaunchPage.HERDR && shown == use.ALMA) return@LaunchedEffect
        if (me.yetone.alma.support.LaunchGuard.safeMode) return@LaunchedEffect
        if (app.requestedThreadId != null || app.pendingIntent != null || app.composerIntent != null || !path.isEmpty) return@LaunchedEffect
        // Set to Chats: the chat list over Alma's conversation (Discord: flydreamu2).
        if (page == me.yetone.alma.settings.LaunchPage.CHATS) {
            if (personalHome) path.set(listOf(me.yetone.alma.personal.PersonalRoute.THREADS))
            return@LaunchedEffect
        }
        val last = Defaults.string(me.yetone.alma.settings.LaunchPage.LAST_AGENT_KEY).orEmpty()
        if (!wide) {
            herdrWarmed = true
            phoneSide = SidebarSide.Herdr
            sideSlide.snapTo(1f)
            val base = if (personalHome) listOf(me.yetone.alma.personal.PersonalRoute.THREADS) else emptyList()
            path.set(base + (if (last.isEmpty()) emptyList() else listOf(last)))
        } else {
            path.set(listOf(AgentRoute.HOME) + (if (last.isEmpty()) emptyList() else listOf(last)))
        }
    }
    LaunchedEffect(path.ids, phoneSide) {
        val ids = path.ids
        val home = ids.indexOf(AgentRoute.HOME)
        val last = when {
            home >= 0 -> ids.drop(home).lastOrNull { it.startsWith(AgentRoute.PANE_PREFIX) || it.startsWith(AgentRoute.TAB_PREFIX) } ?: ""
            !wide && phoneSide == SidebarSide.Herdr -> ids.lastOrNull { it.startsWith(AgentRoute.PANE_PREFIX) || it.startsWith(AgentRoute.TAB_PREFIX) } ?: ""
            else -> return@LaunchedEffect
        }
        Defaults.set(me.yetone.alma.settings.LaunchPage.LAST_AGENT_KEY, last)
    }
    // Animate the kept-alive Alma <-> herdr dual-pane slide smoothly on tap or
    // drag release (runs strictly in graphicsLayer with zero recompositions).
    LaunchedEffect(phoneSide, draggingSide) {
        if (draggingSide) return@LaunchedEffect
        val target = if (phoneSide == SidebarSide.Herdr) 1f else 0f
        if (kotlin.math.abs(sideSlide.value - target) > 0.001f) {
            sideSlide.animateTo(target, iosSpring(0.32, 1.0))
        }
    }
    // Pre-warm the off-screen herdr list once after the chats list settles so
    // even the very first Alma -> herdr switch is instantaneous.
    LaunchedEffect(wide, herdrShown) {
        if (wide || !herdrShown || herdrWarmed) return@LaunchedEffect
        delay(350)
        herdrWarmed = true
    }
    // Use herdr only, set on the computer (or once its settings arrive):
    // herdr's list is home; Alma's conversation and list are not shown.
    // Alma only: back to her side.
    LaunchedEffect(shown, wide) {
        if (shown == use.ALMA && !wide && phoneSide == SidebarSide.Herdr) phoneSide = SidebarSide.Alma
        if (!herdrOnly) return@LaunchedEffect
        if (!wide) {
            herdrWarmed = true
            phoneSide = SidebarSide.Herdr
            if (path.ids.firstOrNull() == me.yetone.alma.personal.PersonalRoute.THREADS) path.cut { set(ids.drop(1)) }
        } else if (path.isEmpty) {
            path.set(listOf(AgentRoute.HOME))
        }
    }

    // The list went off screen (a chat pushed over it on a phone, the agents
    // list in its place): back within a minute the cards stay as they were;
    // later, every card folds back to the recent five.
    val listCovered = if (personalHome) path.ids.firstOrNull() != me.yetone.alma.personal.PersonalRoute.THREADS || path.ids.size > 1
        else path.ids.isNotEmpty() && (!wide || path.ids.first() == AgentRoute.HOME)
    var revealCoveredAt by remember { mutableStateOf<Long?>(null) }
    LaunchedEffect(listCovered) {
        if (listCovered) {
            if (revealCoveredAt == null) revealCoveredAt = System.currentTimeMillis()
        } else {
            if (!ThreadGrouping.keepsRevealed(revealCoveredAt) && revealed.isNotEmpty()) revealed = emptySet()
            revealCoveredAt = null
        }
    }
    fun toggleRevealed(id: String) {
        Haptics.selection()
        revealed = if (id in revealed) revealed - id else revealed + id
    }

    val projects = ThreadGrouping.ordered(app.projectWorkspaces, app.projectOrder, { it.id }, { it.displayName })
    val searching = query.isNotBlank()
    val workspacesNow = app.workspaces
    // Bots and Rooms on top of the list (BotsSidebar.kt): their chats are
    // there, so the list under them leaves those out. Read through a derived
    // state: a room at work changes its rooms often, and that alone must not
    // run the page again (postmortem/414).
    val hubIds by remember(app) {
        derivedStateOf {
            val b = app.bots
            if (BotsSidebar.shows(b.supported, b.loaded, b.bots)) BotsSidebar.cardThreadIds(b.bots, b.rooms) else null
        }
    }
    val botsListed = !searching && hubIds != null
    // Hidden (settings/Features.kt), the bots' chats still stay out of the
    // list under them, as on the desktop.
    val botsShown = botsListed && app.settings.shows(Feature.Bots)
    // A picked workspace's projects still on this computer (none left keeps
    // the list to nothing, as the desktop does), else the menu's.
    val scopeNow = if (searching) emptySet() else currentSpace?.let { sp ->
        val known = workspacesNow.mapTo(HashSet()) { it.id } + ThreadGrouping.UNCATEGORIZED
        sp.projects.filter { it in known }.toSet().ifEmpty { setOf("\u0000none") }
    } ?: projectScope
    // Everything that walks every chat. Never read `app.threads` in this
    // page: with agents at work it changes many times a second, and each
    // change ran the whole page again, under an open chat too
    // (postmortem/414).
    val pace = remember { ListPace() }
    SideEffect { pace.cover(listCovered || (!wide && phoneSide == SidebarSide.Herdr && !draggingSide)) }
    val shape = rememberListShape(
        app,
        ListShape.Pick(
            pairingId = pairingId,
            edits = app.listEdits,
            query = query,
            layout = layout,
            hiddenId = if (personalEntryShown) personalId else null,
            favorites = app.pendingFavorites,
            showLeadUnread = app.showLeadChildrenInUnread,
            scope = scopeNow,
            projectOrder = app.projectOrder,
            threadOrder = app.settings.projectThreadOrder,
            threadSort = app.projectThreadSort,
            projectsSort = ChatSortPrefs.projects(app),
            gtdSort = ChatSortPrefs.gtd,
            hubIds = if (botsListed) hubIds.orEmpty() else emptySet(),
        ),
        pace,
    )
    // The newest chats' copies, decoded ahead in the background: opening
    // one then shows it at once without reading a file in the tap's frame
    // (postmortem/378).
    LaunchedEffect(pairingId, shape.warmIds) {
        kotlinx.coroutines.delay(800)
        me.yetone.alma.chat.ThreadCache.forPairing(pairingId)?.prewarm(shape.warmIds)
    }
    // Replies that ended while their chat was closed are newest on top.
    val needsYou = shape.needsYou
    val replies = shape.replies
    val filtered = shape.filtered
    val groups = shape.groups
    val gtd = shape.gtd
    val pinned = shape.pinned
    val backgroundCount = shape.backgroundCount
    val archivedCount = shape.archivedCount
    val showsGroups = layout == ThreadsLayout.Gtd || (layout == ThreadsLayout.Projects && (shape.anyProjectChat || scopeNow.isNotEmpty()))
    // A Lead's chats folded under it, as the desktop sidebar's: the
    // computer's switch is the default, a Lead's chevron flips that one
    // (Discord: jym). A search lists every match.
    val leadFold = remember(app) { LeadFold(app) }
    val leadFlips = leadFold.flips
    val foldLeadDefault = app.foldLeadThreads
    // The open chat is kept in its fold and filter only beside the list
    // (wide): on a phone the chat covers the list, and reading the path
    // here (or in the LazyColumn's content, which Compose runs inside a
    // derived state) rebuilt every row on each push and pop (postmortem/384).
    val openIdNow = if (wide) path.ids.firstOrNull() else null
    fun foldLeads(items: List<ThreadGrouping.NestedThread>) =
        if (searching) items.map { if (it.kids > 0) it.copy(kids = 0) else it } else ThreadGrouping.foldLeads(items, leadFold::folded, openIdNow)
    val nestedFiltered = remember(shape, leadFlips, foldLeadDefault, openIdNow) { foldLeads(shape.nested) }
    val nestedGroups = remember(shape, leadFlips, foldLeadDefault, openIdNow) { shape.nestedGroups.mapValues { foldLeads(it.value) } }
    val nestedGtd = remember(shape, leadFlips, foldLeadDefault, openIdNow) { shape.nestedGtd.mapValues { foldLeads(it.value) } }
    fun isFolded(g: ThreadGrouping.Group) = collapsed.contains(g.id) && !searching

    fun setProjectFilter(id: String, f: Int) {
        Haptics.selection()
        val known = app.workspaces.mapTo(HashSet()) { it.id }
        projectFilters = (projectFilters + (id to f)).filter { it.value != 0 && it.key in known }
        Defaults.set(ProjectChatFilter.KEY, ProjectChatFilter.encode(projectFilters))
    }

    fun setCollapsed(id: String, on: Boolean) {
        Haptics.selection()
        collapsed = if (on) collapsed + id else collapsed - id
        // Reopened, the card starts again from the recent five.
        if (on) revealed = revealed - id
        Defaults.setStringList("threads.collapsedProjects", collapsed.sorted())
    }

    /** [nested] (gathered) as rows with the computer's thread groups,
     *  cut to [shown] (a card's recent ones) when given (Discord: Daniel). */
    fun groupedRows(nested: List<ThreadGrouping.NestedThread>, shown: List<ChatThread>?): List<GroupedRow> {
        val items = if (shown == null) nested else shown.mapTo(HashSet()) { it.id }.let { ids -> nested.filter { it.thread.id in ids } }
        return threadGroupRows(items, threadGroupCounts(nested), { collapsed.contains(threadGroupKey(it)) && !searching }, openIdNow)
    }

    fun setAllCollapsed(ids: List<String>, on: Boolean) {
        Haptics.selection()
        collapsed = if (on) collapsed + ids else collapsed - ids.toSet()
        if (on) revealed = revealed - ids.toSet()
        Defaults.setStringList("threads.collapsedProjects", collapsed.sorted())
    }

    /** `noProject`: start it in the "No project" group. A plain null lets
     *  the computer's default project take it. */
    fun newChat(workspaceId: String?, noProject: Boolean = false, lead: Boolean = false) {
        Haptics.impact(Haptics.Impact.Light)
        // The draft replaces whatever was open, over the list when the list
        // is a page (as iOS's `overList`).
        path.set(overList(app.newDraftThread(workspaceId, noProject, lead)))
    }

    fun copyReference(t: ChatThread) {
        val label = ComposerReferences.sanitizeLabel(t.title.ifEmpty { "Untitled" })
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText("reference", "@[$label](alma://thread/${t.id})"))
        Haptics.selection()
    }

    // The keyboard (KeyCommands.kt): Ctrl+N, Ctrl+K, Ctrl+F, Ctrl+1–9.
    var palette by remember { mutableStateOf(false) }
    var searchFocusPending by remember { mutableStateOf(false) }
    /** On a phone the search field waits above the list until the list is
     *  pulled down past its top (Discord: Alex). */
    var searchShown by remember { mutableStateOf(false) }

    /** Goes to a side of the switch over a phone's list (SideSwitch.kt):
     *  on a phone, smoothly slides between the kept-alive Alma and herdr lists
     *  without pushing/popping or tearing down either list; on standalone
     *  herdr routes, updates [path] as before. */
    fun pickSide(side: SidebarSide) {
        val list = me.yetone.alma.personal.PersonalRoute.THREADS
        when (side) {
            SidebarSide.Screen -> if (app.status.isOnline && app.hasScreen()) desktop = ScreenLiveModel(app)
            SidebarSide.Herdr -> {
                if (!wide && path.ids.lastOrNull() != AgentRoute.HOME) {
                    herdrWarmed = true
                    phoneSide = SidebarSide.Herdr
                    return
                }
                path.cut { set(agentsPath(ids, overList = personalHome)) }
            }
            SidebarSide.Alma -> {
                if (herdrOnly) return
                if (!wide && path.ids.lastOrNull() != AgentRoute.HOME) {
                    phoneSide = SidebarSide.Alma
                    return
                }
                phoneSide = SidebarSide.Alma
                path.cut {
                    if (ids.lastOrNull() == AgentRoute.HOME && ids.size >= 2 && ids[ids.size - 2] == list) pop()
                    else set(if (personalHome) listOf(list) else emptyList())
                }
            }
        }
    }
    fun keyCommand(command: me.yetone.alma.app.KeyRequest.Command) {
        val listPage = me.yetone.alma.personal.PersonalRoute.THREADS
        when (command) {
            me.yetone.alma.app.KeyRequest.Command.NewChat -> { palette = false; newChat(null) }
            me.yetone.alma.app.KeyRequest.Command.Palette -> palette = !palette
            me.yetone.alma.app.KeyRequest.Command.Search -> {
                palette = false
                // The list in view first: on a phone with the personal
                // conversation as home it is a page, beside a page it may
                // be put away; the agents list stands in its place.
                if (personalHome) {
                    if (path.ids.firstOrNull() != listPage) path.set(listOf(listPage))
                } else if (path.ids.firstOrNull() == AgentRoute.HOME) path.set(emptyList())
                if (wide && listPutAway) putAwayList(false)
                if (!wide) searchShown = true
                searchFocusPending = true
            }
            is me.yetone.alma.app.KeyRequest.Command.Open -> {
                palette = false
                app.recentChats.getOrNull(command.index)?.let { app.requestedThreadId = it.id }
            }
        }
    }
    LaunchedEffect(app.keyRequest) {
        val r = app.keyRequest ?: return@LaunchedEffect
        app.keyRequest = null
        keyCommand(r.command)
    }

    // Kept across recompositions: a new RowActions each time the list
    // recomposed (every thread event) recomposed every visible row with it.
    val gtdLayout = layout == ThreadsLayout.Gtd
    val pickActions = remember(app) { PickActions(app) { picking = null } }
    val actions = remember(app, wide, gtdLayout, picking) {
        RowActions(
            app = app,
            // Beside the list a pick opens that page alone, like iOS's sidebar selection.
            open = { if (wide) path.set(listOf(it.id)) else path.push(it.id) },
            rename = { rename = RenameDraft.begin(it.id, it.title) },
            copyReference = ::copyReference,
            gtdLayout = gtdLayout,
            picking = picking,
            picked = pickActions,
            leadFold = leadFold,
            pick = { id ->
                Haptics.selection()
                picking = picking?.let { if (id in it) it - id else it + id } ?: setOf(id)
            },
        )
    }
    // Bots and Rooms on top of the list.
    var botsRaw by remember { mutableStateOf(Defaults.string(BotsSidebar.KEY) ?: "") }
    var botsSheet by remember { mutableStateOf<BotsSheet?>(null) }
    var botsError by remember { mutableStateOf<String?>(null) }
    val hubScope = rememberCoroutineScope()
    val hubActions = remember(app, wide, personalId) {
        fun request(id: String) { app.requestedThreadId = id }
        fun open(id: String) { if (wide) path.set(listOf(id)) else if (path.ids.lastOrNull() != id) path.push(id) }
        fun attempt(work: suspend () -> String) {
            hubScope.launch {
                try { request(work()) }
                catch (e: kotlinx.coroutines.CancellationException) { throw e }
                catch (e: Throwable) { botsError = e.message ?: "" }
            }
        }
        BotsHubActions(
            openBot = { bot ->
                Haptics.selection()
                val dm = bot.dmThreadId
                // Alma's is her own conversation, wherever it stands here.
                val alma = if (bot.isDefault) personalId ?: dm else null
                when {
                    alma != null -> request(alma)
                    dm != null -> open(dm)
                    // No 1:1 chat yet: the computer makes one.
                    else -> app.api?.let { api -> attempt { api.openBotDM(bot.id).also { app.bots.refresh(api) } } }
                }
            },
            openThread = { id -> Haptics.selection(); open(id) },
            newChat = { bot -> attempt { me.yetone.alma.personal.BotNewChat.start(app, bot) } },
            newRoom = { bot -> botsSheet = BotsSheet(newRoom = true, withBot = bot?.id) },
            manage = { botsSheet = BotsSheet(newRoom = false) },
            setOpen = { g, on ->
                Haptics.selection()
                botsRaw = BotsSidebar.setting(g, on, botsRaw)
                Defaults.set(BotsSidebar.KEY, botsRaw)
            },
        )
    }
    androidx.activity.compose.BackHandler(enabled = picking != null) { picking = null }
    // Over her conversation the list isn't on screen: a back there flipped
    // the hidden list to Alma's side, so the next look at it lost herdr's
    // (Discord: 许浩然).
    val backToAlmaSide = !wide && path.isEmpty && phoneSide == SidebarSide.Herdr && !herdrOnly && !personalHome
    androidx.activity.compose.BackHandler(enabled = backToAlmaSide) {
        phoneSide = SidebarSide.Alma
    }
    // At the phone's root a back leaves the app only when pressed again soon
    // after: an edge swipe meant for a row's actions closed it (Discord: 许浩然).
    val rootContext = LocalContext.current
    var exitArmedAt by remember { mutableStateOf(0L) }
    androidx.activity.compose.BackHandler(enabled = !wide && path.isEmpty && picking == null && !backToAlmaSide) {
        val now = android.os.SystemClock.uptimeMillis()
        if (now - exitArmedAt < 2000L) {
            exitArmedAt = 0L
            generateSequence(rootContext) { (it as? android.content.ContextWrapper)?.baseContext }
                .filterIsInstance<android.app.Activity>().firstOrNull()?.moveTaskToBack(true)
        } else {
            exitArmedAt = now
            android.widget.Toast.makeText(rootContext, me.yetone.alma.support.L10n.tr("Press back again to exit"), android.widget.Toast.LENGTH_SHORT).show()
        }
    }

    /** The Projects layout's menu of projects to show. */
    @Composable
    fun projectScopeMenu() {
        val known = projects.map { it.id }.toSet() + ThreadGrouping.UNCATEGORIZED
        val toggle = { id: String ->
            Haptics.selection()
            // A one-off pick steps out of the workspace, as on the desktop.
            spaceId = ""; Defaults.set("threads.space", "")
            var n = (if (id in projectScope) projectScope - id else projectScope + id).intersect(known)
            if (n == known) n = emptySet()
            projectScope = n
            Defaults.set("threads.projectScope", n.sorted().joinToString(","))
        }
        IosMenu(scopeMenu, { scopeMenu = false },
            listOf(MenuItem("All Projects", checked = projectScope.isEmpty() && currentSpace == null) {
                projectScope = emptySet(); Defaults.set("threads.projectScope", "")
                spaceId = ""; Defaults.set("threads.space", "")
            }, MenuItem.Divider) +
                // Several projects ticked in one go: the menu stays open (Discord: jym).
                projects.map { ws -> MenuItem(ws.displayName, checked = ws.id in projectScope, keepOpen = true) { toggle(ws.id) } } +
                MenuItem("No project", checked = ThreadGrouping.UNCATEGORIZED in projectScope, keepOpen = true) { toggle(ThreadGrouping.UNCATEGORIZED) },
            offset = DpOffset(0.dp, 24.dp), alignment = Alignment.TopEnd)
    }

    val listColumn: @Composable () -> Unit = {
            // In a sidebar the panel behind is the background (iOS's sidebar glass).
            val sidebar = LocalInSidebar.current
            val onHerdrSide = !sidebar && phoneSide == SidebarSide.Herdr
            Box(Modifier.fillMaxSize().then(if (sidebar) Modifier else Modifier.background(if (onHerdrSide) Theme.Surface.background else if (personalHome) Theme.Personal.page else Theme.Surface.background))) {
                val pull = rememberPullToRefreshState()
                val listState = rememberLazyListState()
                Column(Modifier.fillMaxSize()) {
                    Spacer(Modifier.statusBarsPadding().height(54.dp))
                    // Chrome above the list: the layout switch and, while refreshing,
                    // the spinner. Search floats along the bottom (60a7e7e2).
                    // 8 under the bar, as herdr's list (AgentListPage), so the
                    // switch stays put flipping between the two (Discord: Alex).
                    Spacer(Modifier.height(if (sidebar) 5.5.dp else 8.dp))
                    if (sidebar) ComputerRow(app, Modifier.padding(horizontal = gutter))
                    if (!sidebar) {
                        // A phone, as the desktop sidebar (Discord: Alex): Alma | herdr |
                        // Remote Desktop; the layout went to the foot.
                        Row(Modifier.padding(horizontal = gutter).padding(top = 2.dp, bottom = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                            SideSwitch(
                                phoneSide,
                                Modifier.weight(1f),
                                herdr = herdrShown,
                                alma = !herdrOnly,
                                desktop = app.hasScreen(),
                                onDragProgress = { p ->
                                    if (p != null) {
                                        if (!herdrWarmed) herdrWarmed = true
                                        draggingSide = true
                                        scope.launch(start = CoroutineStart.UNDISPATCHED) { sideSlide.snapTo(p) }
                                    } else {
                                        draggingSide = false
                                    }
                                },
                            ) { pickSide(it) }
                            if (phoneSide == SidebarSide.Alma && layout == ThreadsLayout.Projects && projects.size > 1 && shape.hasChats) Box {
                                Box(Modifier.padding(start = 8.dp).size(31.dp).clip(CircleShape).pressable { Haptics.selection(); scopeMenu = true }
                                    .semantics { contentDescription = "Show Projects" }, contentAlignment = Alignment.Center) {
                                    Sym(if (projectScope.isEmpty()) "line.3.horizontal.decrease" else "line.3.horizontal.decrease.circle.fill",
                                        size = 17.dp, tint = if (projectScope.isEmpty()) Theme.Text.secondary else Theme.accent)
                                }
                                projectScopeMenu()
                            }
                        }
                        val requester = remember { androidx.compose.ui.focus.FocusRequester() }
                        var hadFocus by remember { mutableStateOf(false) }
                        LaunchedEffect(searchFocusPending, searchShown) {
                            if (!searchFocusPending || !searchShown) return@LaunchedEffect
                            androidx.compose.runtime.withFrameNanos { }
                            runCatching { requester.requestFocus() }
                            searchFocusPending = false
                        }
                        // Pulled down past the top the field shows; scrolled away from
                        // unused, it goes again.
                        LaunchedEffect(Unit) {
                            androidx.compose.runtime.snapshotFlow { pull.distanceFraction }.collect {
                                if (it > 0.42f && !searchShown) { Haptics.selection(); searchShown = true }
                            }
                        }
                        LaunchedEffect(Unit) {
                            androidx.compose.runtime.snapshotFlow { listState.firstVisibleItemIndex > 1 }.collect { away ->
                                if (away && !hadFocus && query.isEmpty()) searchShown = false
                            }
                        }
                        AnimatedVisibility(phoneSide == SidebarSide.Alma && (searchShown || searching), enter = fadeIn() + expandVertically(), exit = fadeOut() + shrinkVertically()) {
                            SearchField(query, { query = it }, height = 40.dp,
                                onFocus = { f ->
                                    searchFocused = f
                                    if (hadFocus && !f && query.isEmpty()) searchShown = false
                                    hadFocus = f
                                },
                                modifier = Modifier.padding(horizontal = gutter).padding(bottom = 6.dp), focusRequester = requester)
                        }
                    }
                    if (sidebar && shape.hasChats) {
                        val scoping = projects.size > 1
                        Row(Modifier.padding(horizontal = gutter).padding(top = 2.dp, bottom = 4.5.dp), verticalAlignment = Alignment.CenterVertically) {
                            SegmentedPicker(
                                ThreadsLayout.entries, layout, { it.label },
                                {
                                    // Projects is put back where it was left; the others start at the top (Discord: Been).
                                    if (layout == ThreadsLayout.Projects) projectsPlace = listState.firstVisibleItemIndex to listState.firstVisibleItemScrollOffset
                                    layout = it; Haptics.selection(); Defaults.set("threads.layout", it.key)
                                },
                                Modifier.weight(1f),
                                // The projects menu sits in the Projects segment while it is picked (Discord: Been).
                                accessory = { o ->
                                    if (o == ThreadsLayout.Projects && scoping) Box {
                                        Box(Modifier.padding(end = 9.dp).size(16.dp), contentAlignment = Alignment.Center) {
                                            Sym(if (projectScope.isEmpty()) "line.3.horizontal.decrease" else "line.3.horizontal.decrease.circle.fill",
                                                size = 13.dp, tint = if (projectScope.isEmpty()) Theme.Text.secondary else Theme.accent,
                                                contentDescription = "Show Projects")
                                        }
                                    projectScopeMenu()
                                    }
                                },
                                onReselect = { if (it == ThreadsLayout.Projects && scoping) scopeMenu = true },
                            )
                        }
                        AnimatedVisibility(layout == ThreadsLayout.Projects && spacesNow.isNotEmpty() && !searching, enter = fadeIn(), exit = fadeOut()) {
                            SpaceStrip(spacesNow, currentSpace?.id ?: "", gutter, pickSpace)
                        }
                    }
                    AnimatedVisibility(refreshing && phoneSide == SidebarSide.Alma, enter = fadeIn(), exit = fadeOut()) {
                        Box(Modifier.fillMaxWidth().height(36.dp), contentAlignment = Alignment.Center) {
                            Spinner(SpinnerSize.small, Theme.Text.secondary)
                        }
                    }
                    Box(Modifier.weight(1f).fillMaxWidth().clipToBounds()) {
                    PullToRefreshBox(
                        isRefreshing = false,
                        onRefresh = {
                            if (!refreshing) {
                                Haptics.impact(Haptics.Impact.Light)
                                refreshing = true
                                val round = ++refreshRound
                                scope.launch {
                                    val started = System.currentTimeMillis()
                                    app.refreshThreads()
                                    val remaining = 700 - (System.currentTimeMillis() - started)
                                    if (remaining > 0) delay(remaining)
                                    if (round == refreshRound) refreshing = false
                                }
                                // A fetch stuck on a stalled link must not leave the
                                // spinner up: the list still updates when it lands.
                                scope.launch { delay(15_000); if (round == refreshRound) refreshing = false }
                            }
                        },
                        state = pull,
                        indicator = {},
                        modifier = Modifier.fillMaxSize().then(
                            if (!sidebar) Modifier.graphicsLayer {
                                val p = sideSlide.value
                                translationX = -p * size.width
                                alpha = 1f - p * 0.12f
                            } else Modifier
                        ),
                    ) {
                        LaunchedEffect(layout) {
                            if (placedLayout != layout) {
                                placedLayout = layout
                                val p = if (layout == ThreadsLayout.Projects) projectsPlace else null
                                listState.scrollToItem(p?.first ?: 0, p?.second ?: 0)
                            }
                        }
                        // Back from a chat by its New Replies dots: the list
                        // opens at them, on top (Discord: Been).
                        LaunchedEffect(app.revealReplies) {
                            if (app.revealReplies) {
                                app.revealReplies = false
                                listState.animateScrollToItem(0)
                            }
                        }
                        // Scrolling the list lets go of the search field's keyboard.
                        val focusManager = androidx.compose.ui.platform.LocalFocusManager.current
                        // Watched, not read here: read by the page it built the
                        // whole list again in the frame a finger started it moving.
                        LaunchedEffect(listState) {
                            snapshotFlow { listState.isScrollInProgress }.collect { if (it && searchFocused) focusManager.clearFocus() }
                        }
                        DisposableEffect(listState) {
                            pace.list = listState
                            onDispose { pace.list = null }
                        }
                        // Where Alma's row keeps her figure, in window pixels (null: scrolled away).
                        val almaSlot = remember { AlmaSlot() }
                        LazyColumn(
                            Modifier.fillMaxSize().glassSource(),
                            state = listState,
                            contentPadding = PaddingValues(top = if (showsGroups) 6.dp else 0.dp, bottom = 24.dp + 60.dp + iosBottomInset),
                        ) {
                            if (personalEntryShown && !searching) {
                                personalEntry(app, showsGroups, almaSlot, personalId) { route -> path.set(listOf(route)) }
                            }
                            if (botsShown) {
                                val hubBots = BotsSidebar.shownBots(app.bots.bots, hidingAlma = personalEntryShown)
                                botsHub(app, hubBots, app.bots.rooms, botsRaw, app.bots.pendingProposals.size, hubActions)
                                if (!showsGroups && needsYou.isEmpty() && replies.isEmpty() && filtered.isNotEmpty()) hubChatsTitle()
                            }
                            if (shape.loaded && needsYou.isNotEmpty()) needsYouSection(needsYou, showsGroups, actions, hasEarlier = replies.isEmpty() && filtered.isNotEmpty())
                            if (shape.loaded && replies.isNotEmpty()) newRepliesSection(replies, showsGroups, actions)
                            when {
                                !shape.loaded && !shape.hasChats -> items(6) { ThreadRowSkeleton() }
                                filtered.isEmpty() && needsYou.isEmpty() && replies.isEmpty() -> item {
                                    // Vacuously true guard: distinguish truly empty workspace
                                    // ("No chats yet") from an active filter hiding chats.
                                    val filteredEmpty = query.isEmpty() && shape.hasChats
                                    ContentUnavailable(
                                        when {
                                            query.isNotEmpty() -> "No results"
                                            filteredEmpty -> "No chats here"
                                            else -> "No chats yet"
                                        },
                                        when {
                                            query.isNotEmpty() -> "magnifyingglass"
                                            filteredEmpty -> "line.3.horizontal.decrease.circle"
                                            else -> "bubble.left.and.text.bubble.right"
                                        },
                                        when {
                                            query.isNotEmpty() -> "Try another search."
                                            filteredEmpty -> "Clear or switch the filter to see other chats."
                                            else -> "Start one below."
                                        },
                                        Modifier.padding(top = 120.dp),
                                    )
                                }
                                layout == ThreadsLayout.Gtd -> {
                                    gtd.forEach { sec ->
                                        // Kept with the projects' folds, apart by the prefix;
                                        // open until folded (the desktop's start closed).
                                        val key = "gtd:${sec.id}"
                                        val folded = collapsed.contains(key) && !searching
                                        card(key) {
                                            val tint = when (val k = sec.kind) {
                                                ThreadGrouping.GtdKind.Favorites -> Theme.Status.star
                                                ThreadGrouping.GtdKind.Status -> Theme.Text.secondary
                                                is ThreadGrouping.GtdKind.Label -> labelColor(k.color) ?: Theme.Text.secondary
                                            }
                                            Box(Modifier.pressableRow { setCollapsed(key, !folded) }) {
                                                GroupHeader(sec.title, sec.symbol, tint, sec.threads.size, folded)
                                            }
                                        }
                                        if (!folded) {
                                            val nested = gatherThreadGroups(nestedGtd[sec.id] ?: foldLeads(ThreadGrouping.nested(sec.threads)))
                                            val (shown, hidden) = ThreadGrouping.folded(nested.map { it.thread }, searching || key in revealed, openIdNow, ThreadGrouping.GTD_LIMIT)
                                            cardGroupedRows(key, groupedRows(nested, shown), true, actions, nested.kidsById(), ::setCollapsed)
                                            if (hidden != null && !searching) moreRow(key, hidden, key in revealed) { toggleRevealed(key) }
                                        }
                                        cardEnd(key)
                                    }
                                }
                                showsGroups -> {
                                    if (pinned.isNotEmpty()) {
                                        card("pinned") {
                                            GroupHeader("Pinned", "star.fill", Theme.Status.star, null, null)
                                        }
                                        cardRows("pinned", pinned, true, actions)
                                        cardEnd("pinned")
                                    }
                                    groups.forEach { g ->
                                        val folded = isFolded(g)
                                        // The open chat stays, so reading it does not pull it away.
                                        val filter = if (g.isProject) projectFilters[g.id] ?: 0 else 0
                                        val threads = if (filter == 0) g.threads else g.threads.filter {
                                            it.id == openIdNow || ProjectChatFilter.matches(filter, it, it.id in shape.live.waitingIds, it.id in shape.live.unseen && it.id !in shape.suppressedIds)
                                        }
                                        val headerSymbol = if (filter != 0) "line.3.horizontal.decrease.circle.fill" else if (g.isProject) "folder.fill" else "tray.fill"
                                        card(g.id) {
                                            var menu by remember { mutableStateOf(false) }
                                            val anchor = rememberContextMenuAnchor()
                                            Box(Modifier.contextMenuAnchor(anchor)) {
                                                Box(Modifier.pressableRow(onLongClick = { Haptics.impact(Haptics.Impact.Medium); menu = true }) { setCollapsed(g.id, !folded) }) {
                                                    GroupHeader(
                                                        g.title, headerSymbol,
                                                        if (g.isProject) Theme.accent else Theme.Text.secondary,
                                                        threads.size, folded,
                                                    )
                                                }
                                                // Just "New Chat": the lifted header names the project, and a
                                                // long name in the item would wrap it onto two lines.
                                                IosContextMenu(menu, { menu = false }, buildList {
                                                    if (app.status.isOnline) add(MenuItem("New Chat", "square.and.pencil") { if (g.isProject) newChat(g.id) else newChat(null, noProject = true) })
                                                    // A tap folds one card already; the menu folds them all, as the desktop's (Discord: Been).
                                                    val allFolded = groups.all { collapsed.contains(it.id) }
                                                    add(MenuItem(if (allFolded) "Expand All Projects" else "Collapse All Projects", if (allFolded) "chevron.down" else "chevron.up") { setAllCollapsed(groups.map { it.id }, !allFolded) })
                                                    if (g.isProject) {
                                                        fun bit(title: String, symbol: String, b: Int) =
                                                            MenuItem(title, symbol, checked = filter and b != 0) { setProjectFilter(g.id, filter xor b) }
                                                        add(MenuItem("Filter Chats", "line.3.horizontal.decrease.circle", children = buildList {
                                                            add(bit("Not Renamed", "pencil.slash", ProjectChatFilter.UNRENAMED))
                                                            add(bit("Waiting for Me", "clock", ProjectChatFilter.WAITING))
                                                            add(bit("Unread Replies", "envelope.badge", ProjectChatFilter.UNREAD))
                                                            if (filter != 0) add(MenuItem("Show All Chats", "line.3.horizontal.decrease.circle") { setProjectFilter(g.id, 0) })
                                                        }))
                                                    }
                                                    if (g.isProject && app.status.isOnline) add(MenuItem("More Folders…", "folder") { foldersOf = g.id })
                                                    if (g.isProject && projects.size > 1) add(MenuItem("Reorder Projects…", "arrow.up.arrow.down") { reordering = true })
                                                    if (g.isProject && app.status.isOnline) add(MenuItem("New Project…", "folder.badge.plus") { creatingProject = true })
                                                }, anchor, expand = gutter, previewShape = CircleShape, menuCentered = true) {
                                                    // The header button lifts out alone, as a capsule the card's width.
                                                    GroupHeader(
                                                        g.title, headerSymbol,
                                                        if (g.isProject) Theme.accent else Theme.Text.secondary,
                                                        threads.size, folded,
                                                    )
                                                }
                                            }
                                        }
                                        if (!folded) {
                                            // The recent five, then "Show all", as on the desktop.
                                            // A search lists every match.
                                            val nested = gatherThreadGroups((if (filter == 0) nestedGroups[g.id] else null) ?: foldLeads(ThreadGrouping.nested(threads)))
                                            val (shown, hidden) = ThreadGrouping.folded(nested.map { it.thread }, searching || g.id in revealed, openIdNow)
                                            cardGroupedRows(g.id, groupedRows(nested, shown), false, actions, nested.kidsById(), ::setCollapsed)
                                            if (hidden != null && !searching) moreRow(g.id, hidden, g.id in revealed) { toggleRevealed(g.id) }
                                            if (threads.isEmpty() && filter != 0) filterEmptyRow(g.id) { setProjectFilter(g.id, 0) }
                                        }
                                        cardEnd(g.id)
                                    }
                                    // The last card: make a folder on the computer a project.
                                    if (!searching && app.status.isOnline) {
                                        card("new-project") {
                                            Box(Modifier.pressableRow { creatingProject = true }) {
                                                GroupHeader("New Project…", "folder.badge.plus", Theme.Text.secondary, null, null)
                                            }
                                        }
                                        cardEnd("new-project")
                                    }
                                }
                                else -> {
                                    val rows = groupedRows(gatherThreadGroups(nestedFiltered), null)
                                    val firstKey = rows.firstOrNull()?.key
                                    items(rows, key = { it.key }, contentType = { if (it is GroupedRow.Header) "group" else "row" }) { r ->
                                        Box(Modifier.animateItem()) {
                                            when (r) {
                                                is GroupedRow.Header -> ThreadGroupRow(r, inCard = false, first = r.key == firstKey) { setCollapsed(r.key, !r.collapsed) }
                                                is GroupedRow.Thread -> {
                                                    val item = r.item
                                                    ThreadListRow(item.thread, app.workspace(item.thread)?.displayName, inCard = false, first = r.key == firstKey, actions, depth = item.depth + r.indent, kids = item.kids)
                                                }
                                            }
                                        }
                                    }
                                }
                            }
                            if (shape.loaded && backgroundCount > 0) {
                                sessionsEntry(showsGroups, backgroundCount) {
                                    if (wide) path.set(listOf(BackgroundSessions.ROUTE)) else path.push(BackgroundSessions.ROUTE)
                                }
                            }
                            if (shape.loaded && archivedCount > 0) {
                                footEntry("archived-entry", ArchivedThreads.ROUTE, "Archived", "archivebox", showsGroups, archivedCount, gapAbove = backgroundCount > 0) {
                                    if (wide) path.set(listOf(ArchivedThreads.ROUTE)) else path.push(ArchivedThreads.ROUTE)
                                }
                            }
                            if (shape.loaded && !searching) {
                                trashEntry(showsGroups, gapAbove = backgroundCount > 0 || archivedCount > 0) {
                                    if (wide) path.set(listOf(RecentlyDeleted.ROUTE)) else path.push(RecentlyDeleted.ROUTE)
                                }
                            }
                        }
                        if (personalEntryShown && !searching) {
                            AlmaFigure(almaSlot, personalId?.let { app.threadModel(it) }) {
                                path.set(listOf(me.yetone.alma.personal.PersonalRoute.HOME))
                            }
                        }
                    }
                    val herdrActive = !sidebar && (phoneSide == SidebarSide.Herdr || draggingSide)
                    if (!sidebar && (herdrWarmed || herdrActive)) {
                        Box(
                            Modifier.fillMaxSize().graphicsLayer {
                                val p = sideSlide.value
                                translationX = (1f - p) * size.width
                                alpha = if (p <= 0.001f) 0f else 0.88f + 0.12f * p
                            },
                        ) {
                            androidx.compose.runtime.CompositionLocalProvider(
                                me.yetone.alma.app.LocalApp provides app,
                                me.yetone.alma.agents.LocalHerdrComputer provides null,
                                LocalSidePick provides { s -> pickSide(s) },
                            ) {
                                me.yetone.alma.agents.AgentsHomeView(
                                    embeddedInPhoneHost = true,
                                    isActive = herdrActive,
                                    showBottomBar = phoneSide == SidebarSide.Herdr,
                                )
                            }
                        }
                    }
                    }
                }
                // Tap: a new chat. Hold: a new chat in a project, or a new project.
                // The menu opens over the button, toward the room: down from the
                // bar, up from the search row.
                val newChatMenu = @Composable { up: Boolean ->
                    IosMenu(newMenu, { newMenu = false },
                        // A chat that splits a goal into threads (docs/lead.md).
                        listOf(MenuItem(me.yetone.alma.lead.LeadL.newLead, "arrow.triangle.branch") { newChat(null, lead = true) }, MenuItem.Divider) +
                        projects.map { ws -> MenuItem(ws.displayName, "folder") { newChat(ws.id) } } +
                            MenuItem("No project", "tray") { newChat(null, noProject = true) } +
                            MenuItem.Divider +
                            MenuItem("New Project…", "folder.badge.plus") { creatingProject = true },
                        alignment = if (up) Alignment.BottomEnd else Alignment.TopEnd)
                }
                // A phone's list: the search field along the bottom with the
                // new-chat circle beside it, as Mail does (iOS bottomBar), so
                // the bar up top keeps one circle a side of the title.
                // The computer has an Alma update: a dot on Settings, where it is.
                val updateDot = if (app.desktopUpdate?.needsAttention == true && app.desktopRestarting == null) Theme.accent else null
                val picked = picking
                if (picked != null) {
                    val ts = app.threads.filter { it.id in picked }
                    ThreadPickBar(
                        picked.size, pickActions.allFavorited(ts), pickActions.canArchive(ts),
                        Modifier.align(Alignment.BottomCenter).windowInsetsPadding(iosBottomInsets).padding(bottom = 8.dp),
                        favorite = { pickActions.favorite(ts) },
                        archive = { pickActions.archive(ts) },
                        delete = { pickActions.delete(ts) },
                        done = { Haptics.selection(); picking = null },
                    )
                } else if (sidebar) {
                    ListSearchBar(query, { query = it }, path.ids.lastOrNull(), { searchFocused = it }, Modifier.align(Alignment.BottomCenter),
                        focusPending = searchFocusPending, onFocusTaken = { searchFocusPending = false })
                } else if (phoneSide == SidebarSide.Alma) {
                    // A phone's foot, as the desktop sidebar's (Discord: Alex):
                    // Settings and the layout on the left, a new chat on the right.
                    Row(
                        Modifier.align(Alignment.BottomCenter).fillMaxWidth()
                            .windowInsetsPadding(iosBottomInsets)
                            .padding(horizontal = 16.dp).padding(top = 8.dp, bottom = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        androidx.compose.runtime.CompositionLocalProvider(LocalToolbarGlass provides true) {
                            SidebarFootTools(
                                layout, updateDot, settings = { app.settingsOpen = true },
                                sort = ChatSortPrefs.current(app, layout),
                                sorts = ChatSort.options(layout, paired = app.pairing != null),
                                pickSort = { Haptics.selection(); ChatSortPrefs.set(app, layout, it) },
                            ) {
                                if (layout == ThreadsLayout.Projects) projectsPlace = listState.firstVisibleItemIndex to listState.firstVisibleItemScrollOffset
                                layout = it; Haptics.selection(); Defaults.set("threads.layout", it.key)
                            }
                            Spacer(Modifier.weight(1f))
                            Box {
                                NavCircleButton("square.and.pencil", "New Chat", enabled = app.status.isOnline,
                                    onLongClick = { Haptics.impact(Haptics.Impact.Medium); newMenu = true }) { newChat(null) }
                                newChatMenu(true)
                            }
                        }
                    }
                }
                // The navigation bar: settings, the title with its route glyph, agents and new chat.
                // A sidebar narrower than its two glass groups side by side (a
                // foldable's inner screen: the list is 40% of ~650dp) packs the
                // groups' glyphs tighter, or the two groups overlap.
                BoxWithConstraints(Modifier.fillMaxWidth()) {
                val tight = sidebar && maxWidth < 312.dp
                NavBar(
                    // A sidebar's bar has no room for the title beside its buttons.
                    // A phone names the computer whose chats these are (Discord: Alex).
                    title = if (sidebar) null else ({ ComputerTitle(app, if (onHerdrSide) "herdr" else if (personalHome) "Chats" else "Alma", device = true, agents = onHerdrSide) }),
                    // Clear: nothing scrolls under it (search is pinned below), and a
                    // page fill cut the search field's shadow off in a hard line.
                    // A phone: one circle a side of the title, so it sits in the
                    // middle (iOS caf3f7141) — Settings left, the computer and the
                    // agents right. A sidebar keeps Settings and the screen in one
                    // glass group, as on iOS. The row already sets 8dp between.
                    leading = {
                        if (personalHome && path.canPop) {
                            NavCircleButton("chevron.left", "Back") { path.pop() }
                        }
                        // Beside a page the list offers to step aside (iOS's
                        // sidebarToggle); its bar is the only place it can.
                        SidebarHideButton()
                        if (sidebar) {
                            // iOS: a 110pt capsule, the gear's centre 24.5pt in and the screen's 26.3pt from the end.
                            NavButtonGroup(spacing = if (tight) 0.dp else 8.4.dp) {
                                NavGroupIcon("gearshape", contentDescription = "Settings", badge = updateDot, width = if (tight) 40.dp else 49.dp) { app.settingsOpen = true }
                                if (app.hasScreen()) ToolbarButton(width = if (tight) 40.dp else 52.6.dp, enabled = app.status.isOnline, contentDescription = "Control Computer", onClick = {
                                    Haptics.selection()
                                    desktop = ScreenLiveModel(app)
                                }) { tint ->
                                    RouteBadge(app) { Sym("display", toolbarSymbolSize("display"), tint) }
                                }
                            }
                        }
                    },
                    trailing = {
                        // The herdr ram (herdr.dev logo), cut to a circle (9a6ee64f).
                        val agentsMark = @Composable { tint: Color ->
                            Box {
                                androidx.compose.foundation.Image(
                                    androidx.compose.ui.res.painterResource(me.yetone.alma.R.drawable.herdr_mark), "Agents",
                                    Modifier.size(24.dp), colorFilter = androidx.compose.ui.graphics.ColorFilter.tint(tint),
                                )
                                HerdrBlockedDot(app, Modifier.align(Alignment.TopEnd).offset(3.dp, (-2).dp))
                            }
                        }
                        val openAgents = { path.set(agentsPath(path.ids, overList = personalHome)) }
                        // A phone: the screen and herdr are on the switch under the title.
                        if (sidebar) {
                            // iOS: 104pt with both buttons, glyphs 56pt apart (equal-size shots).
                            NavButtonGroup(spacing = if (tight) 0.dp else 8.dp) {
                                if (herdrShown) {
                                    ToolbarButton(width = if (tight) 40.dp else 48.dp, contentDescription = "Agents", onClick = openAgents) { tint -> agentsMark(tint) }
                                }
                                Box {
                                    NavGroupIcon("square.and.pencil", enabled = app.status.isOnline, contentDescription = "New Chat", width = if (tight) 40.dp else 48.dp,
                                        onLongClick = { Haptics.impact(Haptics.Impact.Medium); newMenu = true }) { newChat(null) }
                                    // iOS 26 opens a bar button's menu over the button, tops level.
                                    newChatMenu(false)
                                }
                            }
                        }
                    },
                )
                }
            }
    }
    val page: @Composable (String) -> Unit = { id ->
        if (id == me.yetone.alma.personal.PersonalRoute.THREADS) listColumn()
        else if (id == me.yetone.alma.personal.PersonalRoute.HOME) {
            // Beside the list: no search circle (the list is a row away), and
            // the column button only while the list is put away.
            me.yetone.alma.personal.PersonalHomeView(app,
                onSearch = null,
                onMemory = { path.push(me.yetone.alma.personal.PersonalRoute.MEMORY) },
                columnButton = true)
        }
        else if (id == me.yetone.alma.personal.PersonalRoute.MEMORY) androidx.compose.runtime.CompositionLocalProvider(me.yetone.alma.app.LocalApp provides app) { me.yetone.alma.personal.MemoryView() }
        else if (id == BackgroundSessions.ROUTE) BackgroundSessionsView(app, actions)
        else if (id == RecentlyDeleted.ROUTE) RecentlyDeletedView(app)
        else if (id == ArchivedThreads.ROUTE) ArchivedThreadsView(app, actions)
        else if (AgentRoute.isAgentPage(id)) {
            // herdr's list over a phone's chats keeps the side switch (Discord: Alex).
            androidx.compose.runtime.CompositionLocalProvider(LocalSidePick provides (if (!wide && id == AgentRoute.HOME) ({ s: SidebarSide -> pickSide(s) }) else null)) {
                AgentRoute.Page(app, id)
            }
        }
        else ChatView(app, app.threadModel(id))
    }

    if (wide) SplitHome(app, path, listColumn, page, putAway = listPutAway, onPutAway = ::putAwayList) else NavStack(path, root = if (personalHome) ({
        // Leaving her chat lets go of its keyboard: left up, it covered the
        // list's foot, Settings with it (Discord: ian).
        val homeFocus = androidx.compose.ui.platform.LocalFocusManager.current
        val homeKeyboard = androidx.compose.ui.platform.LocalSoftwareKeyboardController.current
        val leaveHome = { route: String ->
            homeFocus.clearFocus(force = true)
            homeKeyboard?.hide()
            path.push(route)
        }
        // A swipe to the right brings the list in from its side, as its
        // button does (Discord: 许浩然); the left edge stays the system's back.
        Box(Modifier.fillMaxSize().swipeRightOpens { leaveHome(me.yetone.alma.personal.PersonalRoute.THREADS) }) {
            me.yetone.alma.personal.PersonalHomeView(app,
                onSearch = { leaveHome(me.yetone.alma.personal.PersonalRoute.THREADS) },
                onMemory = { leaveHome(me.yetone.alma.personal.PersonalRoute.MEMORY) })
        }
    }) else listColumn,
        // The chats button is at the top left of her chat: the list comes in
        // from that side and leaves back to it (Discord: 顺子).
        leading = { personalHome && it == me.yetone.alma.personal.PersonalRoute.THREADS },
        page = page)

    // Settings is shown by RootView, above this view's per-computer key:
    // another computer picked in it leaves Settings open (Discord: Been).
    if (reordering) ProjectOrderView(app) { reordering = false }
    if (creatingProject) {
        // The new project opens as a new chat in it, and shows in the list.
        NewProjectSheet(app, onDismiss = { creatingProject = false }) { ws -> newChat(ws.id) }
    }
    foldersOf?.let { id -> if (id == "*") app.projectWorkspaces.firstOrNull() else app.workspaces.firstOrNull { it.id == id } }?.let { ws ->
        MoreFoldersSheet(ws.displayName, ws.folders, onDismiss = { foldersOf = null }) { app.setProjectFolders(ws.id, it) }
    }
    desktop?.let { d -> ComputerSheet(d) { desktop = null } }
    botsSheet?.let { s ->
        me.yetone.alma.personal.BotsDirectorySheet(app, newRoom = s.newRoom, withBot = s.withBot) { botsSheet = null }
    }
    botsError?.let { msg ->
        IosAlert("Couldn't open the chat", msg, listOf(AlertButton("OK", AlertButton.Role.Cancel)), onDismiss = { botsError = null })
    }
    // Text or files shared from another app: the chat picked opens, and its
    // composer takes them (ShareTarget.kt).
    app.pendingShare?.let { share ->
        if (share.expired) { SideEffect { app.pendingShare = null }; return@let }
        me.yetone.alma.chat.ShareTargetSheet(app, share, onDismiss = { app.pendingShare = null }) { id ->
            Haptics.impact(Haptics.Impact.Light)
            val target = id ?: app.newDraftThread()
            app.shareDraft = me.yetone.alma.chat.ShareDraft(target, share.text, share.uris)
            app.pendingShare = null
            app.settingsOpen = false
            if (id == null) path.set(listOf(target)) else app.requestedThreadId = target
        }
    }
    RenameThreadSheet(app, rename) { rename = it }
    PaletteLayer(app, palette, { palette = false }) { palette = false; newChat(null) }
}

/** Over everything: a light scrim (a tap closes) and the palette under the
 *  top bar, grown from its top edge. */
@Composable
private fun PaletteLayer(app: AppModel, shown: Boolean, close: () -> Unit, newChat: () -> Unit) {
    val reduce = LocalReduceMotion.current
    androidx.activity.compose.BackHandler(shown) { close() }
    Box(Modifier.fillMaxSize()) {
        AnimatedVisibility(shown, enter = fadeIn(tween(220, easing = Motion.enter)), exit = fadeOut(tween(150, easing = Motion.enter))) {
            Box(Modifier.fillMaxSize().background(Color.Black.copy(alpha = 0.14f))
                .clickable(remember { androidx.compose.foundation.interaction.MutableInteractionSource() }, null, onClick = close))
        }
        AnimatedVisibility(
            shown, Modifier.align(Alignment.TopCenter),
            enter = fadeIn(tween(220, easing = Motion.enter)) +
                (if (reduce) androidx.compose.animation.EnterTransition.None
                else androidx.compose.animation.scaleIn(tween(220, easing = Motion.enter), 0.96f, androidx.compose.ui.graphics.TransformOrigin(0.5f, 0f))),
            exit = fadeOut(tween(150, easing = Motion.enter)) +
                (if (reduce) androidx.compose.animation.ExitTransition.None
                else androidx.compose.animation.scaleOut(tween(150, easing = Motion.enter), 0.96f, androidx.compose.ui.graphics.TransformOrigin(0.5f, 0f))),
        ) {
            // Glass with no blur source: iOS's regular glass is thick at a
            // panel's size, so the rows never read over the list's text.
            CompositionLocalProvider(LocalHaze provides null) {
                ChatPalette(
                    chats = app.recentChats, project = { app.workspace(it)?.displayName },
                    onOpen = { id -> close(); app.requestedThreadId = id },
                    onNewChat = newChat, onClose = close,
                    modifier = Modifier.statusBarsPadding().padding(horizontal = 16.dp).padding(top = 72.dp),
                )
            }
        }
    }
}

/** Isolated leaf composable for the herdr blocked badge so [ThreadsView] does
 *  not recompose on every `/ws/herdr` snapshot tick. */
@Composable
private fun HerdrBlockedDot(app: AppModel, modifier: Modifier = Modifier) {
    if (app.anyAgentBlocked) {
        Box(modifier.size(7.dp).clip(CircleShape).background(Theme.Status.waiting))
    }
}

/** What a row's long-press menu and swipes do. */
@androidx.compose.runtime.Stable
internal class RowActions(
    val app: AppModel,
    val open: (ChatThread) -> Unit,
    val rename: (ChatThread) -> Unit,
    val copyReference: (ChatThread) -> Unit,
    /** Whether the list is in GTD layout (shows Set Status submenu). */
    val gtdLayout: Boolean = false,
    /** Select mode: the chats picked, null when it is off (ThreadPickBar). */
    val picking: Set<String>? = null,
    val picked: PickActions? = null,
    /** Starts select mode with a chat, or flips a chat in it. */
    val pick: ((String) -> Unit)? = null,
    /** Which Leads have their chats folded under them; null where rows do not nest. */
    val leadFold: LeadFold? = null,
)

@Stable
internal class PickActions(private val app: AppModel, private val leave: () -> Unit) {
    fun allFavorited(ts: List<ChatThread>) = ts.isNotEmpty() && ts.all { app.isFavorited(it) }
    fun canArchive(ts: List<ChatThread>) = app.status.isOnline && ts.any { app.canArchive(it) }
    fun favorite(ts: List<ChatThread>) {
        Haptics.selection(); leave()
        val all = allFavorited(ts)
        app.scope.launch { for (t in ts) if (app.isFavorited(t) == all) app.toggleFavorite(t) }
    }
    fun archive(ts: List<ChatThread>) {
        Haptics.selection(); leave()
        app.scope.launch { app.archiveThreads(ts.mapTo(HashSet()) { it.id }) }
    }
    fun delete(ts: List<ChatThread>) {
        Haptics.impact(Haptics.Impact.Medium); leave()
        app.scope.launch { for (t in ts) app.deleteThread(t.id) }
    }
    fun menu(ts: List<ChatThread>): List<MenuItem> {
        val all = allFavorited(ts)
        return listOf(
            MenuItem(if (all) "Unfavorite" else "Favorite", if (all) "star.slash" else "star") { favorite(ts) },
            MenuItem("Archive", "archivebox", enabled = canArchive(ts)) { archive(ts) },
            MenuItem("Delete", "trash", destructive = true) { delete(ts) },
        )
    }
}

/** A Lead's chats folded under it in the list: the computer's
 *  ui.foldLeadThreads by default, a tap on a Lead's chevron flips that
 *  one until the app quits (the desktop's lead_nest.go). */
@Stable
internal class LeadFold(private val app: AppModel) {
    var flips by mutableStateOf(mapOf<String, Boolean>()); private set
    fun folded(id: String): Boolean = flips[id] ?: app.foldLeadThreads
    fun flip(id: String) { flips = flips + (id to !folded(id)) }
}

private fun List<ThreadGrouping.NestedThread>.kidsById(): Map<String, Int> =
    buildMap { for (n in this@kidsById) if (n.kids > 0) put(n.thread.id, n.kids) }

private val cardShapeTop = RoundedCornerShape(topStart = 26.dp, topEnd = 26.dp)
private val cardShapeBottom = RoundedCornerShape(bottomStart = 26.dp, bottomEnd = 26.dp)

/** Alma's card on the chat list: white on the white list, a lighter step
 *  on the dark one; its edge and its lift. */
private object EntryCard {
    val fill = dyn(hex(0xFFFFFF, 1f), hex(0xFFFFFF, 0.06f))
    val edge = dyn(hex(0xe3e3e8, 1f), hex(0xFFFFFF, 0.09f)) // --line
    val shadow = dyn(hex(0x1F2D46, 0.14f), hex(0x000000, 0.45f))
    val shape = RoundedCornerShape(20.dp)
}

/**
 * Alma's card on top of the list beside a page: her conversation, with her
 * face rather than a chat glyph. A raised card of its own above the chats
 * in either layout; it draws its own picked state. Her page draws its own
 * Chat | Routines.
 */
private fun LazyListScope.personalEntry(app: AppModel, inCard: Boolean, slot: AlmaSlot, personalId: String?, open: (String) -> Unit) {
    val home = me.yetone.alma.personal.PersonalRoute.HOME
    item(key = "alma-entry-$home") {
        val picked = LocalSidebarSelection.current == home
        val model = personalId?.let { app.threadModel(it) }
        val thread by remember(app, personalId) { derivedStateOf { if (personalId != null) app.threads.firstOrNull { it.id == personalId } else null } }
        // Its edges are the column's edges. Among the Projects cards they
        // are the group cards': drawn as one of them (same edges, same
        // corner). On Recents they are the line the chats' text starts and
        // ends on. Kept inside the row's room (6 over, 12 under): the lift's
        // shadow must not be cut by the next row.
        val workingOverride = personalId != null && (personalId in app.subagentWorkingIds || personalId in app.workingLeadIds)
        if (inCard) {
            Box(Modifier.padding(start = gutter, end = gutter, bottom = cardGap)) {
                PersonalEntryRow(slot, model, thread, picked, inCards = true, workingOverride = workingOverride, menu = { shown, dismiss ->
                    me.yetone.alma.personal.AlmaThreadMenu(app, shown, dismiss, personalId, onNewChat = { open(home) }, offset = DpOffset(0.dp, 76.dp), alignment = Alignment.TopCenter)
                }) { open(home) }
            }
        } else {
            Box(Modifier.padding(start = gutter, end = gutter, top = 6.dp, bottom = 12.dp)) {
                PersonalEntryRow(slot, model, thread, picked, workingOverride = workingOverride, menu = { shown, dismiss ->
                    me.yetone.alma.personal.AlmaThreadMenu(app, shown, dismiss, personalId, onNewChat = { open(home) }, offset = DpOffset(0.dp, 76.dp), alignment = Alignment.TopCenter)
                }) { open(home) }
            }
        }
    }
}

/**
 * Alma's card: her face, her name, and one quiet line on what she is doing
 * or when you last talked. A solid card with a crisp hairline and a soft
 * lift, so she reads as the way in, not one chat among many.
 */
@Composable
private fun PersonalEntryRow(
    slot: AlmaSlot,
    model: me.yetone.alma.chat.ThreadModel?,
    thread: ChatThread?,
    picked: Boolean,
    /** Among the Projects layout's group cards: one of them, their card
     *  behind it (picked the way a row in them is), no lift of its own. */
    inCards: Boolean = false,
    workingOverride: Boolean = false,
    /** Her conversation's long-press menu (AlmaThreadMenu): shown, dismiss. */
    menu: (@Composable (Boolean, () -> Unit) -> Unit)? = null,
    onClick: () -> Unit,
) {
    var menuShown by remember { mutableStateOf(false) }
    val working = workingOverride || (model?.isGenerating ?: thread?.isGenerating ?: false)
    val chrome = if (inCards) {
        val shape = RoundedCornerShape(26.dp)
        Modifier.clip(shape).background(if (picked) Theme.Surface.cardPicked else Theme.Surface.card)
    } else {
        val shape = EntryCard.shape
        Modifier.lift(3.dp, shape, ambientColor = EntryCard.shadow.value, spotColor = EntryCard.shadow.value, edge = false)
            // Picked, the card sits solid with an ink edge, as a raised chip does.
            .background(if (picked) Theme.Personal.chip else EntryCard.fill.value, shape)
            .border(if (picked) 1.dp else 0.5.dp, if (picked) Theme.Personal.ink.copy(alpha = 0.22f) else EntryCard.edge.value, shape)
            .clip(shape)
    }
    Row(
        Modifier.fillMaxWidth()
            .then(chrome)
            .pressableRow(
                onLongClick = if (menu != null) { { Haptics.impact(Haptics.Impact.Medium); menuShown = true } } else null,
                onClick = onClick,
            )
            // In a group card her face starts where a group's glyph does.
            .padding(horizontal = if (inCards) gutter else 14.dp, vertical = 12.dp)
            .clearAndSetSemantics { contentDescription = "Alma, your conversation" },
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        // Her place in the card; [AlmaFigure] draws her over it. The place
        // itself, not its bounds: those are cut to the list, so past the
        // list's top edge they stayed there while the card went on.
        Box(Modifier.size(52.dp).onGloballyPositioned { c -> slot.at = c.positionInWindow() })
        DisposableEffect(slot) { onDispose { slot.at = null } }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
            T("Alma", IosFont.title3.semibold.copy(letterSpacing = (-0.3).sp), Theme.Personal.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                val line = when {
                    working -> "Working…"
                    thread != null && thread.updatedAt.isBefore(java.time.Instant.now().minusSeconds(1)) ->
                        "Your assistant · ${relative(thread.updatedAt.toEpochMilli())}"
                    else -> "Your assistant"
                }
                if (working) GeneratingDot()
                T(line, IosFont.footnote, Theme.Personal.muted, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        Spacer(Modifier.width(8.dp))
        Sym("chevron.right", IosFont.footnote.semibold, Theme.Personal.muted.copy(alpha = 0.7f))
    }
    menu?.invoke(menuShown) { menuShown = false }
}

/** The background sessions, one tap away. */
private fun LazyListScope.sessionsEntry(inCard: Boolean, count: Int, open: () -> Unit) =
    footEntry("sessions-entry", BackgroundSessions.ROUTE, "Background sessions", "clock.arrow.circlepath", inCard, count, gapAbove = false, open)

/** Under everything: deleted chats, kept on the computer for 30 days. */
private fun LazyListScope.trashEntry(inCard: Boolean, gapAbove: Boolean, open: () -> Unit) =
    footEntry("trash-entry", RecentlyDeleted.ROUTE, "Recently Deleted", "trash", inCard, null, gapAbove, open)

/**
 * A row at the foot of the list that opens a page of chats kept apart.
 * Quiet on purpose: secondary text, a count when there is one, a chevron.
 */
private fun LazyListScope.footEntry(key: String, route: String, title: String, symbol: String, inCard: Boolean, count: Int?, gapAbove: Boolean, open: () -> Unit) {
    item(key = key) {
        val sidebar = LocalInSidebar.current
        val selected = LocalSidebarSelection.current == route
        val label = me.yetone.alma.support.L10n.tr(title)
        val a11y = if (count == null) label else label + ", " + me.yetone.alma.support.L10n.tr("$count chats")
        val row: @Composable (Modifier) -> Unit = { m ->
            Row(
                m.fillMaxWidth().semantics { contentDescription = a11y },
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Box(Modifier.width(iconColumn), contentAlignment = Alignment.Center) {
                    Sym(symbol, IosFont.subheadline.medium, Theme.Text.secondary)
                }
                Box(Modifier.weight(1f)) {
                    T(title, IosFont.subheadline.medium, Theme.Text.secondary, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                Spacer(Modifier.width(8.dp))
                if (count != null) T(java.text.NumberFormat.getIntegerInstance().format(count), IosFont.subheadline.copy(fontFeatureSettings = "tnum"), Theme.Text.tertiary)
                Sym("chevron.right", IosFont.caption.semibold, Theme.Text.tertiary)
            }
        }
        if (inCard) {
            // A card of its own under the projects, like a Section of one row.
            Box(
                Modifier.padding(top = if (gapAbove) cardGap else 0.dp).padding(horizontal = gutter).fillMaxWidth().clip(RoundedCornerShape(26.dp))
                    .background(if (selected) Theme.Surface.cardPicked else Theme.Surface.card)
                    .pressableRow(onClick = open).padding(horizontal = gutter),
            ) { row(Modifier.padding(vertical = 12.dp)) }
        } else {
            Box {
                Box(
                    (if (sidebar && selected) Modifier.padding(horizontal = 10.dp).clip(RoundedCornerShape(12.dp)).background(Sys.fill) else Modifier)
                        .pressableRow(onClick = open)
                        .padding(horizontal = if (sidebar && selected) gutter - 10.dp else gutter),
                ) { row(Modifier.padding(vertical = 10.dp)) }
                if (!sidebar) ListSeparator(Modifier.padding(horizontal = gutter).align(Alignment.TopStart))
            }
        }
    }
}

/** A label's "#rrggbb" (as the desktop stores it), or null. */
internal fun labelColor(hex: String): Color? {
    val h = hex.trim().removePrefix("#")
    if (h.length != 6) return null
    val v = h.toLongOrNull(16) ?: return null
    return Color(0xFF000000 or v)
}

/** A group card's first item (its title row), rounded on top. */
private fun LazyListScope.card(id: String, content: @Composable () -> Unit) {
    item(key = "card-head-$id") {
        Box(
            Modifier.padding(horizontal = gutter).fillMaxWidth().clip(cardShapeTop).background(Theme.Surface.card)
                .padding(horizontal = gutter),
        ) { content() }
    }
}

private fun LazyListScope.cardRows(
    id: String,
    threads: List<ChatThread>,
    showProject: Boolean,
    actions: RowActions,
    unread: Boolean = false,
    depthById: Map<String, Int> = emptyMap(),
    kidsById: Map<String, Int> = emptyMap(),
) {
    items(threads, key = { "card-$id-${it.id}" }, contentType = { "card-row" }) { t ->
        Box(Modifier.then(if (unread) Modifier.animateItem() else Modifier).padding(horizontal = gutter).background(Theme.Surface.card)) {
            ThreadListRow(t, if (showProject) actions.app.workspace(t)?.displayName else null, inCard = true, first = false, actions, unread, depth = depthById[t.id] ?: 0, kids = kidsById[t.id] ?: 0)
        }
    }
}

/** A card's chats with the computer's thread groups among them: a group's
 *  heading, then its chats one step in (Discord: Daniel). */
private fun LazyListScope.cardGroupedRows(
    id: String,
    rows: List<GroupedRow>,
    showProject: Boolean,
    actions: RowActions,
    kidsById: Map<String, Int>,
    setCollapsed: (String, Boolean) -> Unit,
) {
    items(rows, key = { "card-$id-${it.key}" }, contentType = { if (it is GroupedRow.Header) "card-group" else "card-row" }) { r ->
        Box(Modifier.padding(horizontal = gutter).background(Theme.Surface.card)) {
            when (r) {
                is GroupedRow.Header -> ThreadGroupRow(r, inCard = true, first = false) { setCollapsed(r.key, !r.collapsed) }
                is GroupedRow.Thread -> {
                    val t = r.item.thread
                    ThreadListRow(t, if (showProject) actions.app.workspace(t)?.displayName else null, inCard = true, first = false, actions, depth = r.item.depth + r.indent, kids = kidsById[t.id] ?: 0)
                }
            }
        }
    }
}

/** A thread group's heading in a list: its name and count, tapped to fold
 *  its chats (the desktop sidebar's group row). */
@Composable
private fun ThreadGroupRow(r: GroupedRow.Header, inCard: Boolean, first: Boolean, toggle: () -> Unit) {
    val start: Dp = if (inCard) gutter + iconColumn + iconSpacing else gutter
    val sidebar = LocalInSidebar.current && !inCard
    val angle by animateFloatAsState(if (r.collapsed) 0f else 90f, Motion.snappy(), label = "disclosure")
    Box(if (sidebar) Modifier else Modifier.background(if (inCard) Theme.Surface.card else Theme.Surface.background)) {
        Row(
            Modifier.fillMaxWidth().pressableRow(onClick = toggle)
                .semantics { heading(); stateDescription = if (r.collapsed) "Collapsed" else "Expanded" }
                .padding(start = start, end = gutter, top = 10.dp, bottom = 10.dp),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Box(Modifier.width(18.dp), contentAlignment = Alignment.Center) {
                Sym(if (r.collapsed) "folder" else "folder.fill", IosFont.subheadline, Theme.Text.secondary)
            }
            Box(Modifier.weight(1f)) { T(r.group.name, IosFont.subheadline.medium, Theme.Text.primary, maxLines = 1, overflow = TextOverflow.Ellipsis) }
            T(java.text.NumberFormat.getIntegerInstance().format(r.count), IosFont.footnote.copy(fontFeatureSettings = "tnum"), Theme.Text.tertiary)
            Box(Modifier.width(14.dp).rotate(angle), contentAlignment = Alignment.Center) {
                Sym("chevron.right", IosFont.caption.semibold, Theme.Text.tertiary)
            }
        }
        if (!first && !sidebar) ListSeparator(Modifier.padding(start = start, end = gutter).align(Alignment.TopStart))
    }
}

/** Over New Replies: chats waiting on tool approval or a user question
 *  (always surfaces Lead child sessions even when completed children are hidden). */
private fun LazyListScope.needsYouSection(needs: List<ChatThread>, inCards: Boolean, actions: RowActions, hasEarlier: Boolean) {
    if (inCards) {
        card("needs-you") { GroupHeader("Needs You", "hand.raised.fill", Theme.Status.waiting, needs.size, null) }
        items(needs, key = { "card-needs-${it.id}" }, contentType = { "card-row" }) { t ->
            Box(Modifier.animateItem().padding(horizontal = gutter).background(Theme.Surface.card)) {
                ThreadListRow(t, actions.app.workspace(t)?.displayName, inCard = true, first = false, actions, unread = false, waiting = actions.app.waitingKind(t.id))
            }
        }
        cardEnd("needs-you")
        return
    }
    item(key = "needs-you-title") { ListSectionTitle("Needs You", top = 4.dp, color = Theme.Status.waiting) }
    val firstId = needs.first().id
    items(needs, key = { "needs-${it.id}" }, contentType = { "row" }) { t ->
        Box(Modifier.animateItem()) {
            ThreadListRow(t, actions.app.workspace(t)?.displayName, inCard = false, first = t.id == firstId, actions, unread = false, waiting = actions.app.waitingKind(t.id))
        }
    }
    if (hasEarlier) item(key = "needs-you-earlier") { ListSectionTitle("Earlier", top = 14.dp) }
}

/** Over the list: the chats whose reply ended while they were closed. A
 *  card of their own among the groups; on the plain list a title over them
 *  and "Earlier" over the rest. */
private fun LazyListScope.newRepliesSection(replies: List<ChatThread>, inCards: Boolean, actions: RowActions) {
    if (inCards) {
        card("new-replies") { GroupHeader("New Replies", "bubble.left.and.text.bubble.right.fill", Theme.accent, replies.size, null) }
        cardRows("new-replies", replies, true, actions, unread = true)
        cardEnd("new-replies")
        return
    }
    item(key = "new-replies-title") { ListSectionTitle("New Replies", top = 4.dp) }
    val firstId = replies.first().id
    items(replies, key = { "new-${it.id}" }, contentType = { "row" }) { t ->
        Box(Modifier.animateItem()) {
            ThreadListRow(t, actions.app.workspace(t)?.displayName, inCard = false, first = t.id == firstId, actions, unread = true)
        }
    }
    item(key = "new-replies-earlier") { ListSectionTitle("Earlier", top = 14.dp) }
}

/** A plain list's section title: the chat rows' insets (9 over, 9 under)
 *  around the line, at least a row's 44pt. */
@Composable
private fun ListSectionTitle(title: String, top: Dp, color: Color = Theme.Text.secondary) {
    Box(Modifier.fillMaxWidth().heightIn(min = 44.dp).padding(start = gutter, end = gutter, top = 9.dp + top, bottom = 9.dp), contentAlignment = Alignment.CenterStart) {
        T(title, IosFont.subheadline.semibold, color, maxLines = 1)
    }
}

/** A filtered project with no chat left: says so, and how back. */
private fun LazyListScope.filterEmptyRow(id: String, clear: () -> Unit) {
    item(key = "card-filter-empty-$id") {
        Box(Modifier.padding(horizontal = gutter).background(Theme.Surface.card)) {
            Row(
                Modifier.fillMaxWidth().pressableRow(onClick = clear)
                    .padding(start = gutter + iconColumn + iconSpacing, end = gutter, top = 11.dp, bottom = 11.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                T("No matching chats", IosFont.subheadline, Theme.Text.secondary, modifier = Modifier.weight(1f))
                T("Show All Chats", IosFont.subheadline, Theme.accent)
            }
        }
    }
}

/** Under a group's chats: unfold the rest, or fold back to the recent five. */
private fun LazyListScope.moreRow(id: String, hidden: Int, revealed: Boolean, toggle: () -> Unit) {
    item(key = "card-more-$id") {
        Box(Modifier.padding(horizontal = gutter).background(Theme.Surface.card)) {
            Row(
                Modifier.fillMaxWidth().pressableRow(onClick = toggle)
                    .padding(start = gutter + iconColumn + iconSpacing, end = gutter, top = 11.dp, bottom = 11.dp),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Sym(if (revealed) "chevron.up" else "chevron.down", IosFont.caption.semibold, Theme.Text.secondary)
                T(if (revealed) "Show recent only" else "Show all · ${java.text.NumberFormat.getIntegerInstance().format(hidden)} more", IosFont.subheadline, Theme.Text.secondary)
            }
        }
    }
}

/** Closes a card: rounded bottom, then the gap to the next. */
private fun LazyListScope.cardEnd(id: String) {
    item(key = "card-end-$id") {
        Column {
            Box(Modifier.padding(horizontal = gutter).fillMaxWidth().height(0.dp).clip(cardShapeBottom))
            Box(Modifier.padding(horizontal = gutter).fillMaxWidth().height(14.dp).clip(cardShapeBottom).background(Theme.Surface.card))
            Spacer(Modifier.height(cardGap))
        }
    }
}

/** On a Lead's row: how many chats it holds, and a chevron that folds them
 *  under it or lets them out. Down while folded, up while open. */
@Composable
private fun LeadFoldToggle(kids: Int, folded: Boolean, onClick: () -> Unit) {
    val angle by animateFloatAsState(if (folded) 0f else 180f, Motion.snappy(), label = "lead-fold")
    Row(
        Modifier.clip(RoundedCornerShape(50)).background(Sys.fill)
            .clickable(onClickLabel = if (folded) "Show its threads" else "Hide its threads") { Haptics.selection(); onClick() }
            .padding(horizontal = 8.dp, vertical = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        T(java.text.NumberFormat.getIntegerInstance().format(kids), IosFont.footnote.copy(fontFeatureSettings = "tnum"), Theme.Text.secondary)
        Spacer(Modifier.width(4.dp))
        Box(Modifier.rotate(angle), contentAlignment = Alignment.Center) { Sym("chevron.down", 10.dp, Theme.Text.secondary) }
    }
}

@Composable
internal fun ThreadListRow(
    t: ChatThread,
    project: String?,
    inCard: Boolean,
    first: Boolean,
    a: RowActions,
    unread: Boolean = false,
    depth: Int = 0,
    waiting: me.yetone.alma.app.ThreadWaitingKind? = null,
    /** How many chats nest right under this one (a Lead): its fold chevron. */
    kids: Int = 0,
) {
    var menu by remember { mutableStateOf(false) }
    val app = a.app
    val rowWaiting = waiting ?: app.waitingKind(t.id)
    val start: Dp = (if (inCard) gutter + iconColumn + iconSpacing else gutter) + (depth.coerceAtMost(3) * 16).dp
    val anchor = rememberContextMenuAnchor()
    Box(Modifier.contextMenuAnchor(anchor)) {
        SwipeRow(
            leading = listOfNotNull(
                if (unread) SwipeAction("Mark as Read", "checkmark.message", Theme.accent) { Haptics.selection(); app.markReadHere(t.id) } else null,
                SwipeAction(if (app.isFavorited(t)) "Unfavorite" else "Favorite", if (app.isFavorited(t)) "star.slash" else "star", Sys.orange) {
                    Haptics.selection(); app.scope.launch { app.toggleFavorite(t) }
                },
            ),
            trailing = listOf(SwipeAction("Delete", "trash", Sys.red) {
                Haptics.impact(Haptics.Impact.Medium); app.scope.launch { app.deleteThread(t.id) }
            }),
            // A chat is deleted by tapping Delete, never by the swipe alone.
            fullSwipe = false,
        ) {
            // A sidebar row: no disclosure, no rule, and the open page's row filled.
            val sidebar = LocalInSidebar.current && !inCard
            val selected = LocalSidebarSelection.current == t.id
            Box(
                when {
                    sidebar && selected -> Modifier.padding(horizontal = 10.dp).clip(RoundedCornerShape(12.dp)).background(Sys.fill)
                    sidebar -> Modifier
                    else -> Modifier.background(if (inCard) Theme.Surface.card else Theme.Surface.background)
                },
            ) {
                val picked = a.picking?.contains(t.id)
                IosRow(
                    if (picked == null) Modifier.beforeTap { app.ready(t.id) } else Modifier,
                    onClick = { if (picked != null) a.pick?.invoke(t.id) else a.open(t) },
                    onLongClick = { Haptics.impact(Haptics.Impact.Medium); menu = true },
                    separator = false,
                    contentPadding = PaddingValues(start = start, end = gutter, top = 9.dp, bottom = 9.dp),
                ) {
                    // In select mode a row is a check, not a way in.
                    if (picked != null) {
                        Sym(if (picked) "checkmark.circle.fill" else "circle", IosFont.title3, if (picked) Theme.accent else Theme.Text.tertiary)
                        Spacer(Modifier.width(12.dp))
                    }
                    Box(Modifier.weight(1f)) {
                        ThreadRow(t, project, app.pendingFavorites[t.id], unread, me.yetone.alma.chat.ComposerDrafts.hasDraft(app.pairing?.id, t.id), working = app.isThreadWorking(t), waiting = rowWaiting)
                    }
                    val fold = a.leadFold
                    if (kids > 0 && fold != null && picked == null) {
                        Spacer(Modifier.width(8.dp))
                        LeadFoldToggle(kids, fold.folded(t.id)) { fold.flip(t.id) }
                    }
                    if (!sidebar && picked == null) {
                        Spacer(Modifier.width(12.dp))
                        DisclosureChevron()
                    }
                }
                if (!first && !sidebar) ListSeparator(Modifier.padding(start = start, end = gutter).align(Alignment.TopStart))
            }
        }
        val pickedIds = a.picking?.takeIf { t.id in it }
        IosContextMenu(menu, { menu = false }, if (pickedIds != null && a.picked != null) {
            // Read only for a menu on its way: every picked row would draw
            // again at each chat's update (postmortem/414).
            if (menu || anchor.nearing) a.picked.menu(app.threads.filter { it.id in pickedIds }) else emptyList()
        } else listOfNotNull(
            MenuItem("Rename", "pencil", enabled = app.status.isOnline) { a.rename(t) },
            if (unread) MenuItem("Mark as Read", "checkmark.message") { app.markReadHere(t.id) } else null,
            MenuItem("Copy Reference", "at") { a.copyReference(t) },
            if (a.gtdLayout) MenuItem(
                "Set Status",
                "checklist",
                enabled = app.status.isOnline,
                children = ThreadGrouping.GTD_STATUSES.map { st ->
                    MenuItem(
                        st.title,
                        st.symbol,
                        checked = t.gtdStatus == st.id,
                        enabled = app.status.isOnline && !(st.id == "archived" && (t.isGenerating || app.hasActiveSubagent(t.id))),
                    ) {
                        Haptics.selection()
                        app.scope.launch { app.setThreadStatus(t.id, st.id) }
                    }
                },
            ) else null,
            if (!a.gtdLayout && t.isArchived) MenuItem("Unarchive", "tray", enabled = app.status.isOnline) { app.scope.launch { app.unarchiveThread(t.id) } } else null,
            if (!a.gtdLayout && !t.isArchived && !t.isGenerating && !app.hasActiveSubagent(t.id)) MenuItem("Archive", "archivebox", enabled = app.status.isOnline) { app.scope.launch { app.archiveThread(t.id) } } else null,
            MenuItem(if (app.isFavorited(t)) "Unfavorite" else "Favorite", if (app.isFavorited(t)) "star.slash" else "star") { app.scope.launch { app.toggleFavorite(t) } },
            if (a.picking == null && a.pick != null) MenuItem("Select", "checkmark.circle") { a.pick.invoke(t.id) } else null,
            MenuItem("Delete", "trash", destructive = true) { app.scope.launch { app.deleteThread(t.id) } },
        ), anchor, previewBackground = if (inCard) Theme.Surface.card else Theme.Surface.background) {
            // The row itself, drawn again on its own background.
            Row(Modifier.fillMaxSize().padding(start = start, end = gutter), verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.weight(1f)) {
                    ThreadRow(t, project, app.pendingFavorites[t.id], unread, me.yetone.alma.chat.ComposerDrafts.hasDraft(app.pairing?.id, t.id), working = app.isThreadWorking(t), waiting = rowWaiting)
                }
                Spacer(Modifier.width(12.dp))
                DisclosureChevron()
            }
        }
    }
}

/** A group card's title row: a glyph, the name, how many chats it holds, and a disclosure. */
/** The bots' pages over the list: the directory, or New Room alone. */
private data class BotsSheet(val newRoom: Boolean, val withBot: String? = null)

@Composable
fun GroupHeader(title: String, symbol: String, tint: Color, count: Int?, collapsed: Boolean?) {
    val angle by animateFloatAsState(if (collapsed == true) 0f else 90f, Motion.snappy(), label = "disclosure")
    Row(Modifier.fillMaxWidth().padding(vertical = 12.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(iconSpacing)) {
        Box(Modifier.width(iconColumn), contentAlignment = Alignment.Center) { ThreadSym(symbol, IosFont.body, tint) }
        // `Spacer(minLength: 8)`: the title takes the free width (and truncates);
        // two weighted children would split it and strand the count mid-row.
        Box(Modifier.weight(1f)) { T(title, IosFont.body.semibold, Theme.Text.primary, maxLines = 1, overflow = TextOverflow.Ellipsis) }
        Spacer(Modifier.width(8.dp))
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
            if (count != null) T(java.text.NumberFormat.getIntegerInstance().format(count), IosFont.subheadline.copy(fontFeatureSettings = "tnum"), Theme.Text.secondary)
            if (collapsed != null) Box(Modifier.width(14.dp).rotate(angle), contentAlignment = Alignment.Center) {
                Sym("chevron.right", IosFont.footnote.semibold, Theme.Text.tertiary)
            }
        }
    }
}

/** One line each at SF's own height (1.193em), the same for every script. */
private val RowTitle get() = IosFont.body.medium.pitch((17 * 1.193f).sp)
private val RowTitleUnread get() = IosFont.body.semibold.pitch((17 * 1.193f).sp)
private val RowSubtitle get() = IosFont.subheadline.pitch((15 * 1.193f).sp)

@Composable
fun ThreadRow(
    thread: ChatThread,
    project: String? = null,
    favoritePending: Boolean? = null,
    unread: Boolean = false,
    hasDraft: Boolean = false,
    working: Boolean = thread.isGenerating,
    waiting: me.yetone.alma.app.ThreadWaitingKind? = null,
) {
    // A reply waiting under New Replies: its title bolder, a dot at the end.
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        Box(Modifier.weight(1f)) { ThreadRowText(thread, project, favoritePending, unread, hasDraft, working, waiting) }
        if (waiting != null) {
            Spacer(Modifier.width(12.dp))
            val label = me.yetone.alma.support.L10n.tr(if (waiting == me.yetone.alma.app.ThreadWaitingKind.Approval) "Needs approval" else "Waiting for answer")
            Box(Modifier.size(9.dp).clip(CircleShape).background(Theme.Status.waiting).semantics { contentDescription = label })
        } else if (unread) {
            Spacer(Modifier.width(12.dp))
            val label = me.yetone.alma.support.L10n.tr("Unread")
            Box(Modifier.size(9.dp).clip(CircleShape).background(Theme.accent).semantics { contentDescription = label })
        }
    }
}

@Composable
private fun ThreadRowText(
    thread: ChatThread,
    project: String?,
    favoritePending: Boolean?,
    unread: Boolean,
    hasDraft: Boolean,
    working: Boolean,
    waiting: me.yetone.alma.app.ThreadWaitingKind?,
) {
    // iOS (equal-size shots): a 63.3pt row whatever the script, the subtitle's ink 24pt
    // under the title's. The lines are pitched, not trimmed: a trimmed line takes the
    // fallback font's height, so a Chinese title made its row 1.7pt taller than "New chat".
    Column(Modifier.fillMaxWidth().padding(top = 3.1.dp, bottom = 1.4.dp), verticalArrangement = Arrangement.spacedBy(2.5.dp)) {
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
            // A star on its way to the Mac is outlined until it lands (2c4d750b).
            when {
                favoritePending == true -> Sym("star", IosFont.caption2, Theme.Status.star)
                favoritePending == null && thread.isFavorited -> Sym("star.fill", IosFont.caption2, Theme.Status.star)
            }
            T(thread.displayTitle, if (unread || waiting != null) RowTitleUnread else RowTitle, Theme.Text.primary, maxLines = 1)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
            val secondary = Sys.secondaryLabel
            if (project != null) {
                T(project, RowSubtitle, secondary, maxLines = 1, modifier = Modifier.weight(1f, fill = false))
                T("·", RowSubtitle, secondary)
            }
            when {
                waiting != null -> {
                    Sym(if (waiting == me.yetone.alma.app.ThreadWaitingKind.Approval) "hand.raised.fill" else "exclamationmark.circle.fill", IosFont.caption2, Theme.Status.waiting)
                    T(if (waiting == me.yetone.alma.app.ThreadWaitingKind.Approval) "Needs approval" else "Waiting for answer", RowSubtitle, Theme.Status.waiting, maxLines = 1)
                }
                working -> {
                    GeneratingDot()
                    T("Working…", RowSubtitle, Theme.accent, maxLines = 1)
                }
                else -> {
                    T(relative(thread.updatedAt.toEpochMilli()), RowSubtitle, secondary, maxLines = 1)
                }
            }
            if (hasDraft) {
                T("·", RowSubtitle, secondary)
                Row(horizontalArrangement = Arrangement.spacedBy(3.dp), verticalAlignment = Alignment.CenterVertically) {
                    Sym("pencil", IosFont.caption2, Theme.Text.secondary)
                    T("Draft", RowSubtitle, Theme.Text.secondary, maxLines = 1)
                }
            }
        }
    }
}

/**
 * `Text(date, format: .relative(presentation: .named))`, as Foundation does
 * it: the largest non-zero calendar component between now and the date
 * (year, month, week, day, hour, minute, second), rounded to the nearest
 * whole unit, formatted by ICU with its
 * named forms ("yesterday", "last month", "now").
 */
fun relative(ms: Long): String {
    val zone = java.time.ZoneId.systemDefault()
    val now = java.time.ZonedDateTime.now(zone)
    val date = java.time.Instant.ofEpochMilli(ms).atZone(zone)
    val units = listOf(
        java.time.temporal.ChronoUnit.YEARS to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.YEAR,
        java.time.temporal.ChronoUnit.MONTHS to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.MONTH,
        java.time.temporal.ChronoUnit.WEEKS to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.WEEK,
        java.time.temporal.ChronoUnit.DAYS to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.DAY,
        java.time.temporal.ChronoUnit.HOURS to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.HOUR,
        java.time.temporal.ChronoUnit.MINUTES to android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.MINUTE,
    )
    val fmt = relativeFormatter(java.util.Locale.getDefault())
    // The value of `date` in one unit. Day-or-larger units count calendar
    // days, as Foundation does: 4 days 11 hours back across 5 midnights
    // reads "5 days ago". The value is rounded to the nearest whole unit
    // (7 months 22 days reads "8 months ago").
    fun value(chrono: java.time.temporal.ChronoUnit): Long {
        val (a, b) = if (chrono.duration >= java.time.temporal.ChronoUnit.DAYS.duration)
            now.truncatedTo(java.time.temporal.ChronoUnit.DAYS) to date.truncatedTo(java.time.temporal.ChronoUnit.DAYS)
        else now to date
        var n = chrono.between(a, b)
        if (n == 0L) n = if (date.isBefore(now)) -1L else 1L
        val step = if (n > 0) 1L else -1L
        val at = a.plus(n, chrono)
        val next = a.plus(n + step, chrono)
        val rest = java.time.Duration.between(at, b).abs()
        if (rest.multipliedBy(2) >= java.time.Duration.between(at, next).abs()) n += step
        return n
    }
    for ((i, pair) in units.withIndex()) {
        val (chrono, unit) = pair
        // The unit is picked from the elapsed wall-clock time (22h50m reads
        // "23 hours ago")...
        if (chrono.between(now, date) == 0L) continue
        val n = value(chrono)
        // ...but a value that rounds into the next unit up moves there:
        // 24h32m back over the DST fall-back night (23h32m on the clock)
        // rounds to 25 hours, which crosses a day, so it reads "yesterday",
        // while 24h29m still reads "24 hours ago".
        if (i > 0) {
            val (bigger, biggerUnit) = units[i - 1]
            if (bigger.between(now, now.plus(n, chrono)) != 0L) return fmt.format(value(bigger).toDouble(), biggerUnit)
        }
        return fmt.format(n.toDouble(), unit)
    }
    return fmt.format(java.time.temporal.ChronoUnit.SECONDS.between(now, date).toDouble(), android.icu.text.RelativeDateTimeFormatter.RelativeDateTimeUnit.SECOND)
}

/** One formatter per locale: every visible row asks for one on each recomposition. */
@Volatile private var relativeFmt: Pair<java.util.Locale, android.icu.text.RelativeDateTimeFormatter>? = null

private fun relativeFormatter(locale: java.util.Locale): android.icu.text.RelativeDateTimeFormatter =
    relativeFmt?.takeIf { it.first == locale }?.second
        ?: android.icu.text.RelativeDateTimeFormatter.getInstance(locale).also { relativeFmt = locale to it }

@Composable
fun ThreadRowSkeleton() {
    Column(Modifier.padding(horizontal = gutter, vertical = 15.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Box(Modifier.size(200.dp, 14.dp).clip(RoundedCornerShape(4.dp)).background(Theme.Surface.code))
        Box(Modifier.size(90.dp, 11.dp).clip(RoundedCornerShape(4.dp)).background(Theme.Surface.code))
    }
}

@Composable
fun GeneratingDot() {
    // Breathes in the layer, not in composition: a row "Working…" for an
    // hour must not re-run the row every frame.
    BreathingDot(Theme.accent, 7.dp, breathing = true)
}


/** A NavGroupIcon whose glyph is drawn by the caller (a badge over it, or an image). */
@Composable
private fun ToolbarButton(
    enabled: Boolean = true,
    width: Dp = 52.dp,
    contentDescription: String? = null,
    onClick: () -> Unit,
    content: @Composable (Color) -> Unit,
) {
    Box(
        Modifier.size(width = width, height = 44.dp).pressable(enabled) { onClick() }
            .then(if (contentDescription != null) Modifier.semantics { this.contentDescription = contentDescription } else Modifier),
        contentAlignment = Alignment.Center,
    ) { content(if (enabled) Theme.Text.primary else Sys.tertiaryLabel) }
}

/** The computer's screen from the chats list: only ever full screen, its
 *  close back to the list (as `ComputerSheet` on iOS). */
@Composable
private fun ComputerSheet(live: ScreenLiveModel, done: () -> Unit) {
    me.yetone.alma.design.FullScreenCover(visible = true, onDismiss = done, darkTop = true, darkBottom = false) {
        ScreenLiveView(live = live, onClose = done)
    }
}

/**
 * The iPad's NavigationSplitView: the list (or, over the agents, their own
 * list) in a column of its own, the open page beside it with the pages
 * stacked over that one. `path` stays the phone's: `[page, …]`, or
 * `[agents, page, …]`.
 */
@Composable
private fun SplitHome(
    app: AppModel,
    path: NavPath,
    list: @Composable () -> Unit,
    page: @Composable (String) -> Unit,
    putAway: Boolean,
    onPutAway: (Boolean) -> Unit,
) {
    val inAgents = path.ids.firstOrNull() == AgentRoute.HOME
    val keep = if (inAgents) 2 else 1
    val open = path.ids.getOrNull(keep - 1)
    androidx.activity.compose.BackHandler(enabled = inAgents && path.ids.size == 1) { path.set(emptyList()) }
    // A foldable open like a book: the list fills the left panel and the
    // page the right, the crease between them rather than across a chat.
    val fold = me.yetone.alma.support.LocalFold.current?.takeIf { it.book }
    var originX by remember { mutableFloatStateOf(0f) }
    val density = LocalDensity.current
    BoxWithConstraints(
        Modifier.fillMaxSize().background(Theme.Surface.background)
            .then(if (fold != null) Modifier.onGloballyPositioned { originX = it.positionInWindow().x } else Modifier),
    ) {
        val crease = fold?.let { with(density) { (it.bounds.left - originX).toDp() to it.bounds.width.toDp() } }
            ?.takeIf { (left, _) -> left > 200.dp && left < maxWidth - 200.dp }
        val listWidth = crease?.let { it.first - 8.dp } ?: if (maxWidth < 820.dp) maxOf(260.dp, maxWidth * 0.4f) else 340.dp
        // Put away, the panel narrows to nothing (with its 8dp of outer
        // margins) and the page takes the window. The crease stays where it
        // is: a folded book keeps its two panels whether the list shows or not.
        // With no page beside it there is nothing to look at instead, so the
        // list stays (and its toggle does not show).
        val hidden = splitListHidden(putAway, open != null)
        val shown by animateDpAsState(if (hidden) 0.dp else listWidth, Motion.settle(), label = "sidebar-width")
        val edge by animateDpAsState(if (hidden) 0.dp else 8.dp, Motion.settle(), label = "sidebar-margin")
        Row(Modifier.fillMaxSize()) {
            // The panel keeps its laid-out width inside; only its box narrows,
            // so the list does not reflow while it slides away.
            Box(Modifier.width(shown).fillMaxHeight().clipToBounds()) {
                Panel(app, path, open, list, listWidth, onPutAway)
            }
            Spacer(Modifier.width(edge + (crease?.second ?: 0.dp)))
            Box(Modifier.weight(1f).fillMaxHeight()) {
                if (open != null) {
                    key(open) {
                        val detail = remember(path, keep) { SubPath(path, keep) }
                        // The page's own bar draws the way back to a put-away list.
                        CompositionLocalProvider(LocalSplitSidebar provides SplitSidebar(hidden) { onPutAway(!putAway) }) {
                            NavStack(detail, root = { page(open) }, page = page)
                        }
                    }
                } else if (inAgents) {
                    NothingOpen("No agent open", null, "Pick a chat on the left.")
                } else {
                    NothingOpen("No chat open", "bubble.left.and.text.bubble.right", "Pick a chat, or start a new one.")
                }
            }
        }
    }
}

/**
 * iPadOS 26's sidebar: the list (or the agents' own list) as a panel inset
 * from the window's edges, from just under the window's top (the pages
 * inside keep their own room for the status bar) to just above its foot.
 */
@Composable
private fun Panel(
    app: AppModel,
    path: NavPath,
    open: String?,
    list: @Composable () -> Unit,
    listWidth: Dp,
    onPutAway: (Boolean) -> Unit,
) {
    val inAgents = path.ids.firstOrNull() == AgentRoute.HOME
    Box(
        Modifier.width(listWidth).fillMaxHeight()
            .navigationBarsPadding()
            .padding(start = 8.dp, top = 8.dp, bottom = 8.dp)
            .lift(6.dp, RoundedCornerShape(26.dp), ambientColor = Color.Black.copy(alpha = 0.08f), spotColor = Color.Black.copy(alpha = 0.08f))
            .clip(RoundedCornerShape(26.dp))
            .background(Theme.Surface.grouped),
    ) {
        if (inAgents) {
            val sidebar = remember(path) { SidebarPath(path, listOf(AgentRoute.HOME)) { path.set(emptyList()) } }
            CompositionLocalProvider(
                LocalNav provides sidebar,
                // As the chats' list: with a page beside it, its bar puts it away.
                LocalSplitSidebar provides if (open != null) SplitSidebar(false, list = true) { onPutAway(true) } else null,
            ) { AgentRoute.Page(app, AgentRoute.HOME) }
        } else {
            val sidebar = remember(path) { SidebarPath(path, emptyList()) {} }
            CompositionLocalProvider(
                LocalNav provides sidebar, LocalSidebarSelection provides open,
                LocalInSidebar provides true,
                // Only with a page beside it is there anything to give the
                // room to; alone, the list's bar keeps its buttons.
                LocalSplitSidebar provides if (open != null) SplitSidebar(false, list = true) { onPutAway(true) } else null,
            ) { list() }
        }
    }
}

/** The row open beside the list, highlighted in it (null on a phone). */
internal val LocalSidebarSelection = staticCompositionLocalOf<String?> { null }
/** The list stands in an iPad-style sidebar panel. */
private val LocalInSidebar = staticCompositionLocalOf { false }

/** ContentUnavailableView: the empty page column. */
@Composable
private fun NothingOpen(title: String, symbol: String?, description: String) {
    Box(Modifier.fillMaxSize().background(Theme.Surface.background), contentAlignment = Alignment.Center) {
        if (symbol != null) {
            ContentUnavailable(title, symbol, description)
        } else {
            // The herdr mark stands where a symbol would.
            Column(horizontalAlignment = Alignment.CenterHorizontally) {
                androidx.compose.foundation.Image(
                    androidx.compose.ui.res.painterResource(me.yetone.alma.R.drawable.herdr_mark), null, Modifier.size(48.dp),
                    colorFilter = androidx.compose.ui.graphics.ColorFilter.tint(Sys.secondaryLabel),
                )
                Spacer(Modifier.height(12.dp))
                ContentUnavailable(title, null, description)
            }
        }
    }
}


/** Where the list's Alma row keeps her figure. */
private class AlmaSlot {
    var at by mutableStateOf<androidx.compose.ui.geometry.Offset?>(null)
}

/**
 * Alma's live figure for the list's Alma row, drawn over the list rather
 * than in it: the list is the glass bars' blur source, recorded off screen,
 * and a WebView's GL drawing has no surface there (it takes the app down).
 * She follows her row's slot as the list scrolls, clipped to the list.
 */
@Composable
private fun androidx.compose.foundation.layout.BoxScope.AlmaFigure(slot: AlmaSlot, model: me.yetone.alma.chat.ThreadModel?, open: () -> Unit) {
    var origin by remember { mutableStateOf(androidx.compose.ui.geometry.Offset.Zero) }
    Box(Modifier.matchParentSize().clipToBounds().onGloballyPositioned { origin = it.positionInWindow() }) {
        val at = slot.at ?: return@Box
        Box(
            Modifier.offset { androidx.compose.ui.unit.IntOffset((at.x - origin.x).toInt(), (at.y - origin.y).toInt()) }
                .clickable(interactionSource = null, indication = null, onClick = open),
        ) {
            me.yetone.alma.personal.MascotBadge(model, size = 52.dp)
        }
    }
}

/**
 * The search field floats along the bottom of the list, in reach of the
 * thumb and out of the way of the list's buttons up top. Under the gesture
 * bar's band it sinks part way into it (not while typing, when the keyboard
 * stands there), and it lets go of the keyboard when the list scrolls, on
 * search, Esc, its button, or when a chat is picked. Port of iOS ListSearch.
 */
@Composable
private fun ListSearchBar(
    query: String, onChange: (String) -> Unit, openPage: String?, onFocus: (Boolean) -> Unit, modifier: Modifier,
    /** Ctrl+F asked for the field; taken once it has focus. */
    focusPending: Boolean = false, onFocusTaken: () -> Unit = {},
    trailing: (@Composable () -> Unit)? = null,
) {
    var focused by remember { mutableStateOf(false) }
    val focus = androidx.compose.ui.platform.LocalFocusManager.current
    val requester = remember { androidx.compose.ui.focus.FocusRequester() }
    LaunchedEffect(focusPending) {
        if (!focusPending) return@LaunchedEffect
        // A page that was just swapped in lays out first.
        androidx.compose.runtime.withFrameNanos { }
        runCatching { requester.requestFocus() }
        onFocusTaken()
    }
    LaunchedEffect(openPage) { if (focused) focus.clearFocus() }
    val inset = iosBottomInset
    val sink by androidx.compose.animation.core.animateDpAsState(
        if (focused) 0.dp else minOf(18.dp, maxOf(0.dp, inset - 8.dp)), label = "sink",
    )
    Row(
        modifier.fillMaxWidth()
            .windowInsetsPadding(androidx.compose.foundation.layout.WindowInsets.ime.union(iosBottomInsets))
            .offset(y = sink)
            .padding(horizontal = 16.dp).padding(top = 8.dp, bottom = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        SearchField(query, onChange, hidesKeyboard = true, onFocus = { focused = it; onFocus(it) }, modifier = Modifier.weight(1f), focusRequester = requester)
        // While typing the field's own button (hide the keyboard) stands there.
        if (trailing != null && !focused) {
            Spacer(Modifier.width(8.dp))
            androidx.compose.runtime.CompositionLocalProvider(LocalToolbarGlass provides true) { trailing() }
        }
    }
}

/** The stack the herdr button opens. On a phone whose home is Alma's
 *  conversation the chat list is a page over it: herdr goes over the list,
 *  so Back returns there, not to home (Discord: tangcuyu). Elsewhere the
 *  list is the root and herdr takes the stack. */
internal fun agentsPath(ids: List<String>, overList: Boolean): List<String> {
    val list = me.yetone.alma.personal.PersonalRoute.THREADS
    return if (overList && ids.firstOrNull() == list) listOf(list, AgentRoute.HOME) else listOf(AgentRoute.HOME)
}


/**
 * The Mac's workspaces, All first, in a strip that scrolls sideways: a tap
 * keeps the Projects list to that workspace's projects. Port of iOS
 * ThreadsView.spaceStrip.
 */
@Composable
private fun SpaceStrip(spaces: List<me.yetone.alma.networking.SidebarSpace>, picked: String, gutter: Dp, pick: (String) -> Unit) {
    val scroll = androidx.compose.foundation.rememberScrollState()
    Row(
        Modifier.fillMaxWidth().padding(bottom = 6.dp).height(30.dp)
            .horizontalScroll(scroll).padding(horizontal = gutter)
            .semantics { contentDescription = "threadsSpaces" },
        horizontalArrangement = Arrangement.spacedBy(18.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        (listOf("" to me.yetone.alma.support.L10n.tr("All")) + spaces.map { it.id to it.name.ifEmpty { me.yetone.alma.support.L10n.tr("Workspace") } }).forEach { (id, title) ->
            val on = id == picked
            Column(
                Modifier.clickable(interactionSource = null, indication = null) { if (!on) pick(id) }.padding(vertical = 5.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Text(title, style = IosFont.subheadline, fontWeight = if (on) FontWeight.SemiBold else FontWeight.Normal,
                    color = if (on) Theme.Text.primary else Theme.Text.secondary, maxLines = 1)
                Box(Modifier.padding(top = 2.dp).height(2.dp).width(if (on) 16.dp else 0.dp).clip(CircleShape).background(Theme.Text.primary))
            }
        }
    }
}

/** A sideways swipe to the right, begun clear of the left back edge and
 *  not taken by anything under it (a code block scrolling sideways, a
 *  selection handle), calls [open] once. */
@Composable
private fun Modifier.swipeRightOpens(open: () -> Unit): Modifier {
    val density = LocalDensity.current
    val edge = with(density) { 32.dp.toPx() }
    val distance = with(density) { 64.dp.toPx() }
    val latest by androidx.compose.runtime.rememberUpdatedState(open)
    return this.then(Modifier.pointerInput(Unit) {
        val slop = viewConfiguration.touchSlop
        awaitEachGesture {
            val down = awaitFirstDown(requireUnconsumed = false)
            if (down.position.x < edge) return@awaitEachGesture
            var dx = 0f
            var dy = 0f
            while (true) {
                val c = awaitPointerEvent().changes.firstOrNull { it.id == down.id } ?: return@awaitEachGesture
                if (!c.pressed || c.isConsumed) return@awaitEachGesture
                val d = c.positionChange()
                dx += d.x; dy += d.y
                if (kotlin.math.abs(dy) > slop && kotlin.math.abs(dx) < 2 * kotlin.math.abs(dy)) return@awaitEachGesture
                if (dx < -slop) return@awaitEachGesture
                if (dx > distance && dx > 2 * kotlin.math.abs(dy)) {
                    c.consume()
                    Haptics.selection()
                    latest()
                    return@awaitEachGesture
                }
            }
        }
    })
}
