package control

import "testing"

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
