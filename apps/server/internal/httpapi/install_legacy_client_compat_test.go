package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This transport is deliberately incapable of downloading a binary. It replays
// the real protected handlers' responses to a legitimate historical recovery
// client. No old server, service manager, package installer or device is used.
func TestSavedLegacyRecoveryStopsBeforeReplacingItsSyntheticPlayer(t *testing.T) {
	withActivityDatabase(t, func(env activityTestEnvironment) {
		root := t.TempDir()
		env.server.updates = newTestUpdateService(t, env, root)
		body := []byte("inert installed fixture, never executed")
		other := cacheLinuxRelease(t, env, root, []byte("distinct inert cached distribution, never delivered"))
		if other == fmt.Sprintf("%x", sha256.Sum256(body)) {
			t.Fatal("fixture identities must differ")
		}
		meta := httptest.NewRecorder()
		env.server.installableLinuxRelease(meta, httptest.NewRequest("GET", "/api/v1/install/linux", nil))
		refused := httptest.NewRecorder()
		env.server.installableLinuxArtifact(refused, httptest.NewRequest("GET", "/api/v1/install/linux/artifact", nil))
		if meta.Code != 200 || !strings.Contains(meta.Body.String(), other) || refused.Code != 400 || !strings.Contains(refused.Body.String(), "artifact_digest_required") {
			t.Fatalf("saved-client protocol: metadata=%d, raw GET=%d", meta.Code, refused.Code)
		}

		t.Run("pinned_archived_client", func(t *testing.T) {
			const oldBlob = "6c1933228a4f7cd320e2bd9c4c2d3651bb092a1f"
			const oldSourceSHA256 = "f771eae87aa33c7adbab5ce583f5ae5e44ee9c4cd9981f5ca4297132b4e2742e"
			// The always-on handler assertions above also run in shallow checkouts.
			// Replay the full immutable retired client when locally available, without a fetch.
			cmd := exec.Command("git", "cat-file", "blob", oldBlob)
			cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
			historical, err := cmd.Output()
			if err != nil {
				t.Skip("original pinned Git blob not present in the shallow checkout; mandatory handler transcript ran above")
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(historical)); got != oldSourceSHA256 {
				t.Fatalf("historical source digest: %s", got)
			}

			home := filepath.Join(root, "home")
			bin := filepath.Join(root, "commands")
			dir := filepath.Join(home, "tilecast")
			for _, d := range []string{dir, bin} {
				if err := os.MkdirAll(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
			installed := filepath.Join(dir, "tilecast-player.AppImage")
			write := func(p string, b []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(p, b, mode); err != nil {
					t.Fatal(err)
				}
			}
			write(installed, body, 0640)
			before, err := os.Stat(installed)
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(root, "archived-client.sh")
			write(script, []byte(strings.ReplaceAll(string(historical), "__TILECAST_SERVER_URL__", "https://local-fixture.invalid")), 0600)
			metadata := filepath.Join(root, "metadata.json")
			write(metadata, meta.Body.Bytes(), 0600)
			log := filepath.Join(root, "requests")
			blocked := filepath.Join(root, "disallowed-call")
			stubs := map[string]string{
				"id":      `if [ "$1" = "-u" ]; then printf '0\n'; fi`,
				"uname":   "echo x86_64",
				"getent":  `printf 'kiosk:x:1000:1000::%s:/bin/false\n' "$FIXTURE_HOME"`,
				"install": `for last do :; done; test "$1" = "-d" && test "$last" = "$FIXTURE_HOME/tilecast"`,
				"curl": `for last do :; done
printf '%s\n' "$last" >> "$FIXTURE_LOG"
case "$last" in
 https://local-fixture.invalid/api/v1/install/linux) cat "$FIXTURE_METADATA";;
 https://local-fixture.invalid/api/v1/install/linux/artifact) exit 22;; # curl --fail on the verified 400
 *) exit 91;;
esac`,
			}
			for _, name := range []string{"chown", "chmod", "mv", "loginctl", "runuser", "systemctl", "sudo", "useradd", "usermod"} {
				stubs[name] = `echo blocked >> "$FIXTURE_BLOCKED"; exit 70`
			}
			for name, source := range stubs {
				write(filepath.Join(bin, name), []byte("#!/bin/sh\n"+source+"\n"), 0700)
			}
			c := exec.CommandContext(context.Background(), "bash", script, "--user", "kiosk", "--without-airplay", "--without-presentation-network")
			c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home, "FIXTURE_HOME=" + home, "FIXTURE_LOG=" + log, "FIXTURE_BLOCKED=" + blocked, "FIXTURE_METADATA=" + metadata}
			output, err := c.CombinedOutput()
			failed, ok := err.(*exec.ExitError)
			if !ok || failed.ExitCode() != 22 {
				t.Fatalf("historical client did not stop at the refused GET: %v; %s", err, output)
			}
			requested, err := os.ReadFile(log)
			if err != nil || string(requested) != "https://local-fixture.invalid/api/v1/install/linux\nhttps://local-fixture.invalid/api/v1/install/linux/artifact\n" {
				t.Fatalf("unexpected historical requests %v: %s", err, requested)
			}
			after, err := os.Stat(installed)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("installed fixture metadata was changed")
			}
			result, err := os.ReadFile(installed)
			if err != nil || string(result) != string(body) {
				t.Fatal("installed fixture bytes changed")
			}
			if _, err = os.Stat(blocked); !os.IsNotExist(err) {
				t.Fatal("historical recovery reached an installation or service operation")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("temporary download was not cleaned up: %v", err)
			}
			t.Log("full historical source verified by SHA-256; sole different cached identity disclosed only as metadata, raw GET refused; installed inert bytes, mode, inode and mtime preserved")
		})
	})
}
