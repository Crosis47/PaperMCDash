package control

import "testing"

func TestFloodgateCommands(t *testing.T) {
	const uuid = "00000000-0000-0000-0009-01abcdef1234"
	for req, want := range map[Request]string{
		{Action: "fwhitelist-add", Reason: "Example Player#1234"}: `fwhitelist add "Example Player#1234"`,
		{Action: "fwhitelist-remove", Reason: ".Éxample Player"}:  `fwhitelist remove ".Éxample Player"`,
		{Action: "fwhitelist-remove", Reason: uuid}:               "fwhitelist remove " + uuid,
		{Action: "fwhitelist-add", Reason: "Steve"}:               "fwhitelist add Steve",
	} {
		if req.Validate() != nil || req.RestartCommand() != want {
			t.Fatal(req)
		}
	}
	for _, name := range []string{"", " ", "@a", "Bob\nstop", "Bob\rstop", "Bob;stop", `Bob" stop`, "Bob#123456", "Bob\u2028stop", "/op Bob"} {
		if (Request{Action: "fwhitelist-add", Reason: name}).Validate() == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestRestrictedCommands(t *testing.T) {
	for _, req := range []Request{{Action: "kick", Reason: "@a"}, {Action: "whitelist", Reason: "Bob\nstop"}, {Action: "broadcast", Reason: "message\rstop"}, {Action: "broadcast", Reason: "@e"}, {Action: "profile-long", Interval: "99"}} {
		if req.Validate() == nil {
			t.Fatal(req)
		}
	}
	for req, want := range map[Request]string{
		{Action: "kick", Reason: ".Player"}:           "minecraft:kick .Player",
		{Action: "whitelist", Reason: "Steve"}:        "minecraft:whitelist add Steve",
		{Action: "broadcast", Reason: "Welcome home"}: "minecraft:say Welcome home",
		{Action: "profile-long"}:                      "papermcdash:dashprofile 30",
		{Action: "cancel-uar"}:                        "uar stop",
	} {
		if req.Validate() != nil || req.RestartCommand() != want {
			t.Fatal(req)
		}
	}
}

func TestRestartCommand(t *testing.T) {
	for _, tc := range []struct{ interval, reason, want string }{
		{"60", "", "uar now 60"},
		{"02:30", " Plugin updates ", "uar now 02:30 Plugin updates"},
		{"0", "", ""}, {"-2", "", ""}, {"12:61", "", ""}, {"60 stop", "", ""},
		{"60", "updates\nstop", ""}, {"60", "updates\x1b[D", ""},
	} {
		req := Request{Action: "restart", Interval: tc.interval, Reason: tc.reason}
		err := req.Validate()
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted invalid request %#v", req)
			}
		} else if err != nil || req.RestartCommand() != tc.want {
			t.Errorf("restart command %q, error %v, want %q", req.RestartCommand(), err, tc.want)
		}
	}
}

func TestRejectArbitraryActions(t *testing.T) {
	for _, req := range []Request{{Action: "status"}, {Action: "kill"}, {Action: "start", Reason: "extra"}, {Action: "stop", Interval: "10"}} {
		if req.Validate() == nil {
			t.Errorf("accepted %#v", req)
		}
	}
}

func TestCompanionCommands(t *testing.T) {
	for action, command := range map[string]string{
		"wait-empty":   "papermcdash:dashrestart wait",
		"cancel-empty": "papermcdash:dashrestart cancel",
	} {
		req := Request{Action: action}
		if req.Validate() != nil || req.RestartCommand() != command {
			t.Fatalf("unexpected command for %s", action)
		}
		req.Reason = "extra"
		if req.Validate() == nil {
			t.Fatalf("accepted arguments for %s", action)
		}
	}
}
