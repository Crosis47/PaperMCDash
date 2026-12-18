package main

import (
	"errors"
	"fmt"
)

// Only locally generated descriptions can reach the settings API and delivery
// history. Raw HTTP errors may contain credentials or private recipient data.
type discordFailure string

func (e discordFailure) Error() string { return string(e) }

func discordDeliveryMessage(err error) string {
	var failure discordFailure
	if errors.As(err, &failure) {
		return string(failure)
	}
	return "Discord DM failed. Check the dashboard bot configuration."
}

func discordRejection(step string, status, code int) error {
	detail := fmt.Sprintf("HTTP %d", status)
	if code > 0 {
		detail += fmt.Sprintf(", code %d", code)
	}
	var hint string
	switch {
	case status == 401 || code == 40001:
		hint = "Discord rejected the bot token. Check PPU_DISCORD_BOT_TOKEN and recreate the dashboard container."
	case status == 429 || code == 40003:
		hint = "Discord is rate limiting requests. Wait before retrying."
	case code == 10013 || code == 50033:
		hint = "Discord could not find that recipient. Use Copy User ID on your own Discord profile."
	case code == 50278:
		hint = "You and the bot have no server in common. Invite the bot to a server you belong to."
	case code == 50007:
		hint = "Discord blocked delivery to this user. Check the user ID, shared server, DM privacy settings and blocked users."
	case code == 50001:
		hint = "The bot lacks access to the destination."
	case status == 403 && code == 0:
		hint = "Access to Discord was denied without an API code. Check the dashboard container’s outbound network and proxy."
	case status >= 500:
		hint = "Discord is unavailable. Try again later."
	default:
		hint = "Discord rejected the request."
	}
	return discordFailure(fmt.Sprintf("Discord (%s) failed (%s). %s", step, detail, hint))
}
