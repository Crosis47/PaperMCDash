package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
	dg "github.com/bwmarrin/discordgo"
)

type botPresence struct {
	status, activity string
	kind             dg.ActivityType
}

func (p botPresence) payload() dg.UpdateStatusData {
	data := dg.UpdateStatusData{Status: p.status}
	if p.activity != "" {
		data.Activities = []*dg.Activity{{Name: p.activity, Type: p.kind}}
	}
	return data
}

type presenceRotation struct {
	health   notificationHealth
	lastLive time.Time
	next     time.Time
	phase    int
	previous botPresence
}

func (p *presenceRotation) observe(now time.Time, r healthReport, bridge string, crashed bool, pending func() int) botPresence {
	offline := botPresence{status: "invisible"}
	idle := func(text string) botPresence { return botPresence{"idle", text, dg.ActivityTypeWatching} }
	switch bridge {
	case "stopped":
		p.health = notificationHealth{}
		p.lastLive = time.Time{}
		return offline
	case "starting":
		return idle("Paper starting")
	case "stopping":
		return idle("Paper stopping")
	}
	if crashed {
		return offline
	}
	if !r.Live || len(r.Samples) == 0 {
		p.health = notificationHealth{}
		if bridge == "running" || !p.lastLive.IsZero() && now.Sub(p.lastLive) < 30*time.Second {
			return idle("Waiting for Paper telemetry")
		}
		return offline
	}
	p.lastLive = now
	// Use the same three-check incidents and recovery windows as dashboard alerts.
	p.health.observe(r, func(string, string) {})
	sample := r.Samples[len(r.Samples)-1]
	if r.Pending && sample.Online == 0 {
		return idle("Paper restarting when empty")
	}
	status := "online"
	if p.health.tps.bad >= incidentChecks || p.health.mspt.bad >= incidentChecks {
		status = "dnd"
	}
	if p.previous.status == status && now.Before(p.next) {
		return p.previous
	}
	if p.previous.status != status {
		p.phase = 0
		if status == "dnd" {
			p.phase = 1
		}
	}
	p.next = now.Add(30 * time.Second)
	phase := p.phase
	p.phase = (phase + 1) % 3
	switch phase {
	case 1:
		return botPresence{status, fmt.Sprintf("%.2f TPS • %.2f MSPT", sample.TPS, sample.MSPT), dg.ActivityTypeWatching}
	case 2:
		if count := pending(); count >= 0 {
			suffix := "s"
			if count == 1 {
				suffix = ""
			}
			return botPresence{status, fmt.Sprintf("%d pending update%s", count, suffix), dg.ActivityTypeWatching}
		}
	}
	return botPresence{status, fmt.Sprintf("Minecraft • %d/%d players", sample.Online, r.Capacity), dg.ActivityTypeGame}
}

// Presence belongs to the Gateway connection, independent of slash command
// registration and the optional status channel. Reapply it on every reconnect.
func (g *discordGateway) presenceLoop(ctx context.Context, s *dg.Session) {
	var rotation presenceRotation
	console := g.app.console
	count := func() int {
		updates, err := g.currentUpdates(ctx)
		if err != nil {
			return -1
		}
		return len(updates)
	}
	for ctx.Err() == nil {
		var bridge string
		if console.terminalSocket != "" {
			bridge = console.discordBridge(ctx, control.Request{Action: "status"}, 3*time.Second).State
		}
		r, _ := console.currentHealth()
		next := rotation.observe(time.Now(), r, bridge, g.crashed.Load(), count)
		if next != rotation.previous && ctx.Err() == nil {
			if err := s.UpdateStatusComplex(next.payload()); err == nil {
				rotation.previous = next
			} else {
				log.Print("Discord presence update failed. Retrying.")
			}
		}
		// Leave at least five seconds between writes even when a bridge call stalls.
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
