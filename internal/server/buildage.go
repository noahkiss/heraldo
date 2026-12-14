package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/noahkiss/heraldo/internal/settings"
	"github.com/noahkiss/heraldo/internal/store"
)

// BuildAgeEvery is how often the server checks the age of every device's
// build.
const BuildAgeEvery = time.Hour

// buildAgePrefix starts a build-age incident's key: build-age:<device id>.
const buildAgePrefix = "build-age:"

// buildAgePlatform is the only platform the check covers, as the app
// reports it in platform.
const buildAgePlatform = "iOS"

// testFlightLife is how long a TestFlight build lasts after upload.
const testFlightLife = 90 * 24 * time.Hour

// RunBuildAge judges every device's build age now and each interval until
// ctx ends. Only a primary runs it.
func (srv *Server) RunBuildAge(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		srv.s.tickBuildAge(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *server) tickBuildAge(ctx context.Context) {
	// Retired devices too: one that APNs retired resolves its incident.
	ds, err := s.Store.Devices(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			s.Logger.Error("build age: devices", "err", err)
		}
		return
	}
	for _, d := range ds {
		if ctx.Err() != nil {
			return
		}
		s.judgeBuildAge(ctx, d.ID)
	}
}

// judgeBuildAge opens or resolves the device's build-age incident to match
// its state: open while the device is an active iOS device and its build is
// older than devices.build_age_days, resolved otherwise. Only iOS counts:
// a TestFlight build expires, a Developer ID Mac build does not. 0 days turns the check off and
// resolves every open one. A standby raises nothing: the primary owns the
// incident. It loads the device under the lock, so a tick never judges a
// build that a registration has just replaced.
func (s *server) judgeBuildAge(ctx context.Context, id string) {
	if s.Standby {
		return
	}
	s.bmu.Lock()
	defer s.bmu.Unlock()
	d, err := s.Store.GetDevice(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.Logger.Error("build age: device", "device", id, "err", err)
		}
		return
	}
	key := buildAgePrefix + d.ID
	state, err := s.Store.IncidentState(ctx, key)
	if err != nil {
		s.Logger.Error("build age: incident", "device", d.ID, "err", err)
		return
	}
	open := state == "open" || state == "acked"
	days := settings.From[int](s.Settings, "devices.build_age_days")
	now := s.Now()
	ios := d.Platform == buildAgePlatform
	old := days > 0 && ios && d.Active() && !d.BuildDate.IsZero() &&
		now.Sub(d.BuildDate) > time.Duration(days)*24*time.Hour
	name := d.Name
	if name == "" {
		name = d.ID
	}
	own := map[string]any{"device": d.ID}
	if !d.BuildDate.IsZero() {
		own["build_date"] = d.BuildDate.UTC().Format(time.RFC3339)
	}
	f := map[string]any{
		"source": permissionSource, "kind": "incident", "key": key,
		"details": map[string]any{"heraldo": own},
	}
	switch {
	case old && !open:
		age := int(now.Sub(d.BuildDate) / (24 * time.Hour))
		f["action"], f["level"] = "open", "active"
		f["title"] = fmt.Sprintf("%s: app build is %d days old", name, age)
		f["summary"] = cut(fmt.Sprintf("A TestFlight build expires 90 days after upload, around %s. Install a newer build on %s.",
			d.BuildDate.Add(testFlightLife).UTC().Format("2006-01-02"), name), 178)
	case !old && open:
		f["action"], f["level"] = "resolve", "passive"
		switch {
		case !d.Active():
			f["title"] = fmt.Sprintf("%s: device removed", name)
		case !ios || d.BuildDate.IsZero() || days == 0:
			f["title"] = fmt.Sprintf("%s: build age not checked", name)
		default:
			f["title"] = fmt.Sprintf("%s: newer app build installed", name)
		}
	default:
		return
	}
	in, err := s.Validator.Fields(f)
	if err != nil {
		s.Logger.Error("build age: event", "device", d.ID, "err", err)
		return
	}
	_, _, _ = s.ingest(ctx, in, false)
}
