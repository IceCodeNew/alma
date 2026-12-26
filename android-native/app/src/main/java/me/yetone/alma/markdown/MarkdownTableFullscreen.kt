// Full-screen landscape viewer for Markdown tables in Alma Chat and Herdr
// Agent chats. Port of ios-native's Markdown/MarkdownTableFullscreen.swift.
//
// Each inline table wears a compact header bar with a top-right maximize
// button; tapping it opens the table full screen and turns a phone sideways
// (even when Portrait Rotation Lock is on), then restores the previous
// orientation cleanly on dismissal (Close button, system Back, or dispose).
//
// Hosted at RootView rather than inside an inline LazyColumn row: rotating to
// landscape halves the chat viewport height and can recycle the row beneath,
// which would otherwise dispose a row-owned Dialog and snap back to portrait.

package me.yetone.alma.markdown

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandHorizontally
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.shrinkHorizontally
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.DpOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import me.yetone.alma.agents.LocalHerdrComputer
import me.yetone.alma.design.FullScreenCover
import me.yetone.alma.design.Hairline
import me.yetone.alma.design.IosFont
import me.yetone.alma.design.IosMenu
import me.yetone.alma.design.LocalDark
import me.yetone.alma.design.MenuItem
import me.yetone.alma.design.Motion
import me.yetone.alma.design.Sym
import me.yetone.alma.design.Sys
import me.yetone.alma.design.T
import me.yetone.alma.design.Theme
import me.yetone.alma.design.medium
import me.yetone.alma.design.pressable
import me.yetone.alma.design.semibold
import me.yetone.alma.design.sysFont
import me.yetone.alma.support.Haptics
import me.yetone.alma.support.L10n
import me.yetone.alma.support.OrientationLock
import me.yetone.alma.support.sharedStateOf
import org.commonmark.ext.gfm.strikethrough.Strikethrough
import org.commonmark.ext.gfm.tables.TableBlock
import org.commonmark.ext.gfm.tables.TableCell
import org.commonmark.ext.gfm.tables.TableRow
import org.commonmark.node.Code
import org.commonmark.node.Emphasis
import org.commonmark.node.HardLineBreak
import org.commonmark.node.HtmlInline
import org.commonmark.node.Image
import org.commonmark.node.Link
import org.commonmark.node.Node
import org.commonmark.node.SoftLineBreak
import org.commonmark.node.StrongEmphasis
import org.commonmark.node.Text
import java.util.UUID

// MARK: - Table Extraction & Export Helpers

/**
 * Columns whose words need more than there is [room] for: the widest give way
 * first, down to one width they share, until the table fits. None gets
 * narrower than [least]; a table that needs more even then scrolls sideways.
 * Cells had one line each before, so a sentence in a cell made the table many
 * screens wide (Discord: 许浩然).
 */
internal fun fitTableColumns(widths: IntArray, room: Int, least: Int) {
    if (room <= 0 || widths.sum() <= room) return
    val sorted = widths.sorted()
    var left = room
    var cap = least
    for (i in sorted.indices) {
        val share = left / (sorted.size - i)
        if (sorted[i] > share) {
            cap = maxOf(least, share)
            break
        }
        left -= sorted[i]
    }
    for (c in widths.indices) widths[c] = minOf(widths[c], cap)
}

internal fun extractTableRows(table: TableBlock): List<List<TableCell>> {
    val rows = mutableListOf<List<TableCell>>()
    fun collect(n: Node) {
        var c = n.firstChild
        while (c != null) {
            if (c is TableRow) {
                val cells = mutableListOf<TableCell>()
                var cell = c.firstChild
                while (cell != null) {
                    if (cell is TableCell) cells.add(cell)
                    cell = cell.next
                }
                rows.add(cells)
            } else {
                collect(c)
            }
            c = c.next
        }
    }
    collect(table)
    return rows
}

