package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
)

var (
	botToken    = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,128}$`)
	chatID      = regexp.MustCompile(`^-?[1-9][0-9]{0,18}$`)
	topicName   = regexp.MustCompile(`^[A-Za-z0-9_-]{20,64}$`)
	phoneNumber = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
)

type smsGateway struct {
	endpoint, username, password string
	allowed                      map[string]bool
}

func smsFromEnv() *smsGateway {
	raw := strings.TrimSpace(os.Getenv("PPU_SMS_URL"))
	if raw == "" {
		return nil
	}
	g := &smsGateway{endpoint: raw, username: os.Getenv("PPU_SMS_USERNAME"), password: os.Getenv("PPU_SMS_PASSWORD"), allowed: map[string]bool{}}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || g.username == "" || strings.Contains(g.username, ":") || g.password == "" {
		log.Print("SMS disabled. Check the gateway URL and credentials.")
		return nil
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (ip.IsPrivate() || ip.IsLoopback())) {
		log.Print("SMS disabled. Use HTTPS or a private local IP for HTTP.")
		return nil
	}
	for _, number := range strings.Split(os.Getenv("PPU_SMS_RECIPIENTS"), ",") {
		number = strings.TrimSpace(number)
		if !phoneNumber.MatchString(number) {
			log.Print("SMS disabled. Set PPU_SMS_RECIPIENTS to approved international phone numbers.")
			return nil
		}
		g.allowed[number] = true
	}
	return g
}

// Only the administrator-configured SMS endpoint may use a local network.
func sendMobile(ctx context.Context, client *http.Client, c notificationConfig, body string) error {
	var endpoint string
	var payload any
	switch c.Channel {
	case "telegram":
		endpoint = "https://api.telegram.org/bot" + c.Secret + "/sendMessage"
		payload = map[string]any{"chat_id": c.To, "text": body, "link_preview_options": map[string]bool{"is_disabled": true}}
	case "ntfy":
		endpoint = "https://ntfy.sh/"
		payload = map[string]string{"topic": c.Secret, "message": body}
	case "sms":
		endpoint = c.Host
		// Keep each incident separate, and limit multipart SMS usage.
		text := []rune(strings.Join(strings.Fields(body), " "))
		if len(text) > 150 {
			text = append(text[:147], '.', '.', '.')
		}
		payload = map[string]any{"textMessage": map[string]string{"text": string(text)}, "phoneNumbers": []string{c.To}}
	default:
		return errors.New("unknown mobile destination")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if c.Channel == "sms" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	req.Header.Set("Content-Type", "application/json")
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return errors.New("could not contact notification service")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return errors.New("notification rejected")
	}
	return nil
}
