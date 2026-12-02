package app.wakelink.android.inbox

import android.Manifest
import android.net.Uri
import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.DeleteSweep
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.GraphicEq
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.PrimaryTabRow
import androidx.compose.material3.Tab
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import app.wakelink.android.R
import app.wakelink.android.crypto.fromB64
import app.wakelink.android.data.ArchivedWake
import app.wakelink.android.data.ReceivedWakes
import app.wakelink.android.data.SentWakes
import app.wakelink.android.images.ImageFileView
import app.wakelink.android.images.ImageViewerDialog
import app.wakelink.android.sounds.ImageCache
import app.wakelink.android.sounds.SoundCache
import app.wakelink.android.sounds.SoundPreview
import app.wakelink.android.sounds.SoundSaver
import app.wakelink.android.sounds.SoundRef
import app.wakelink.android.sounds.parseSoundRef
import app.wakelink.android.ui.components.Avatar
import app.wakelink.android.ui.theme.WakeTheme
import java.io.File
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import kotlinx.coroutines.launch

private const val MEDIA_TIMEOUT_MS = 30_000L

/** A received voice note is played through to the end, up to the longest upload. */
private const val PLAYBACK_LIMIT_MS = 5 * 60 * 1000L

/**
 * What came with wakes (messages, pictures, recordings), to look at or listen
 * to after the alarm, and what this user sent with theirs.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun InboxScreen(onDone: () -> Unit) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val received = remember { ReceivedWakes(context) }
    val sent = remember { SentWakes(context) }
    var sentTab by rememberSaveable { mutableStateOf(false) }
    val store = if (sentTab) sent else received
    val receivedWakes by received.all.collectAsState(initial = emptyList())
    val sentWakes by sent.all.collectAsState(initial = emptyList())
    val wakes = if (sentTab) sentWakes else receivedWakes
    var confirmClear by remember { mutableStateOf(false) }

    LaunchedEffect(receivedWakes) {
        received.markSeen()
        WakeMessageNotifier.cancelAll(context)
    }
    DisposableEffect(Unit) { onDispose { SoundPreview.stop() } }

    if (confirmClear) {
        AlertDialog(
            onDismissRequest = { confirmClear = false },
            title = { Text(stringResource(if (sentTab) R.string.inbox_clear_sent_title else R.string.inbox_clear_title)) },
            confirmButton = {
                TextButton(onClick = {
                    confirmClear = false
                    SoundPreview.stop()
                    scope.launch { store.clear() }
                }) { Text(stringResource(R.string.inbox_clear), color = MaterialTheme.colorScheme.error) }
            },
            dismissButton = { TextButton(onClick = { confirmClear = false }) { Text(stringResource(R.string.common_cancel)) } },
        )
    }

    Scaffold(
        containerColor = MaterialTheme.colorScheme.background,
        topBar = {
            Column {
                TopAppBar(
                    title = { Text(stringResource(R.string.inbox_title)) },
                    navigationIcon = {
                        IconButton(onClick = onDone) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = stringResource(R.string.common_back)) }
                    },
                    actions = {
                        if (wakes.isNotEmpty()) {
                            IconButton(onClick = { confirmClear = true }) {
                                Icon(Icons.Rounded.DeleteSweep, contentDescription = stringResource(R.string.inbox_clear))
                            }
                        }
                    },
                    colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.background),
                )
                PrimaryTabRow(selectedTabIndex = if (sentTab) 1 else 0, containerColor = MaterialTheme.colorScheme.background) {
                    Tab(selected = !sentTab, onClick = { sentTab = false }, text = { Text(stringResource(R.string.inbox_tab_received)) })
                    Tab(selected = sentTab, onClick = { sentTab = true }, text = { Text(stringResource(R.string.inbox_tab_sent)) })
                }
            }
        },
    ) { innerPadding ->
        if (wakes.isEmpty()) {
            Box(Modifier.fillMaxSize().padding(innerPadding).padding(32.dp), contentAlignment = Alignment.Center) {
                Text(
                    stringResource(if (sentTab) R.string.inbox_empty_sent else R.string.inbox_empty),
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    textAlign = TextAlign.Center,
                )
            }
            return@Scaffold
        }
        LazyColumn(
            contentPadding = PaddingValues(start = 16.dp, end = 16.dp, top = 12.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
            modifier = Modifier.fillMaxSize().padding(innerPadding),
        ) {
            items(wakes, key = { (if (sentTab) "s" else "r") + it.triggerId }) { wake ->
                WakeCard(wake, sent = sentTab, onDelete = { scope.launch { store.remove(wake.triggerId) } })
            }
        }
    }
}

private val timeFormat = DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)

@Composable
private fun WakeCard(wake: ArchivedWake, sent: Boolean, onDelete: () -> Unit) {
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        shape = MaterialTheme.shapes.large,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                Avatar(wake.peer, size = 36.dp)
                Column(Modifier.weight(1f)) {
                    Text(
                        if (sent) stringResource(R.string.inbox_to, wake.peer) else wake.peer,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Text(
                        timeFormat.format(Instant.ofEpochMilli(wake.at).atZone(ZoneId.systemDefault())),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    if (wake.missed) {
                        Text(
                            stringResource(R.string.inbox_missed),
                            style = MaterialTheme.typography.bodySmall,
                            color = WakeTheme.status.warning,
                        )
                    }
                }
                IconButton(onClick = onDelete) {
                    Icon(Icons.Rounded.Close, contentDescription = stringResource(R.string.inbox_delete))
                }
            }
            wake.message?.let { Text(it, style = MaterialTheme.typography.bodyLarge) }
            (parseSoundRef(wake.sound) as? SoundRef.Custom)?.let { ref -> WakeSound(ref, wake.soundKey, wake.peer) }
            (parseSoundRef(wake.image) as? SoundRef.Custom)?.let { ref -> WakeImage(ref, wake.imageKey) }
        }
    }
}

/** The cached picture, or a fresh download if the cache has since let it go. */
@Composable
private fun WakeImage(ref: SoundRef.Custom, imageKey: String?) {
    val context = LocalContext.current
    // Unit = still loading, null = unavailable.
    val file by produceState<Any?>(Unit, ref) {
        value = ImageCache.obtain(context, ref, MEDIA_TIMEOUT_MS, imageKey?.fromB64())
    }
    var viewing by remember { mutableStateOf(false) }
    when (val f = file) {
        is File -> {
            Box(Modifier.fillMaxWidth().clip(RoundedCornerShape(16.dp))) {
                ImageFileView(f, modifier = Modifier.fillMaxWidth())
                // Over the image, since the ImageView would take the tap itself.
                Box(Modifier.matchParentSize().clickable { viewing = true })
            }
            if (viewing) ImageViewerDialog(f, onDismiss = { viewing = false })
        }
        Unit -> Box(Modifier.fillMaxWidth().heightIn(min = 120.dp), contentAlignment = Alignment.Center) {
            CircularProgressIndicator()
        }
        else -> Unavailable(R.string.inbox_image_unavailable)
    }
}