/** Reconstructs a clean GFM pipe table from parsed commonmark [rows]. */
internal fun tableToMarkdown(rows: List<List<TableCell>>): String {
    val cols = rows.maxOfOrNull { it.size } ?: 0
    if (cols == 0 || rows.isEmpty()) return ""
    val sb = StringBuilder()

    fun appendRow(cells: List<String>) {
        sb.append("| ")
        sb.append(cells.joinToString(" | "))
        sb.append(" |")
    }

    val header = List(cols) { c -> rows[0].getOrNull(c)?.let { cellToMarkdown(it) } ?: "" }
    appendRow(header)
    sb.append('\n')

    val alignments = List(cols) { c ->
        val align = rows.firstNotNullOfOrNull { it.getOrNull(c)?.alignment }
        when (align) {
            TableCell.Alignment.LEFT -> ":---"
            TableCell.Alignment.CENTER -> ":---:"
            TableCell.Alignment.RIGHT -> "---:"
            null -> "---"
        }
    }
    appendRow(alignments)

    for (r in 1 until rows.size) {
        sb.append('\n')
        val body = List(cols) { c -> rows[r].getOrNull(c)?.let { cellToMarkdown(it) } ?: "" }
        appendRow(body)
    }
    return sb.toString()
}

/** Tab-separated plain text export suitable for pasting into spreadsheets. */
internal fun tableToTsv(rows: List<List<TableCell>>): String {
    val cols = rows.maxOfOrNull { it.size } ?: 0
    if (cols == 0 || rows.isEmpty()) return ""
    return rows.joinToString("\n") { row ->
        (0 until cols).joinToString("\t") { c ->
            val plain = row.getOrNull(c)?.let { cellToPlainText(it) } ?: ""
            plain.replace('\t', ' ').replace("\r\n", " ").replace('\n', ' ').trim()
        }
    }
}

private fun cellToMarkdown(node: Node): String {
    val sb = StringBuilder()
    fun walk(n: Node) {
        var c = n.firstChild
        while (c != null) {
            when (c) {
                is Text -> sb.append(c.literal.replace("|", "\\|"))
                is Code -> {
                    val lit = c.literal.replace("|", "\\|")
                    val fence = if ('`' in lit) "``" else "`"
                    val pad = if (fence.length > 1 && (lit.startsWith("`") || lit.endsWith("`"))) " " else ""
                    sb.append(fence).append(pad).append(lit).append(pad).append(fence)
                }
                is StrongEmphasis -> { sb.append("**"); walk(c); sb.append("**") }
                is Emphasis -> { sb.append("*"); walk(c); sb.append("*") }
                is Strikethrough -> { sb.append("~~"); walk(c); sb.append("~~") }
                is Link -> {
                    sb.append('[')
                    walk(c)
                    sb.append("](").append(c.destination ?: "").append(')')
                }
                is Image -> {
                    sb.append("![")
                    walk(c)
                    sb.append("](").append(c.destination ?: "").append(')')
                }
                is SoftLineBreak, is HardLineBreak -> sb.append(' ')
                is HtmlInline -> sb.append(c.literal)
                else -> walk(c)
            }
            c = c.next
        }
    }
    walk(node)
    return sb.toString().trim()
}

private fun cellToPlainText(node: Node): String {
    val sb = StringBuilder()
    fun walk(n: Node) {
        var c = n.firstChild
        while (c != null) {
            when (c) {
                is Text -> sb.append(c.literal)
                is Code -> sb.append(c.literal)
                is SoftLineBreak, is HardLineBreak -> sb.append(' ')
                else -> walk(c)
            }
            c = c.next
        }
    }
    walk(node)
    return sb.toString()
}

// MARK: - Orientation Lifecycle Controller

internal interface TableOrientationDriver {
    val currentMask: OrientationLock.Mask
    val turnsFreely: Boolean
    val isSideways: Boolean
    fun allow(mask: OrientationLock.Mask)
    fun pin(mask: OrientationLock.Mask, toward: OrientationLock.Mask)
}

