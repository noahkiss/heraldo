package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/noahkiss/heraldo/api"
)

// The test clock is 2026-10-27 12:00 UTC.
func buildBody(date string) []byte { return platformBody("iOS", date) }

func platformBody(platform, date string) []byte {
	extra := `,"name":"Test phone","platform":"` + platform + `"`
	if date != "" {
		extra += `,"build_date":"` + date + `"`
	}
	return devBody(devToken, extra)
}

func TestBuildAge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// 80 days old: over the default 75.
	rec := e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("2026-08-08T12:00:00Z"))
	d := decode[api.Device](t, rec)
	if rec.Code != http.StatusCreated || d.BuildDate == nil || !d.BuildDate.Equal(time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	key := "build-age:" + d.Id
	row := incident(t, e, key)
	if row == nil || row["state"] != "open" {
		t.Fatalf("old build: %v", row)
	}
	ev, _ := e.st.Get(ctx, row["last_event"].(string))
	for _, want := range []string{`"source":"heraldo"`, `"title":"Test phone: app build is 80 days old"`,
		`"level":"active"`, `around 2026-11-06`} {
		if !strings.Contains(string(ev.Event), want) {
			t.Errorf("event lacks %s: %s", want, ev.Event)
		}
	}

	// The hourly tick raises nothing new while it stays open.
	n, _ := e.st.Count(ctx)
	e.h.(*Server).s.tickBuildAge(ctx)
	if m, _ := e.st.Count(ctx); m != n {
		t.Fatalf("%d events after a tick, want %d", m, n)
	}

	// A newer build resolves it.
	e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("2026-10-20T09:30:00Z"))
	if row := incident(t, e, key); row["state"] != "resolved" {
		t.Fatalf("after a newer build: %v", row)
	}

	// The tick opens it once the build ages past the threshold.
	e.clock.add(70 * 24 * time.Hour)
	e.h.(*Server).s.tickBuildAge(ctx)
	if row := incident(t, e, key); row["state"] != "open" {
		t.Fatalf("after the tick: %v", row)
	}

	// Removing the device resolves it.
	e.do(t, http.MethodDelete, "/v1/devices/"+d.Id, readTok, nil)
	if row := incident(t, e, key); row["state"] != "resolved" {
		t.Fatalf("after remove: %v", row)
	}
}

func TestBuildAgeNoDate(t *testing.T) {
	e := newEnv(t)
	d := decode[api.Device](t, e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("")))
	e.clock.add(365 * 24 * time.Hour)
	e.h.(*Server).s.tickBuildAge(context.Background())
	if d.BuildDate != nil || incident(t, e, "build-age:"+d.Id) != nil {
		t.Fatalf("a device without a build date raised %v", incident(t, e, "build-age:"+d.Id))
	}

	// A bad date is refused.
	if rec := e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("yesterday")); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad date: %d", rec.Code)
	}
}

func TestBuildAgeSetting(t *testing.T) {
	e := newEnv(t)
	set := func(v string) {
		t.Helper()
		if rec := e.do(t, http.MethodPut, "/v1/settings/devices.build_age_days", adminTok, []byte(`{"value":`+v+`}`)); rec.Code != http.StatusOK {
			t.Fatalf("set %s: %d %s", v, rec.Code, rec.Body)
		}
	}
	// 30 days old: under 75, over 20.
	d := decode[api.Device](t, e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("2026-09-27T12:00:00Z")))
	key := "build-age:" + d.Id
	if incident(t, e, key) != nil {
		t.Fatal("a 30-day build raised the incident at 75 days")
	}
	set("20")
	e.h.(*Server).s.tickBuildAge(context.Background())
	if row := incident(t, e, key); row == nil || row["state"] != "open" {
		t.Fatalf("at 20 days: %v", row)
	}
	// 0 turns the check off and resolves it.
	set("0")
	e.h.(*Server).s.tickBuildAge(context.Background())
	if row := incident(t, e, key); row["state"] != "resolved" {
		t.Fatalf("at 0: %v", row)
	}
}

func TestBuildAgeStandby(t *testing.T) {
	e := newEnvWith(t, func(o *Options) { o.Standby = true })
	d := decode[api.Device](t, e.do(t, http.MethodPost, "/v1/devices", readTok, buildBody("2026-01-01T00:00:00Z")))
	e.h.(*Server).s.tickBuildAge(context.Background())
	if row := incident(t, e, "build-age:"+d.Id); row != nil {
		t.Fatalf("a standby raised %v", row)
	}
}

func TestBuildAgeIOSOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := decode[api.Device](t, e.do(t, http.MethodPost, "/v1/devices", readTok, platformBody("macOS", "2026-01-01T00:00:00Z")))
	key := "build-age:" + d.Id
	e.h.(*Server).s.tickBuildAge(ctx)
	if row := incident(t, e, key); row != nil {
		t.Fatalf("a macOS device raised %v", row)
	}

	// An open incident on a device that no longer reports iOS resolves.
	e.do(t, http.MethodPost, "/v1/devices", readTok, platformBody("iOS", "2026-01-01T00:00:00Z"))
	if row := incident(t, e, key); row == nil || row["state"] != "open" {
		t.Fatalf("iOS: %v", row)
	}
	e.do(t, http.MethodPost, "/v1/devices", readTok, platformBody("macOS", "2026-01-01T00:00:00Z"))
	row := incident(t, e, key)
	if row["state"] != "resolved" {
		t.Fatalf("after macOS: %v", row)
	}
	ev, _ := e.st.Get(ctx, row["last_event"].(string))
	if !strings.Contains(string(ev.Event), `"title":"Test phone: build age not checked"`) {
		t.Fatalf("resolve: %s", ev.Event)
	}
}
