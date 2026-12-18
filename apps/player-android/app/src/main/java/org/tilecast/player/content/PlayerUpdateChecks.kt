package org.tilecast.player.content

import android.os.Build
import java.io.File
import java.time.Instant
import kotlinx.coroutines.CancellationException
import org.tilecast.player.network.ApiException
import org.tilecast.player.network.PlayerUpdateMetadata

data class ArchiveMetadata(val applicationId:String,val versionCode:Long,val certificateSha256:String,val artifactSizeBytes:Long=0,val artifactSha256:String="")

object PlayerUpdateVerifier {
    fun validate(expectedApplicationId: String,remote:PlayerUpdateMetadata,currentVersionCode:Long,sdk:Int,archive:ArchiveMetadata,installedCertificateSha256:String){
        require(remote.applicationId==expectedApplicationId && archive.applicationId==expectedApplicationId){"package_name_mismatch"}
        require(remote.versionCode>currentVersionCode && archive.versionCode==remote.versionCode){"version_downgrade_or_mismatch"}
        require(remote.minimumSdk<=sdk){"device_incompatible"}
        require(archive.artifactSizeBytes==0L || archive.artifactSizeBytes==remote.apkSizeBytes){"artifact_size_mismatch"}
        require(archive.artifactSha256.isBlank() || archive.artifactSha256.equals(remote.apkSha256,true)){"artifact_hash_mismatch"}
        require(archive.certificateSha256.equals(remote.signingCertificateSha256,true)){"certificate_mismatch"}
        require(archive.certificateSha256.equals(installedCertificateSha256,true)){"installed_certificate_mismatch"}
    }
}

object PlayerUpdateInstallPolicy {
    fun canRequestUnattended(sdk:Int):Boolean=sdk>=Build.VERSION_CODES.S
}

/**
 * Where an update goes when the process died while its APK was being staged into a PackageInstaller
 * session. No installer result will ever arrive for it, so the person gets a retry, or the server a failure.
 */
internal fun interruptedStagingState(state:UpdateUiState,stagedFileExists:Boolean):UpdateUiState =
    if(stagedFileExists)state.copy(state="waiting_for_user",message="Installation was interrupted. Install the update to continue.",permissionRequired=false,installReady=true,errorCode=null)
    else state.copy(state="failed",message="The staged update is missing. Deploy the update again.",permissionRequired=false,installReady=false,errorCode="staged_update_missing")

/** The state of a verified update whose installation waits for Takeover playback to end. */
internal fun takeoverDelayedState(state:UpdateUiState,now:Instant):UpdateUiState =
    state.copy(state="ready",message="Installation delayed by takeover playback",permissionRequired=false,installReady=true,maintenanceAt=now.toString())


internal enum class ScheduledInstallGate { Proceed, Cancelled }

/**
 * Only the server's explicit cancelled-or-complete answer stops a scheduled install.
 * An unreachable server must not block a maintenance-window install on an offline Player.
 */
internal suspend fun gateScheduledInstall(report:suspend()->Unit):ScheduledInstallGate =
    try{report();ScheduledInstallGate.Proceed}
    catch(error:CancellationException){throw error}
    catch(error:Exception){
        if(error is ApiException&&error.status==409&&error.code=="update_deployment_cancelled")ScheduledInstallGate.Cancelled else ScheduledInstallGate.Proceed
    }

internal fun stagedArtifactName(releaseId:String,artifactId:String):String {
    val release = releaseId.replace(Regex("[^A-Za-z0-9._-]"), "_")
    val artifact = artifactId.ifBlank { "artifact" }.replace(Regex("[^A-Za-z0-9._-]"), "_")
    return "$release-$artifact.apk"
}

/** Select only the server-requested artifact; directory order and mtime are irrelevant. */
internal fun selectExactStagedArtifact(directory:File,releaseId:String,artifactId:String):File? =
    File(directory,stagedArtifactName(releaseId,artifactId)).takeIf { it.isFile }