internal object LiveTableOrientationDriver : TableOrientationDriver {
    override val currentMask: OrientationLock.Mask get() = OrientationLock.mask
    override val turnsFreely: Boolean get() = OrientationLock.turnsFreely
    override val isSideways: Boolean get() = OrientationLock.isSideways
    override fun allow(mask: OrientationLock.Mask) = OrientationLock.allow(mask)
    override fun pin(mask: OrientationLock.Mask, toward: OrientationLock.Mask) = OrientationLock.pin(mask, toward)
}

/**
 * Manages entering landscape when a Markdown table opens full screen and
 * cleanly restoring the pre-fullscreen orientation on dismissal.
 *
 * - On phones (`turnsFreely == false`): sets [OrientationLock.Mask.Landscape]
 *   (`SCREEN_ORIENTATION_SENSOR_LANDSCAPE`), rotating immediately even under
 *   Portrait Rotation Lock while still allowing either landscape side.
 * - On exit: restores the previous mask, actively rotating back to portrait
 *   via [OrientationLock.pin] if the user entered from portrait and the window
 *   is still sideways (then `MainActivity.onConfigurationChanged` hands back
 *   `SCREEN_ORIENTATION_USER` once portrait settles).
 * - On tablets and foldables (`turnsFreely == true`): never forces rotation.
 */
internal class TableFullscreenOrientationController(
    private val driver: TableOrientationDriver = LiveTableOrientationDriver,
) {
    data class SavedState(val mask: OrientationLock.Mask, val wasSideways: Boolean)

    var saved: SavedState? = null
        private set

    val isActive: Boolean get() = saved != null

    fun enter() {
        if (saved != null) return
        val snapshot = SavedState(mask = driver.currentMask, wasSideways = driver.isSideways)
        saved = snapshot
        if (driver.turnsFreely) return
        driver.allow(OrientationLock.Mask.Landscape)
    }

    fun exit() {
        val previous = saved ?: return
        saved = null
        if (driver.turnsFreely) return
        val priorWasLandscapeLock = previous.mask == OrientationLock.Mask.Landscape ||
            previous.mask == OrientationLock.Mask.LandscapeLeft ||
            previous.mask == OrientationLock.Mask.LandscapeRight
        val shouldReturnPortrait = previous.mask == OrientationLock.Mask.Portrait ||
            (!previous.wasSideways && !priorWasLandscapeLock)
        if (shouldReturnPortrait && previous.mask != OrientationLock.Mask.Portrait && driver.isSideways) {
            driver.pin(previous.mask, OrientationLock.Mask.Portrait)
        } else {
            driver.allow(previous.mask)
        }
    }
}

// MARK: - Presenter

/**
 * Global presenter for fullscreen Markdown tables, owned above LazyColumn so
 * orientation changes never dispose the fullscreen overlay.
 */
object MarkdownTablePresenter {
    data class Item(
        val id: String = UUID.randomUUID().toString(),
        val table: TableBlock,
        val rows: List<List<TableCell>>,
        val columnCount: Int,
        val herdrComputer: String? = null,
        val openOnComputer: ((String) -> Unit)? = null,
    ) {
        val totalRowCount: Int get() = rows.size
    }

    var active by sharedStateOf<Item?>(null)
        private set

    internal val orientation = TableFullscreenOrientationController()

    fun present(
        table: TableBlock,
        herdrComputer: String? = null,
        openOnComputer: ((String) -> Unit)? = null,
    ) {
        val rows = extractTableRows(table)
        val cols = rows.maxOfOrNull { it.size } ?: 0
        if (cols == 0) return
        active = Item(
            table = table,
            rows = rows,
            columnCount = cols,
            herdrComputer = herdrComputer,
            openOnComputer = openOnComputer,
        )
    }

    fun dismiss() {
        active = null
        orientation.exit()
    }
}

// MARK: - Inline Table Card (Top-Right Maximize Button)

