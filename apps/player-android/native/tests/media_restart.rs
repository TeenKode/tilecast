#![allow(clippy::unwrap_used)]

//! Filesystem-level removable-media acceptance. No JVM, display or live eject.
use std::io::Read;
use std::path::Path;
use std::sync::Arc;

use player_cas::{ContentStore, IngestMeta, LruByDomain, StorePolicy, UnixSecureOpener};
use player_state::repo::cas::{Domain, SourceKind};
use player_state::{OpenOptions, StateDb};
use player_types::Sha256Digest;
use tilecast_player_core::host::{StatvfsProbe, SystemClock};
use tilecast_player_core::paths::{CorePaths, core_paths_with_media};

async fn open(paths: &CorePaths) -> ContentStore {
    std::fs::create_dir_all(&paths.root).unwrap();
    let db = StateDb::open(paths.state_db.clone(), OpenOptions::default()).unwrap();
    ContentStore::open(
        paths.cas_dir.clone(),
        paths.partial_dir.clone(),
        db,
        Arc::new(SystemClock),
        Arc::new(StatvfsProbe),
        Arc::new(UnixSecureOpener),
        StorePolicy { limit_bytes: 4 * 1024 * 1024, reserved_free_bytes: 0 },
        Arc::new(LruByDomain),
    )
    .await
    .unwrap()
}

async fn read(store: &ContentStore, digest: &Sha256Digest) -> Option<Vec<u8>> {
    let (mut file, _) = store.open_verified(digest).await.unwrap()?;
    let mut bytes = Vec::new();
    file.read_to_end(&mut bytes).unwrap();
    Some(bytes)
}

async fn ingest(store: &ContentStore, source: &Path, bytes: &[u8]) -> Sha256Digest {
    std::fs::write(source, bytes).unwrap();
    let digest = Sha256Digest::of(bytes);
    let meta = IngestMeta { domain: Domain::Media, content_type: None, source: SourceKind::Local };
    store.import_file(source, digest, bytes.len() as u64, meta).await.unwrap();
    digest
}

#[tokio::test]
async fn offline_usb_reopen_absent_internal_fallback_and_remount_keep_verified_media_and_private_state() {
    let scratch = tempfile::tempdir().unwrap();
    let private = scratch.path().join("app-files");
    let usb = scratch.path().join("mounted-volume");
    let offline = scratch.path().join("unmounted-volume");
    let external = core_paths_with_media(&private, Some(&usb));
    let internal = core_paths_with_media(&private, None);
    assert_eq!(external.state_db, internal.state_db);
    assert_eq!(external.installed_config, internal.installed_config);

    let store = open(&external).await;
    let source = scratch.path().join("source");
    let usb_bytes = b"offline removable media fixture";
    let usb_digest = ingest(&store, &source, usb_bytes).await;
    std::fs::write(&external.installed_config, b"private config fixture").unwrap();
    drop(store);
    std::fs::remove_file(&source).unwrap();
    let reopen = open(&external).await;
    assert_eq!(read(&reopen, &usb_digest).await.as_deref(), Some(usb_bytes.as_slice()));
    drop(reopen);

    // Simulate only a volume missing at cold startup. Never unmount a live drive.
    std::fs::rename(&usb, &offline).unwrap();
    let fallback = open(&internal).await;
    assert_eq!(read(&fallback, &usb_digest).await, None);
    let local_bytes = b"media stored during fallback";
    let local_digest = ingest(&fallback, &source, local_bytes).await;
    assert_eq!(read(&fallback, &local_digest).await.as_deref(), Some(local_bytes.as_slice()));
    drop(fallback);
    std::fs::remove_file(&source).unwrap();
    std::fs::rename(&offline, &usb).unwrap();
    let returned = open(&external).await;
    assert_eq!(read(&returned, &usb_digest).await.as_deref(), Some(usb_bytes.as_slice()));
    assert_eq!(read(&returned, &local_digest).await, None);
    assert_eq!(std::fs::read(&external.installed_config).unwrap(), b"private config fixture");
    assert!(!usb.join("state.db").exists());
    assert!(!usb.join(external.installed_config.file_name().unwrap()).exists());
}