/**
 * A recording or audio file that came with the wake: play it back on the
 * media stream, or save it to Downloads.
 */
@Composable
private fun WakeSound(ref: SoundRef.Custom, soundKey: String?, peer: String) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    // Unit = still loading, null = unavailable.
    val file by produceState<Any?>(Unit, ref) {
        value = SoundCache.obtain(context, ref, MEDIA_TIMEOUT_MS, soundKey?.fromB64())
    }
    val playing by SoundPreview.playing.collectAsState()
    var saving by remember { mutableStateOf(false) }
    val f = file as? File

    fun save(target: File) {
        saving = true
        scope.launch {
            val ok = SoundSaver.save(context, target, peer)
            saving = false
            Toast.makeText(context, if (ok) R.string.inbox_sound_saved else R.string.inbox_sound_save_failed, Toast.LENGTH_SHORT).show()
        }
    }
    val storagePermission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted && f != null) save(f) else Toast.makeText(context, R.string.inbox_sound_save_failed, Toast.LENGTH_SHORT).show()
    }

    when (file) {
        Unit -> Box(Modifier.fillMaxWidth().heightIn(min = 48.dp), contentAlignment = Alignment.Center) {
            CircularProgressIndicator()
        }
        null -> Unavailable(R.string.inbox_sound_unavailable)
        else -> if (f != null) {
            val uri = remember(f) { Uri.fromFile(f) }
            val isPlaying = playing == uri
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                modifier = Modifier.fillMaxWidth(),
            ) {
                IconButton(onClick = {
                    if (isPlaying) SoundPreview.stop()
                    else SoundPreview.playUri(context, uri, loop = false, durationMs = PLAYBACK_LIMIT_MS, asMedia = true)
                }) {
                    Icon(
                        if (isPlaying) Icons.Rounded.Stop else Icons.Rounded.PlayArrow,
                        contentDescription = stringResource(if (isPlaying) R.string.inbox_sound_stop else R.string.inbox_sound_play),
                    )
                }
                Icon(Icons.Rounded.GraphicEq, contentDescription = null, tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(stringResource(R.string.inbox_sound), style = MaterialTheme.typography.bodyLarge, modifier = Modifier.weight(1f))
                IconButton(
                    enabled = !saving,
                    onClick = {
                        if (SoundSaver.needsStoragePermission) {
                            storagePermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
                        } else {
                            save(f)
                        }
                    },
                ) {
                    Icon(Icons.Rounded.Download, contentDescription = stringResource(R.string.inbox_sound_save))
                }
            }
        }
    }
}

@Composable
private fun Unavailable(text: Int) {
    Text(
        stringResource(text),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}