@Composable
internal fun MarkdownTableCard(table: TableBlock) {
    val rows = remember(table) { extractTableRows(table) }
    val cols = rows.maxOfOrNull { it.size } ?: 0
    if (cols == 0) return
    val sep = Theme.Surface.separator
    val shape = RoundedCornerShape(Theme.Radius.code)
    val herdrComputer = LocalHerdrComputer.current
    val openOnComputer = LocalOpenOnComputer.current
    val expandDesc = L10n.tr("Expand table")

    Column(
        Modifier
            .fillMaxWidth()
            .clip(shape)
            .border(1.dp, sep, shape),
    ) {
        // Compact top bar with a top-right maximize button; sits cleanly above
        // header cells and stays pinned while wide tables scroll horizontally.
        DisableSelection {
            Row(
                Modifier
                    .fillMaxWidth()
                    .height(32.dp)
                    .background(Theme.Surface.codeBlock)
                    .padding(horizontal = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                T("Table", IosFont.caption.medium, Sys.secondaryLabel, maxLines = 1)
                Spacer(Modifier.weight(1f))
                Box(
                    Modifier
                        .size(28.dp, 24.dp)
                        .semantics {
                            contentDescription = expandDesc
                            testTag = "markdown.table.expand"
                        }
                        .pressable(scale = 0.92f, dim = 0.75f) {
                            Haptics.selection()
                            MarkdownTablePresenter.present(table, herdrComputer, openOnComputer)
                        },
                    contentAlignment = Alignment.Center,
                ) {
                    Sym("arrow.up.left.and.arrow.down.right", IosFont.caption.semibold, Sys.secondaryLabel)
                }
            }
        }
        Hairline()
        val rowEdges = remember(rows.size) { IntArray(rows.size) }
        Layout(
            content = {
                rows.forEachIndexed { r, row ->
                    for (c in 0 until cols) {
                        val cell = row.getOrNull(c)
                        Box(Modifier.padding(horizontal = 12.dp, vertical = 8.dp)) {
                            if (cell != null) {
                                val align = when (cell.alignment) {
                                    TableCell.Alignment.CENTER -> TextAlign.Center
                                    TableCell.Alignment.RIGHT -> TextAlign.End
                                    else -> TextAlign.Start
                                }
                                MdInlineText(
                                    cell,
                                    sysFont(17).copy(
                                        fontSize = 15.sp,
                                        lineHeight = 20.sp,
                                        fontWeight = if (r == 0) FontWeight.SemiBold else FontWeight.Normal,
                                    ),
                                    Modifier.fillMaxWidth(),
                                    align,
                                )
                            }
                        }
                    }
                }
            },
            modifier = Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).drawWithContent {
                drawContent()
                // `.insideHorizontalBorders`
                for (i in 0 until rows.size - 1) {
                    val y = rowEdges[i].toFloat()
                    drawLine(sep, Offset(0f, y), Offset(size.width, y), 1.dp.toPx())
                }
            },
        ) { measurables, constraints ->
            // The width in sight: the scroll leaves it as the least the table may be.
            // A BoxWithConstraints read it before, a composition of its own for
            // every table in every row laid out (postmortem/422).
            val minTotalW = constraints.minWidth
            val minW = 72.dp.roundToPx()
            val widths = IntArray(cols) { minW }
            measurables.forEachIndexed { i, m ->
                val c = i % cols
                widths[c] = maxOf(widths[c], m.maxIntrinsicWidth(Constraints.Infinity))
            }
            fitTableColumns(widths, minTotalW, 180.dp.roundToPx())
            val naturalW = widths.sum()
            if (naturalW in 1 until minTotalW) {
                val extra = minTotalW - naturalW
                val perCol = extra / cols
                val rem = extra % cols
                for (c in 0 until cols) {
                    widths[c] += perCol + if (c < rem) 1 else 0
                }
            }
            val placeables = measurables.mapIndexed { i, m ->
                m.measure(Constraints.fixedWidth(widths[i % cols]))
            }
            val heights = IntArray(rows.size)
            placeables.forEachIndexed { i, p ->
                val r = i / cols
                heights[r] = maxOf(heights[r], p.height)
            }
            val totalW = maxOf(minTotalW, widths.sum())
            val totalH = heights.sum()
            var acc = 0
            heights.forEachIndexed { r, h ->
                acc += h
                rowEdges[r] = acc
            }
            layout(totalW, totalH) {
                var y = 0
                for (r in rows.indices) {
                    var x = 0
                    for (c in 0 until cols) {
                        placeables[r * cols + c].placeRelative(x, y)
                        x += widths[c]
                    }
                    y += heights[r]
                }
            }
        }
    }
}

