package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tilecast/tilecast/apps/server/pluginharness"
	countdownbar "github.com/tilecast/tilecast/plugins/countdown-bar"
	"github.com/tilecast/tilecast/plugins/countdown-bar/server"
)

func TestHostedWeeklySecondsReachBothPlayerContracts(t *testing.T) {
	h := pluginharness.New(t, countdownbar.New())
	screen := h.Screen("School bell")
	h.Install()
	doc := func(value, extra string) string {
		return strings.Replace(body("School bell", "all", nil, extra), `"targetTime":"12:00"`, `"targetTime":"`+value+`"`, 1)
	}
	inserted := create(t, h, doc("10:00:37", ""))
	id := inserted["id"].(string)
	assertTime := func(want string) {
		t.Helper()
		out := h.Serve("viewer", http.MethodGet, base+"/"+id, "")
		if out.Status != http.StatusOK || out.Data()["targetTime"] != want {
			t.Fatalf("HTTP GET=%d wanted=%s: %s", out.Status, want, out.Body)
		}
		entries := h.Manifest(screen)
		states := h.PlayerState(screen)
		if len(entries) != 1 || len(states) != 1 {
			t.Fatalf("entries=%d states=%d", len(entries), len(states))
		}
		c := entries[0].Config.(server.ManifestConfig)
		if c.TargetTime == nil || *c.TargetTime != want {
			t.Fatalf("manifest time=%v wanted=%s", c.TargetTime, want)
		}
		var state struct {
			Target string `json:"targetTime"`
		}
		if e := json.Unmarshal(states[0].State, &state); e != nil || state.Target != want {
			t.Fatalf("player state time=%s wanted=%s error=%v", state.Target, want, e)
		}
	}
	assertTime("10:00:37")
	if out := h.Serve("owner", http.MethodPut, base+"/"+id, doc("10:00:60", `,"expectedRevision":1`)); out.Status < 400 || out.Status >= 500 {
		t.Fatalf("malformed seconds accepted or internal error %d: %s", out.Status, out.Body)
	}
	assertTime("10:00:37")
	if out := h.Serve("owner", http.MethodPut, base+"/"+id, doc("11:07", `,"expectedRevision":1`)); out.Status != http.StatusOK {
		t.Fatalf("minute compatibility=%d: %s", out.Status, out.Body)
	}
	assertTime("11:07")
	if out := h.Serve("owner", http.MethodPut, base+"/"+id, doc("11:07:01", `,"expectedRevision":2`)); out.Status != http.StatusOK {
		t.Fatalf("seconds update=%d: %s", out.Status, out.Body)
	}
	assertTime("11:07:01")
	if out := h.Serve("owner", http.MethodPut, base+"/"+id, doc("11:07:00", `,"expectedRevision":3`)); out.Status != http.StatusOK {
		t.Fatalf("explicit whole minute=%d: %s", out.Status, out.Body)
	}
	assertTime("11:07")
}

func TestHostedOneTimeSecondsReachBothPlayerContracts(t *testing.T) {
	h := pluginharness.New(t, countdownbar.New())
	screen := h.Screen("One-time bell")
	h.Install()
	raw := body("One-time bell", "all", nil, "")
	const instant = "2026-12-01T12:00:45Z"
	raw = strings.Replace(raw, `"scheduleType":"weekly","targetTime":"12:00","daysOfWeek":[5,1,3]`, `"scheduleType":"one_time","oneTimeAt":"`+instant+`"`, 1)
	id := create(t, h, raw)["id"].(string)
	got := h.Serve("viewer", http.MethodGet, base+"/"+id, "")
	if got.Status != http.StatusOK || got.Data()["oneTimeAt"] != instant {
		t.Fatalf("GET %d: %s", got.Status, got.Body)
	}
	entries, states := h.Manifest(screen), h.PlayerState(screen)
	if len(entries) != 1 || len(states) != 1 {
		t.Fatalf("entries=%d states=%d", len(entries), len(states))
	}
	cfg := entries[0].Config.(server.ManifestConfig)
	if cfg.OneTimeAt == nil || cfg.OneTimeAt.UTC().Format(time.RFC3339) != instant || cfg.TargetTime != nil {
		t.Fatalf("manifest: %+v", cfg)
	}
	var state struct {
		At     string  `json:"oneTimeAt"`
		Target *string `json:"targetTime"`
	}
	if err := json.Unmarshal(states[0].State, &state); err != nil || state.At != instant || state.Target != nil {
		t.Fatalf("state=%s err=%v", states[0].State, err)
	}
}
