-- The caller checks the synthetic Owner and v138 before it seeds the fixture.
-- Both the old and new catalogs can read these unchanged projection columns.
\if :seed_fixture
BEGIN;
INSERT INTO screens (id, organization_id, player_installation_id, name, platform,
    device_manufacturer, device_model, android_version, player_version, screen_width,
    screen_height, density, locale, timezone)
SELECT '16820000-0000-4000-8000-000000000001', id, 'compose-fixture-player',
    'Compose fixture screen', 'android', 'Fixture', 'Mock display',
    '12', '1.0.1-dev.33', 1920, 1080, 1, 'en', 'UTC'
FROM organization_settings WHERE organization_name = 'Fork Compose fixture';

INSERT INTO device_credentials (id, screen_id, public_id, secret_hash)
VALUES ('16820000-0000-4000-8000-000000000002', '16820000-0000-4000-8000-000000000001',
    'compose-fixture-device', decode(repeat('5f', 32), 'hex'));

INSERT INTO assets (id, organization_id, name, type, original_filename,
    detected_mime_type, sha256, original_size, width, height, processing_status)
SELECT '16820000-0000-4000-8000-000000000003', id, 'Compose fixture PNG', 'image',
    'original.png', 'image/png', decode(:'png_sha256', 'hex'), :'png_size'::bigint, 1, 1, 'ready'
FROM organization_settings WHERE organization_name = 'Fork Compose fixture';

INSERT INTO asset_variants (id, asset_id, kind, storage_provider, storage_key, mime_type,
    file_size, sha256, width, height, player_compatible)
VALUES ('16820000-0000-4000-8000-000000000004', '16820000-0000-4000-8000-000000000003',
    'original', 'local', 'originals/16820000-0000-4000-8000-000000000003/original.png',
    'image/png', :'png_size'::bigint, decode(:'png_sha256', 'hex'), 1, 1, true);

INSERT INTO playlists (id, organization_id, name)
SELECT '16820000-0000-4000-8000-000000000005', id, 'Compose fixture playlist'
FROM organization_settings WHERE organization_name = 'Fork Compose fixture';

INSERT INTO playlist_items (id, playlist_id, asset_id, position, duration_ms)
VALUES ('16820000-0000-4000-8000-000000000006', '16820000-0000-4000-8000-000000000005',
    '16820000-0000-4000-8000-000000000003', 0, 9000);

INSERT INTO screen_playlist_assignments (id, screen_id, playlist_id)
VALUES ('16820000-0000-4000-8000-000000000007', '16820000-0000-4000-8000-000000000001',
    '16820000-0000-4000-8000-000000000005');

INSERT INTO schedules (id, organization_id, name, playlist_id, type, timezone,
    daily_start, daily_end, days_of_week)
SELECT '16820000-0000-4000-8000-000000000008', id, 'Compose fixture weekly schedule',
    '16820000-0000-4000-8000-000000000005', 'weekly', 'UTC', '06:00:17', '06:05:43', ARRAY[1, 3, 5]::smallint[]
FROM organization_settings WHERE organization_name = 'Fork Compose fixture';

INSERT INTO schedule_targets (schedule_id, target_type, screen_id)
VALUES ('16820000-0000-4000-8000-000000000008', 'screen', '16820000-0000-4000-8000-000000000001');

INSERT INTO countdown_bar_instances (id, organization_id, name, message, schedule_type,
    target_time, days_of_week, timezone, lead_time_seconds, display_mode, height_px, target_scope, created_by)
SELECT '16820000-0000-4000-8000-000000000009', o.id, 'Compose fixture countdown',
    'Starts soon', 'weekly', '10:00:37', ARRAY[1, 3, 5]::smallint[], 'UTC', 180, 'overlay', 84, 'all', u.id
FROM organization_settings o CROSS JOIN users u
WHERE o.organization_name = 'Fork Compose fixture' AND u.username = 'compose-owner';

-- This row exercises preservation of historical TEST metadata only. It has no APK.
INSERT INTO player_releases (id, source, platform, player_family, channel, version_code,
    version_name, application_id, minimum_sdk, published_at, apk_name, apk_size,
    apk_sha256, signing_certificate_sha256, manifest, manifest_signature, verification_status)
VALUES ('16820000-0000-4000-8000-00000000000a', 'upload', 'android', 'android', 'beta',
    100100001, '1.1.0-dev.1', 'org.tilecast.player.test', 23, now(), 'tilecast-player.apk', 1,
    repeat('a', 64), repeat('b', 64), '{}', 'fixture-signature', 'verified_manifest');
COMMIT;
\endif

SELECT jsonb_build_object(
    'installation', o.installation_id, 'organization', o.id, 'owner', u.id,
    'screen', s.id, 'player_installation', s.player_installation_id, 'credential', d.id,
    'credential_intact', d.revoked_at IS NULL AND d.secret_hash = decode(repeat('5f', 32), 'hex'),
    'playlist', p.id, 'item', i.id, 'duration_ms', i.duration_ms, 'assignment', a.id,
    'schedule', sc.id, 'start', sc.daily_start::text, 'end', sc.daily_end::text,
    'days', sc.days_of_week, 'target', t.screen_id,
    'countdown', c.id, 'countdown_time', c.target_time::text,
    'asset', m.id, 'variant', v.id, 'storage_key', v.storage_key,
    'media_sha256', encode(m.sha256, 'hex'), 'variant_sha256', encode(v.sha256, 'hex'),
    'media_size', m.original_size, 'variant_size', v.file_size, 'media_status', m.processing_status,
    'release', r.id, 'application', r.application_id, 'channel', r.channel,
    'release_version', r.version_code, 'release_verification', r.verification_status,
    'release_cache', r.cache_status,
    'release_tuple_intact', r.apk_sha256 = repeat('a', 64)
        AND r.signing_certificate_sha256 = repeat('b', 64)
        AND r.manifest_signature = 'fixture-signature')
FROM organization_settings o
JOIN users u ON u.username = 'compose-owner'
JOIN screens s ON s.organization_id = o.id AND s.player_installation_id = 'compose-fixture-player'
JOIN device_credentials d ON d.screen_id = s.id AND d.public_id = 'compose-fixture-device'
JOIN screen_playlist_assignments a ON a.screen_id = s.id
JOIN playlists p ON p.id = a.playlist_id AND p.organization_id = o.id
JOIN playlist_items i ON i.playlist_id = p.id
JOIN assets m ON m.id = i.asset_id AND m.organization_id = o.id
JOIN asset_variants v ON v.asset_id = m.id AND v.kind = 'original'
JOIN schedules sc ON sc.playlist_id = p.id AND sc.organization_id = o.id
JOIN schedule_targets t ON t.schedule_id = sc.id AND t.target_type = 'screen' AND t.screen_id = s.id
JOIN countdown_bar_instances c ON c.organization_id = o.id AND c.name = 'Compose fixture countdown'
JOIN player_releases r ON r.id = '16820000-0000-4000-8000-00000000000a'
WHERE o.organization_name = 'Fork Compose fixture';