// MARK: - Fullscreen Host & Viewer

@Composable
fun MarkdownTableFullscreenHost() {
    val item = MarkdownTablePresenter.active
    // Beside the cover, not in it: given back as it starts to go.
    if (item != null) DisposableEffect(Unit) {
        MarkdownTablePresenter.orientation.enter()
        onDispose { MarkdownTablePresenter.orientation.exit() }
    }
    FullScreenCover(visible = item != null, onDismiss = { MarkdownTablePresenter.dismiss() }, inPage = true) {
        if (item != null) {
            CompositionLocalProvider(
                LocalHerdrComputer provides item.herdrComputer,
                LocalOpenOnComputer provides item.openOnComputer,
            ) {
                MarkdownTableFullscreenView(item) {
                    Haptics.selection()
                    MarkdownTablePresenter.dismiss()
                }
            }
        }
    }
}

@Composable
private fun MarkdownTableFullscreenView(
    item: MarkdownTablePresenter.Item,
    onClose: () -> Unit,
) {
    val dark = LocalDark.current
    val clipboard = LocalClipboardManager.current
    val scope = rememberCoroutineScope()
    var copyMenuOpen by remember { mutableStateOf(false) }
    var copied by remember { mutableStateOf(false) }
    var copyJob by remember { mutableStateOf<Job?>(null) }

    DisposableEffect(Unit) {
        onDispose { copyJob?.cancel() }
    }

    fun copyText(text: String) {
        clipboard.setText(AnnotatedString(text))
        Haptics.impact(Haptics.Impact.Light)
        copyJob?.cancel()
        copied = true
        copyJob = scope.launch {
            delay(1500)
            copied = false
        }
    }

    val copyDesc = L10n.tr("Copy")
    val closeDesc = L10n.tr("Close")

    Column(
        Modifier
            .fillMaxSize()
            .background(Theme.Surface.background)
            .semantics { testTag = "markdown.table.fullscreen" },
    ) {
        // Toolbar respecting notch / Dynamic Island / status bar safe area.
        Row(
            Modifier
                .fillMaxWidth()
                .background(Theme.Surface.background)
                .windowInsetsPadding(WindowInsets.safeDrawing.only(WindowInsetsSides.Top + WindowInsetsSides.Horizontal))
                .padding(horizontal = 16.dp, vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                modifier = Modifier.weight(1f),
            ) {
                T("Table", IosFont.subheadline.semibold, Theme.Text.primary, maxLines = 1)
                T("${item.columnCount} × ${item.totalRowCount}", IosFont.caption, Sys.secondaryLabel, maxLines = 1)
            }

            // Copy Markdown / Copy TSV menu button.
            Box {
                val tint = if (copied) Motion.copiedTint(dark) else Theme.Text.primary
                Row(
                    Modifier
                        .height(32.dp)
                        .clip(CircleShape)
                        .background(Theme.Surface.code)
                        .padding(horizontal = if (copied) 10.dp else 8.dp)
                        .semantics {
                            contentDescription = copyDesc
                            testTag = "markdown.table.copy"
                        }
                        .pressable(scale = 0.92f, dim = 0.75f) { copyMenuOpen = true },
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    AnimatedVisibility(
                        visible = copied,
                        enter = fadeIn(tween(150, easing = Motion.enter)) + expandHorizontally(Motion.snappySize),
                        exit = fadeOut(tween(110, easing = Motion.enter)) + shrinkHorizontally(Motion.snappySize),
                    ) {
                        T("Copied", IosFont.caption.medium, tint, maxLines = 1)
                    }
                    AnimatedContent(
                        targetState = copied,
                        transitionSpec = {
                            (scaleIn(initialScale = 0.9f, animationSpec = Motion.pop()) + fadeIn(tween(150, easing = Motion.enter)))
                                .togetherWith(scaleOut(targetScale = 0.9f, animationSpec = tween(110, easing = Motion.enter)) + fadeOut(tween(110, easing = Motion.enter)))
                        },
                        label = "table-copy-ic",
                    ) { isCopied ->
                        Sym(if (isCopied) "checkmark" else "doc.on.doc", IosFont.subheadline.semibold, tint)
                    }
                }
                IosMenu(
                    expanded = copyMenuOpen,
                    onDismiss = { copyMenuOpen = false },
                    alignment = Alignment.TopEnd,
                    offset = DpOffset(0.dp, 36.dp),
                    width = 210.dp,
                    items = listOf(
                        MenuItem("Copy Markdown", symbol = "doc.on.doc") {
                            copyText(tableToMarkdown(item.rows))
                        },
                        MenuItem("Copy TSV", symbol = "doc.text") {
                            copyText(tableToTsv(item.rows))
                        },
                    ),
                )
            }

            // Close button.
            Box(
                Modifier
                    .size(32.dp)
                    .clip(CircleShape)
                    .background(Theme.Surface.code)
                    .semantics {
                        contentDescription = closeDesc
                        testTag = "markdown.table.close"
                    }
                    .pressable(scale = 0.92f, dim = 0.75f, onClick = onClose),
                contentAlignment = Alignment.Center,
            ) {
                Sym("xmark", IosFont.subheadline.semibold, Theme.Text.primary)
            }
        }

        Hairline()

        // Bidirectional scrollable viewport with sticky header row.
        BoxWithConstraints(
            Modifier
                .weight(1f)
                .fillMaxWidth()
                .windowInsetsPadding(WindowInsets.safeDrawing.only(WindowInsetsSides.Horizontal + WindowInsetsSides.Bottom)),
        ) {
            val viewportW = constraints.maxWidth
            val hScroll = rememberScrollState()
            val vScroll = rememberScrollState()
            Box(
                Modifier
                    .fillMaxSize()
                    .verticalScroll(vScroll)
                    .horizontalScroll(hScroll),
            ) {
                SelectionContainer {
                    FullscreenTableGrid(
                        rows = item.rows,
                        cols = item.columnCount,
                        minTotalWidthPx = viewportW,
                        headerOffsetY = { vScroll.value.toFloat().coerceAtLeast(0f) },
                    )
                }
            }
        }
    }
}

