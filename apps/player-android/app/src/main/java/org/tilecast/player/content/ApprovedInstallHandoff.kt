package org.tilecast.player.content

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext

data class UpdateUiState(
    val deploymentId: String, val currentVersion: String, val newVersion: String,
    val state: String, val downloadedBytes: Long, val expectedBytes: Long, val message: String,
    val permissionRequired: Boolean = false, val installReady: Boolean = false,
    val maintenanceAt: String? = null, val errorCode: String? = null,
    val releaseId: String? = null, val artifactId: String? = null, val expectedSha256: String? = null,
    val expectedVersionCode: Long? = null, val exactPath: String? = null,
)

/**
 * Runs blocking file work off the caller's dispatcher. It is not cancellable: a session that
 * Android already accepted must still be recorded by the caller.
 */
internal suspend fun <T> blockingIo(block:()->T):T=withContext(Dispatchers.IO+NonCancellable){block()}

/** Lets one install handoff finish once started; a second approval while one runs is refused. */
internal class InstallHandoffGate {
    private val busy=java.util.concurrent.atomic.AtomicBoolean(false)
    suspend fun <T> runExclusive(block:suspend()->T):T?{
        currentCoroutineContext().ensureActive()
        if(!busy.compareAndSet(false,true))return null
        try{return withContext(NonCancellable){block()}}finally{busy.set(false)}
    }
}

internal data class ApprovedSubmission(val state: UpdateUiState, val usedSystemInstaller: Boolean)

/** The already-approved handoff never changes package trust or chooses an APK.
 * Both production submitters reopen and verify the exact staged artifact. */
internal suspend fun submitApprovedInstall(
    state: UpdateUiState,
    legacyEnabled: Boolean,
    announce: (UpdateUiState) -> Unit,
    persist: (UpdateUiState) -> Unit,
    submitLegacy: suspend (UpdateUiState) -> Boolean,
    submitSystem: suspend (UpdateUiState) -> Boolean,
): ApprovedSubmission? {
    val preparing = state.copy(state = "installing", message = "Preparing the update for Android", installReady = false)
    announce(preparing)
    if (legacyEnabled) {
        val local = preparing.copy(message = "Installing verified update through local ADB")
        // An opted-in older TV may restart after the installer accepts the APK.
        persist(local)
        if (submitLegacy(local)) return ApprovedSubmission(local, false)
    }
    if (!submitSystem(preparing)) {
        // Undo the durable old-TV handoff, not just the transient UI banner.
        if (legacyEnabled) persist(state) else announce(state)
        return null
    }
    val installed = preparing.copy(message = "Complete installation in the Android prompt")
    persist(installed)
    return ApprovedSubmission(installed, true)
}
