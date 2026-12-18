package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMobileRequests(t *testing.T) {
	const token = "123456789:abcdefghijklmnopqrstuvwxyz012345"
	const topic = "random-topic-12345678901234567890"
	const number = "+12025550123"
	for _, tc := range []struct {
		config        notificationConfig
		url, contains string
	}{
		{notificationConfig{Channel: "telegram", Secret: token, To: "-1001234"}, "https://api.telegram.org/bot" + token + "/sendMessage", `"chat_id":"-1001234"`},
		{notificationConfig{Channel: "ntfy", Secret: topic}, "https://ntfy.sh/", `"topic":"` + topic + `"`},
		{notificationConfig{Channel: "sms", Host: "http://192.168.1.5:8080/message", Username: "gateway", Password: "secret", To: number}, "http://192.168.1.5:8080/message", `"phoneNumbers":["+12025550123"]`},
	} {
		t.Run(tc.config.Channel, func(t *testing.T) {
			if err := tc.config.validate(); err != nil {
				t.Fatal(err)
			}
			status := 202
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.URL.String() != tc.url || r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("wrong endpoint")
				}
				var payload json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !strings.Contains(string(payload), tc.contains) || !strings.Contains(string(payload), "Alert") {
					t.Fatalf("payload %s", payload)
				}
				user, pw, auth := r.BasicAuth()
				if tc.config.Channel == "sms" {
					if !auth || user != "gateway" || pw != "secret" || !strings.Contains(string(payload), `"textMessage":{"text":"Alert`) || !strings.Contains(string(payload), "...") {
						t.Fatal("invalid gateway request")
					}
				} else if auth {
					t.Fatal("unexpected basic credentials")
				}
				return &http.Response{StatusCode: status, Body: http.NoBody, Header: http.Header{"Location": {"https://elsewhere.example"}}}, nil
			})}
			if err := sendMobile(t.Context(), client, tc.config, "Alert "+strings.Repeat("a", 200)); err != nil {
				t.Fatal(err)
			}
			status = 302
			if err := sendMobile(t.Context(), client, tc.config, "Alert "+strings.Repeat("a", 200)); err == nil {
				t.Fatal("accepted redirect")
			}
		})
	}
}

func TestMobileSubscriptions(t *testing.T) {
	t.Setenv("PPU_SMS_URL", "http://public.example.org/message")
	t.Setenv("PPU_SMS_USERNAME", "gateway")
	t.Setenv("PPU_SMS_PASSWORD", "gateway-secret")
	t.Setenv("PPU_SMS_RECIPIENTS", "+12025550123,+12025550124")
	if smsFromEnv() != nil {
		t.Fatal("public HTTP gateway accepted")
	}
	t.Setenv("PPU_SMS_URL", "http://192.168.1.5:8080/message")
	app := notificationDashboard(t)
	n := app.notifications
	if n.sms == nil {
		t.Fatal("missing gateway")
	}
	handler := app.routes("")
	call := func(owner, method, body string, want int) string {
		t.Helper()
		path := "/api/notifications"
		if method == "POST" {
			path += "/test"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "session", Value: owner})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d %s", method, w.Code, w.Body)
		}
		return w.Body.String()
	}
	const sms = `{"channel":"sms","to":"+12025550123","events":["tps"]}`
	call("a", "PUT", sms, 200)
	call("a", "POST", strings.Replace(sms, "0123", "0155", 1), 400)
	call("a", "PUT", `{"channel":"ntfy","secret":"short"}`, 400)
	call("a", "PUT", `{"channel":"telegram","secret":"bogus","to":"123"}`, 400)
	call("a", "PUT", `{"channel":"telegram","secret":"123456789:abcdefghijklmnopqrstuvwxyz012345","to":"-1001234","events":["tps"]}`, 200)
	call("a", "PUT", `{"channel":"ntfy","secret":"random-topic-12345678901234567890","events":["tps"]}`, 200)
	data := call("a", "GET", "", 200)
	if strings.Contains(data, "secret") || strings.Contains(data, "random-topic") || strings.Contains(data, "abcdef") || !strings.Contains(data, "-1001234") {
		t.Fatal("incorrect masking")
	}
	if strings.Contains(call("b", "GET", "", 200), "1001234") {
		t.Fatal("chat ID leaked")
	}
	calls := 0
	n.send = func(_ context.Context, c notificationConfig, _ string) error {
		calls++
		if c.Channel == "sms" && (c.Password != "gateway-secret" || c.To != "+12025550123") {
			t.Fatal("wrong gateway")
		}
		if c.Channel != "sms" && c.Secret == "" {
			t.Fatal("missing saved credential")
		}
		return nil
	}
	call("a", "POST", `{"channel":"telegram","to":"-1001234"}`, 200)
	call("a", "POST", `{"channel":"ntfy"}`, 200)
	n.emit(t.Context(), "tps", "id", "test")
	for range 3 {
		if err := n.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 5 {
		t.Fatalf("got %d deliveries", calls)
	}
	delete(n.sms.allowed, "+12025550123")
	call("a", "POST", sms, 400)
	n.sms = nil
	call("a", "PUT", sms, 400)
	if strings.Contains(call("a", "GET", "", 200), `"sms"`) {
		t.Fatal("disabled SMS visible")
	}
}