@Composable
private fun FullscreenTableGrid(
    rows: List<List<TableCell>>,
    cols: Int,
    minTotalWidthPx: Int,
    headerOffsetY: () -> Float,
) {
    val sep = Theme.Surface.separator
    val headerBg = Theme.Surface.codeBlock
    val altBg = Theme.Surface.codeBlock.copy(alpha = 0.45f)
    val bodyBg = Theme.Surface.background
    val stride = cols + 1
    val measuredColWidths = remember(cols) { IntArray(cols) }

    Layout(
        content = {
            rows.forEachIndexed { r, row ->
                val isHeader = r == 0
                val stickyMod = if (isHeader) Modifier.graphicsLayer { translationY = headerOffsetY() } else Modifier
                // Child 0 of each row group: full-width row background, vertical cell hairlines, and bottom rule.
                Column(
                    stickyMod.drawWithContent {
                        drawContent()
                        val lineW = 0.5.dp.toPx()
                        val lineColor = sep.copy(alpha = 0.35f)
                        var x = 0f
                        for (c in 0 until cols - 1) {
                            x += measuredColWidths[c].toFloat()
                            drawLine(lineColor, Offset(x, 0f), Offset(x, size.height), lineW)
                        }
                    },
                ) {
                    Box(
                        Modifier
                            .weight(1f)
                            .fillMaxWidth()
                            .background(if (isHeader) headerBg else if (r % 2 == 0) altBg else bodyBg),
                    )
                    Box(
                        Modifier
                            .fillMaxWidth()
                            .height(if (isHeader) 1.dp else 0.5.dp)
                            .background(sep.copy(alpha = if (isHeader) 1f else 0.7f)),
                    )
                }
                // Children 1..cols of each row group: cells measured once at their column width.
                for (c in 0 until cols) {
                    val cell = row.getOrNull(c)
                    val align = when (cell?.alignment) {
                        TableCell.Alignment.CENTER -> TextAlign.Center
                        TableCell.Alignment.RIGHT -> TextAlign.End
                        else -> TextAlign.Start
                    }
                    Box(stickyMod.padding(horizontal = 14.dp, vertical = 10.dp)) {
                        if (cell != null) {
                            MdInlineText(
                                cell,
                                sysFont(17).copy(
                                    fontSize = 15.sp,
                                    lineHeight = 21.sp,
                                    fontWeight = if (isHeader) FontWeight.SemiBold else FontWeight.Normal,
                                ),
                                Modifier.fillMaxWidth(),
                                align,
                            )
                        }
                    }
                }
            }
        },
    ) { measurables, _ ->
        val minColW = 88.dp.roundToPx()
        val maxColW = 360.dp.roundToPx()
        val colWidths = IntArray(cols) { minColW }

        for (r in rows.indices) {
            val base = r * stride
            for (c in 0 until cols) {
                val m = measurables[base + 1 + c]
                val ideal = m.maxIntrinsicWidth(Constraints.Infinity).coerceIn(minColW, maxColW)
                if (ideal > colWidths[c]) colWidths[c] = ideal
            }
        }

        val naturalW = colWidths.sum()
        if (naturalW in 1 until minTotalWidthPx) {
            val extra = minTotalWidthPx - naturalW
            val perCol = extra / cols
            val rem = extra % cols
            for (c in 0 until cols) {
                colWidths[c] += perCol + if (c < rem) 1 else 0
            }
        }
        colWidths.copyInto(measuredColWidths)

        val totalW = maxOf(minTotalWidthPx, colWidths.sum())
        val minHeaderH = 40.dp.roundToPx()
        val minBodyH = 38.dp.roundToPx()
        val rowHeights = IntArray(rows.size)
        val cellPlaceables = Array(rows.size * cols) { idx ->
            val r = idx / cols
            val c = idx % cols
            measurables[r * stride + 1 + c].measure(Constraints.fixedWidth(colWidths[c]))
        }

        for (r in rows.indices) {
            var h = if (r == 0) minHeaderH else minBodyH
            for (c in 0 until cols) {
                h = maxOf(h, cellPlaceables[r * cols + c].height)
            }
            rowHeights[r] = h
        }

        val bgPlaceables = Array(rows.size) { r ->
            measurables[r * stride].measure(Constraints.fixed(totalW, rowHeights[r]))
        }

        val totalH = rowHeights.sum()
        layout(totalW, totalH) {
            var y = 0
            for (r in rows.indices) {
                val isHeader = r == 0
                val rowH = rowHeights[r]
                bgPlaceables[r].placeRelative(0, y, zIndex = if (isHeader) 10f else 0f)
                var x = 0
                for (c in 0 until cols) {
                    val p = cellPlaceables[r * cols + c]
                    val dy = (rowH - p.height) / 2
                    p.placeRelative(x, y + dy, zIndex = if (isHeader) 11f else 1f)
                    x += colWidths[c]
                }
                y += rowH
            }
        }
    }
}
