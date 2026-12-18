package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tilecast/tilecast/apps/server/internal/devices"
	"github.com/tilecast/tilecast/apps/server/internal/displaycontrol"
	"github.com/tilecast/tilecast/apps/server/internal/playlists"
	"github.com/tilecast/tilecast/apps/server/internal/scheduling"
)

func TestPlayerManifestConditionalRequestCannotKeepAnOldVersion(t *testing.T) {
	withActivityDatabase(t, func(env activityTestEnvironment) {
		env.server.playlists = playlists.NewService(env.pool, nil)
		if _, err := env.pool.Exec(context.Background(), `INSERT INTO screen_manifest_state(screen_id) VALUES($1) ON CONFLICT DO NOTHING`, env.screenID); err != nil {
			t.Fatal(err)
		}
		principal := devices.DevicePrincipal{CredentialID: env.credentialID, ScreenID: env.screenID, ScreenName: "Cafeteria TV", Enabled: true}
		request := func(etag string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/player/manifest", nil)
			if etag != "" {
				r.Header.Set("If-None-Match", etag)
			}
			r = r.WithContext(context.WithValue(r.Context(), deviceContextKey, principal))
			response := httptest.NewRecorder()
			env.server.playerManifest(response, r)
			return response
		}

		first := request("")
		if first.Code != http.StatusOK {
			t.Fatalf("first manifest status=%d body=%s", first.Code, first.Body.String())
		}
		etag := first.Header().Get("ETag")
		if etag == "" {
			t.Fatal("first manifest did not include an ETag")
		}
		if cached := request(etag); cached.Code != http.StatusNotModified {
			t.Fatalf("conditional manifest status=%d body=%s", cached.Code, cached.Body.String())
		}

		if _, err := env.pool.Exec(context.Background(), `UPDATE screen_manifest_state SET manifest_version=manifest_version+1,change_reason='nested dependency changed' WHERE screen_id=$1`, env.screenID); err != nil {
			t.Fatal(err)
		}
		fresh := request(etag)
		if fresh.Code != http.StatusOK {
			t.Fatalf("changed manifest status=%d body=%s", fresh.Code, fresh.Body.String())
		}
		if fresh.Header().Get("ETag") == etag {
			t.Fatal("changed manifest reused the old ETag")
		}
	})
}

func TestSchedulePrecisionHeaderSeparatesLegacyAndCapablePlayerCaches(t *testing.T) {
	withActivityDatabase(t, func(env activityTestEnvironment) {
		ctx := t.Context()
		// The fixture uses a display-action payload, which the real API correctly
		// restricts to the Linux Player. No physical Player or action is involved.
		if _, err := env.pool.Exec(ctx, `UPDATE screens SET platform='linux' WHERE id=$1`, env.screenID); err != nil {
			t.Fatal(err)
		}
		scheduler := scheduling.NewService(env.pool, nil, scheduling.Limits{MaxSchedules: 100, MaxTargetsPerSchedule: 100, MaxGroupsPerScreen: 10, PrefetchDays: 14})
		env.server.playlists = playlists.NewService(env.pool, nil)
		env.server.playlists.SetScheduling(scheduler)
		start, end := "09:00:10", "09:00:25"
		record, err := scheduler.Create(ctx, env.owner.User.ID, scheduling.Input{
			Name: "Synthetic display window", Type: scheduling.Weekly, Timezone: "Asia/Vladivostok", Enabled: true,
			DisplayAction: &displaycontrol.Action{Type: displaycontrol.CommandPowerOn}, DailyStart: &start, DailyEnd: &end,
			DaysOfWeek: []int{0, 1, 2, 3, 4, 5, 6}, Targets: []scheduling.Target{{Type: "screen", ID: env.screenID}},
		})
		if err != nil {
			t.Fatal(err)
		}
		const header = "X-Tilecast-Schedule-Precision"
		req := func(capability, etag string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/player/manifest", nil)
			principal := devices.DevicePrincipal{CredentialID: env.credentialID, ScreenID: env.screenID, ScreenName: "Synthetic", Enabled: true}
			r = r.WithContext(context.WithValue(r.Context(), deviceContextKey, principal))
			if capability != "" {
				r.Header.Set(header, capability)
			}
			if etag != "" {
				r.Header.Set("If-None-Match", etag)
			}
			out := httptest.NewRecorder()
			env.server.playerManifest(out, r)
			if !strings.Contains(strings.ToLower(strings.Join(out.Header().Values("Vary"), ",")), strings.ToLower(header)) {
				t.Fatalf("Vary=%v", out.Header().Values("Vary"))
			}
			return out
		}
		entry := func(r *httptest.ResponseRecorder) playlists.ManifestSchedule {
			if r.Code != http.StatusOK {
				t.Fatalf("HTTP=%d %s", r.Code, r.Body.String())
			}
			var envelope struct {
				Data playlists.Manifest `json:"data"`
			}
			if err := json.Unmarshal(r.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			for _, s := range envelope.Data.Schedules {
				if s.ID == record.ID {
					return s
				}
			}
			t.Fatalf("missing schedule %s", r.Body.String())
			return playlists.ManifestSchedule{}
		}
		precise := req("seconds", "")
		s := entry(precise)
		if s.Type != "weekly" || s.DailyStart == nil || *s.DailyStart != start || s.DailyEnd == nil || *s.DailyEnd != end {
			t.Fatalf("precise=%+v", s)
		}
		tag := precise.Header().Get("ETag")
		if tag == "" {
			t.Fatal("missing seconds ETag")
		}
		for _, value := range []string{"", "minutes", "unsupported"} {
			legacy := req(value, tag)
			one := entry(legacy)
			if one.Type != "one_time" || one.OneTimeStart == nil || one.OneTimeEnd == nil || one.OneTimeStart.Second() != 10 || one.OneTimeEnd.Second() != 25 || one.DailyStart != nil {
				t.Fatalf("legacy=%+v", one)
			}
			legacyTag := legacy.Header().Get("ETag")
			if legacyTag == "" || legacyTag == tag {
				t.Fatalf("ETags not separated: %q %q", legacyTag, tag)
			}
			if out := req(value, legacyTag); out.Code != http.StatusNotModified {
				t.Fatalf("matching legacy ETag=%d", out.Code)
			}
			if out := req("seconds", legacyTag); out.Code != http.StatusOK {
				t.Fatalf("legacy ETag on capable request=%d", out.Code)
			}
		}
		if out := req("seconds", tag); out.Code != http.StatusNotModified {
			t.Fatalf("matching precision ETag=%d", out.Code)
		}
	})
}
