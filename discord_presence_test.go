package main

import (
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

func TestPresenceRotation(t *testing.T) {
	var p presenceRotation
	now := time.Now()
	r := healthReport{Live: true, Capacity: 50, Samples: []healthPoint{{Online: 12, TPS: 20, MSPT: 14.2}}}
	var reads int
	counts := func() int { reads++; return 3 }
	for _, tc := range []struct {
		sec  int
		name string
		kind dg.ActivityType
	}{
		{0, "Minecraft • 12/50 players", dg.ActivityTypeGame},
		{25, "Minecraft • 12/50 players", dg.ActivityTypeGame},
		{30, "20.00 TPS • 14.20 MSPT", dg.ActivityTypeWatching},
		{60, "3 pending updates", dg.ActivityTypeWatching},
		{85, "3 pending updates", dg.ActivityTypeWatching},
		{90, "Minecraft • 10/50 players", dg.ActivityTypeGame},
	} {
		at := now.Add(time.Duration(tc.sec) * time.Second)
		r.Samples[0].Time = at.UnixMilli()
		got := p.observe(at, r, "running", false, counts)
		if got.status != "online" || got.activity != tc.name || got.kind != tc.kind {
			t.Errorf("%d: %+v", tc.sec, got)
		}
		p.previous = got
		r.Samples[0].Online = 10
	}
	if reads != 1 {
		t.Fatal("unexpected update lookups", reads)
	}
}

func TestPresenceLifecycle(t *testing.T) {
	var p presenceRotation
	now := time.Now()
	r := healthReport{Live: true, Capacity: 50, Samples: []healthPoint{{TPS: 20, Online: 1}}}
	check := func(want, bridge string, crash bool) {
		t.Helper()
		now = now.Add(5 * time.Second)
		r.Samples[0].Time = now.UnixMilli()
		got := p.observe(now, r, bridge, crash, func() int { return 0 })
		if got.status != want || want == "invisible" && len(got.payload().Activities) != 0 {
			t.Fatalf("want %s got %+v", want, got)
		}
		p.previous = got
	}
	check("idle", "starting", false)
	check("online", "running", false)
	for _, metric := range []string{"tps", "mspt"} {
		if metric == "tps" {
			r.Samples[0].TPS = 17
		} else {
			r.Samples[0].MSPT = 51
		}
		check("online", "", false)
		check("online", "", false)
		check("dnd", "", false)
		r.Samples[0].TPS = 20
		r.Samples[0].MSPT = 30
		check("dnd", "", false)
		check("dnd", "", false)
		check("online", "", false)
	}
	r.Pending = true
	check("online", "running", false)
	r.Samples[0].Online = 0
	check("idle", "running", false)
	r.Pending = false
	check("idle", "stopping", false)
	check("invisible", "stopped", false)
	check("invisible", "running", true)
	check("online", "running", false)
	r.Live = false
	check("idle", "unknown", false)
	now = now.Add(time.Minute)
	check("idle", "running", false)
	check("invisible", "", false)
	r.Live = true
	check("online", "", false)
}
