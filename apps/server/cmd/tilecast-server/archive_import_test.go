package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tilecast/tilecast/apps/server/internal/backup"
)

func stagedArchiveBytes(t *testing.T, content string) []byte {
	t.Helper()
	// Schema 1 has exactly these four tables. Build the same gzip-wrapped
	// PostgreSQL COPY members as the real backup writer, not a one-table
	// tar fragment that could never describe a restorable installation.
	if strings.ContainsAny(content, "\\\t\r\n") {
		t.Fatal("invalid synthetic COPY field")
	}
	manifest := backup.Manifest{FormatVersion: backup.FormatVersion, SchemaVersion: 1,
		InstallationID: "7d1f0c2e-3a4b-4c5d-8e6f-112233445566"}
	type entry struct {
		name string
		data []byte
	}
	var entries []entry
	for _, table := range []string{"audit_logs", "organization_settings", "sessions", "users"} {
		path := "db/" + table + ".copy.gz"
		var data bytes.Buffer
		compressed := gzip.NewWriter(&data)
		var rows int64
		if table == "users" {
			// Disabled synthetic user; the contents distinguish two valid archives.
			values := []string{"ff371726-0098-4965-a40d-f442a63f90a7", content, "sample", "disabled", "viewer", "f", "2026-01-01 00:00:00+00", `\N`}
			if _, err := compressed.Write([]byte(strings.Join(values, "\t") + "\n")); err != nil {
				t.Fatal(err)
			}
			rows = 1
		}
		if err := compressed.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data.Bytes())
		manifest.Database.Tables = append(manifest.Database.Tables, backup.TableDump{Name: table, Rows: rows, ArchivePath: path})
		manifest.Files = append(manifest.Files, backup.ManifestFile{Path: path, SizeBytes: int64(data.Len()), SHA256: hex.EncodeToString(sum[:])})
		entries = append(entries, entry{path, data.Bytes()})
	}
	for _, name := range backup.RequiredComponents {
		component := backup.ManifestComponent{Name: name}
		if name == backup.ComponentDatabase {
			component.FileCount = len(manifest.Files)
			for _, f := range manifest.Files {
				component.TotalBytes += f.SizeBytes
			}
		}
		manifest.Components = append(manifest.Components, component)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries = append(entries, entry{backup.ManifestPath, encoded})
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, entry := range entries {
		if err := writer.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o640, Size: int64(len(entry.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestPublishStagedImportNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "tmp", "import-7d1f0c2e-3a4b-4c5d-8e6f-112233445566.partial")
	destination := filepath.Join(root, "tilecast-backup-20261130T120000Z.tar")
	if err := os.Mkdir(filepath.Dir(stage), 0o750); err != nil {
		t.Fatal(err)
	}
	if !validStagedImport(root, stage, destination) {
		t.Fatal("valid staged path refused")
	}
	for _, invalid := range []string{destination, filepath.Join(root, "tmp", "other.partial"), filepath.Join(root, "elsewhere", filepath.Base(stage))} {
		if validStagedImport(root, invalid, destination) {
			t.Fatalf("invalid stage accepted: %s", invalid)
		}
	}
	writeStage := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(stage, data, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	checkFile := func(path string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s was changed: %v", path, err)
		}
	}
	checkStageRemoved := func() {
		t.Helper()
		if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stage still exists: %v", err)
		}
	}
	ctx := context.Background()
	original := stagedArchiveBytes(t, "original contents")
	writeStage(original)
	if _, err := publishStagedImport(ctx, nil, stage, destination, backup.Limits{}); err != nil {
		t.Fatal(err)
	}
	checkFile(destination, original)
	checkStageRemoved()

	sidecar := destination + ".meta.json"
	metadata := []byte("original metadata")
	if err := os.WriteFile(sidecar, metadata, 0o640); err != nil {
		t.Fatal(err)
	}
	writeStage([]byte("truncated archive"))
	if _, err := publishStagedImport(ctx, nil, stage, destination, backup.Limits{}); err == nil {
		t.Fatal("invalid archive accepted")
	}
	checkFile(destination, original)
	checkFile(sidecar, metadata)
	checkStageRemoved()

	// A retry after an import stopped between publication and
	// registration completes with the same bytes.
	writeStage(original)
	if _, err := publishStagedImport(ctx, nil, stage, destination, backup.Limits{}); err != nil {
		t.Fatalf("retry of an interrupted import: %v", err)
	}
	checkFile(destination, original)
	checkFile(sidecar, metadata)
	checkStageRemoved()

	writeStage(stagedArchiveBytes(t, "different valid contents"))
	if _, err := publishStagedImport(ctx, nil, stage, destination, backup.Limits{}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate import: %v", err)
	}
	checkFile(destination, original)
	checkFile(sidecar, metadata)
	checkStageRemoved()
}

func TestSameRegularFileRefusesLinksAndDifferences(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	reference := write("reference", "archive bytes")
	if same, err := sameRegularFile(write("same", "archive bytes"), reference); err != nil || !same {
		t.Fatalf("identical file = %v, %v", same, err)
	}
	for _, other := range []string{write("longer", "archive bytes!"), write("changed", "archive bytez")} {
		if same, _ := sameRegularFile(other, reference); same {
			t.Fatalf("%s matched", other)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(reference, link); err != nil {
		t.Fatal(err)
	}
	if same, _ := sameRegularFile(link, reference); same {
		t.Fatal("a symbolic link matched")
	}
}
