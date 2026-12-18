package org.tilecast.player.content

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test

class ApprovedInstallHandoffTest {
    private val ready = UpdateUiState("test-deployment", "current", "next", "ready", 43, 43, "verified",
        installReady = true, releaseId = "release", artifactId = "artifact", expectedSha256 = "a".repeat(64),
        expectedVersionCode = 23, exactPath = "/test-data/release-artifact.apk")

    @Test fun defaultUsesSystemOnlyAndRetainsTheVerifiedArtifactIdentity() = runBlocking {
        var saved: UpdateUiState? = null
        val result = submitApprovedInstall(ready, false, {}, { saved = it }, { error("old-TV route is opt-in") }) {
            assertEquals(ready.exactPath, it.exactPath); assertEquals(ready.expectedSha256, it.expectedSha256); true
        }
        assertEquals(true, result?.usedSystemInstaller)
        assertEquals(result?.state, saved)
        assertEquals(false, saved?.installReady)
    }

    @Test fun acceptedOptInDoesNotStartASecondInstaller() = runBlocking {
        val saved = mutableListOf<UpdateUiState>()
        val result = submitApprovedInstall(ready, true, {}, { saved += it }, { true }, { error("duplicate handoff") })
        assertEquals(false, result?.usedSystemInstaller)
        assertEquals(listOf(result!!.state), saved)
    }

    @Test fun twoRefusalsRestoreTheExactDurableReadyStateForRestart() = runBlocking {
        val saved = mutableListOf<UpdateUiState>()
        val result = submitApprovedInstall(ready, true, {}, { saved += it }, { false }, { false })
        assertNull(result)
        assertEquals(listOf("installing", "ready"), saved.map { it.state })
        assertEquals(ready, saved.last())
    }

    @Test fun refusingOptInFallsBackToTheSameVerifiedSystemArtifact() = runBlocking {
        val calls = mutableListOf<UpdateUiState>()
        val result = submitApprovedInstall(ready, true, {}, {}, { calls += it; false }, { calls += it; true })
        assertEquals(true, result?.usedSystemInstaller)
        assertEquals(listOf(ready.expectedSha256, ready.expectedSha256), calls.map { it.expectedSha256 })
        assertEquals(listOf(ready.exactPath, ready.exactPath), calls.map { it.exactPath })
    }

    @Test fun secondApprovalWhileTheSystemIsSubmittingIsRefused() = runBlocking {
        val gate = InstallHandoffGate()
        val started = CompletableDeferred<Unit>()
        val finish = CompletableDeferred<Unit>()
        val original = async { gate.runExclusive {
            submitApprovedInstall(ready, false, {}, {}, { error("unexpected opt-in") }) {
                started.complete(Unit); finish.await(); true
            }
        } }
        started.await()
        assertNull(gate.runExclusive { "duplicate" })
        finish.complete(Unit)
        assertEquals(true, original.await()?.usedSystemInstaller)
        assertEquals("released", gate.runExclusive { "released" })
    }
}
