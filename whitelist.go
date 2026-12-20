package main

import (
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// Only login disconnects count. Do not trust chat, plugin chatter or whitelist commands.
var loginHeader = regexp.MustCompile(`^\[\d\d:\d\d:\d\d(?:[.,]\d+)?(?:\] \[(?:(?:Server thread|User Authenticator #\d+|Netty [^\]]+|Login Handler #\d+)/)?| )(?:INFO|WARN)\](?: \[minecraft/(?:ServerLoginPacketListenerImpl|ServerLoginNetHandler|MinecraftServer)\])?: (.*)$`)
var whitelistReason = regexp.MustCompile(`(?i)\b(?:not (?:on (?:the |this |our |server )*)?white[- ]?list(?:ed)?|not_whitelisted|white[- ]?list(?:ed)? (?:only|required))\b`)
var loginAddress = regexp.MustCompile(` (?:\([^\r\n()]*\)|\[/[^\]]+\])$`)
var profileName = regexp.MustCompile(`(?:^|[,\[]\s*)name=([^,\]]+)[,\]]`)
var loginName = regexp.MustCompile(`^[.!*+\x7e-]?[\p{L}\p{N}_][\p{L}\p{N}\p{M}_. -]{0,39}(?:#[0-9]{1,5})?$`)
var loginColors = regexp.MustCompile(`(?i)§[0-9a-fk-orx]|\x1b\[[0-9;]*m`)

func deniedPlayer(line string) string {
	if !strings.Contains(strings.ToLower(line), "list") {
		return ""
	}
	if strings.ContainsAny(line, "§\x1b") {
		line = loginColors.ReplaceAllString(line, "")
	}
	header := loginHeader.FindStringSubmatch(strings.TrimSpace(line))
	if header == nil {
		return ""
	}
	message := header[1]
	var identity, reason string
	if rest, ok := strings.CutPrefix(message, "Disconnecting "); ok {
		identity, reason, _ = strings.Cut(rest, ": ")
	} else {
		identity, reason, _ = strings.Cut(message, " lost connection: ")
	}
	if !whitelistReason.MatchString(reason) {
		return ""
	}
	identity = loginAddress.ReplaceAllString(identity, "")
	if strings.HasPrefix(identity, "com.mojang.authlib.GameProfile") || strings.HasPrefix(identity, "GameProfile[") {
		match := profileName.FindStringSubmatch(identity)
		if match == nil {
			return ""
		}
		identity = match[1]
	}
	if !loginName.MatchString(identity) || identity == "null" {
		return ""
	}
	if _, err := netip.ParseAddr(identity); err == nil {
		return ""
	}
	return identity
}

// Paper can log both "Disconnecting" and "lost connection" for one attempt.
// Limit repeated notices without dropping any lines from the log viewer.
func (m *crashMonitor) whitelistAlert(name string, now time.Time) {
	key := strings.ToLower(name)
	if m.denied == nil {
		m.denied = make(map[string]time.Time)
	}
	if now.Before(m.denied[key]) {
		return
	}
	if len(m.denied) >= 512 {
		for k, until := range m.denied {
			if !now.Before(until) {
				delete(m.denied, k)
			}
		}
		if len(m.denied) >= 512 {
			return
		}
	}
	m.denied[key] = now.Add(time.Minute)
	m.activity("whitelist", name+" · Join denied because this player is not whitelisted.")
}
