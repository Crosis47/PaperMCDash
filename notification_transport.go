package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var discordHook = regexp.MustCompile("^https://(?:canary\\.|ptb\\.)?discord\\.com/api/(?:v[0-9]+/)?webhooks/[0-9]+/[A-Za-z0-9_-]+$")
var mailHost = regexp.MustCompile("^[a-zA-Z0-9-]+(?:\\.[a-zA-Z0-9-]+)+$")

func validDiscordID(id string) bool {
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil && len(id) >= 17 && id[0] != '0'
}

func (c notificationConfig) validate() error {
	switch c.Channel {
	case "telegram":
		if !botToken.MatchString(c.Secret) || !chatID.MatchString(c.To) {
			return errors.New("Enter a Telegram bot token and numeric chat ID.")
		}
	case "ntfy":
		if !topicName.MatchString(c.Secret) {
			return errors.New("Use a private, random topic name of 20–64 letters, numbers, underscores or hyphens.")
		}
	case "sms":
		if !phoneNumber.MatchString(c.To) {
			return errors.New("Enter an international phone number with a leading +.")
		}
	case "smtp":
		return validateAddress(c.To)
	case "discord_dm":
		if !validDiscordID(c.To) {
			return errors.New("Enter your numeric Discord user ID.")
		}
	case "discord":
		if !discordHook.MatchString(c.Webhook) || len(c.Webhook) > 512 {
			return errors.New("Enter a Discord webhook URL from discord.com.")
		}
	default:
		return errors.New("Invalid notification channel.")
	}
	return nil
}

func (c notificationConfig) validateSMTP() error {
	if !mailHost.MatchString(c.Host) || len(c.Host) > 253 || (c.Port != 465 && c.Port != 587 && c.Port != 2525 && c.Port != 25) {
		return errors.New("Enter a public SMTP hostname and port 465, 587, 2525 or 25.")
	}
	if ip, err := netip.ParseAddr(c.Host); err == nil && !publicAddress(ip) || strings.HasSuffix(strings.ToLower(c.Host), ".local") {
		return errors.New("Use a public SMTP server.")
	}
	if (c.Username == "") != (c.Password == "") || strings.ContainsAny(c.Username+c.Password, "\r\n\x00") {
		return errors.New("Provide both SMTP username and password, or leave both blank.")
	}
	return validateAddress(c.From)
}

func validateAddress(raw string) error {
	addr, err := mail.ParseAddress(raw)
	if err != nil || raw != addr.Address || strings.ContainsAny(raw, "\r\n<>") || len(raw) > 254 {
		return errors.New("Enter a single plain email address.")
	}
	return nil
}

func sendNotification(ctx context.Context, c notificationConfig, body string) error {
	if err := c.validate(); err != nil {
		return err
	}
	if c.Channel == "sms" {
		return sendMobile(ctx, &http.Client{}, c, body)
	}
	if c.Channel != "smtp" {
		client := newPublicSourceClient()
		defer client.CloseIdleConnections()
		if c.Channel == "discord_dm" {
			return sendDiscordCard(ctx, client, c.Password, c.To, body, c.card)
		}
		if c.Channel != "discord" {
			return sendMobile(ctx, client, c, body)
		}
		return sendDiscord(ctx, client, c.Webhook, body)
	}
	if err := c.validateSMTP(); err != nil {
		return err
	}
	dialer := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !publicAddress(ap.Addr()) {
			return errors.New("SMTP requires a public address")
		}
		return nil
	}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	return sendMail(conn, c, body, &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12})
}

func sendDiscord(ctx context.Context, client *http.Client, hook, body string) error {
	embeds, _ := note(body).render()
	return discordPost(ctx, client, hook+"?wait=true", "", map[string]any{"embeds": embeds, "allowed_mentions": map[string]any{"parse": []string{}}}, nil)
}

func discordMessage(body string) map[string]any {
	return map[string]any{"content": body, "allowed_mentions": map[string]any{"parse": []string{}}}
}

func sendDiscordDM(ctx context.Context, client *http.Client, token, recipient, body string) error {
	return sendDiscordCard(ctx, client, token, recipient, body, nil)
}

func sendDiscordCard(ctx context.Context, client *http.Client, token, recipient, body string, card *botReply) error {
	const api = "https://discord.com/api/v10"
	if prefix, raw, ok := strings.Cut(token, " "); ok && strings.EqualFold(prefix, "Bot") {
		token = strings.TrimSpace(raw)
	}
	if token == "" || !validDiscordID(recipient) {
		return errors.New("missing Discord bot token or invalid recipient")
	}
	var channel struct {
		ID string `json:"id"`
	}
	if err := discordPost(ctx, client, api+"/users/@me/channels", token, map[string]string{"recipient_id": recipient}, &channel); err != nil {
		return err
	}
	if !validDiscordID(channel.ID) {
		return discordFailure("Discord returned an invalid DM channel.")
	}
	payload := discordMessage(body)
	if card != nil {
		delete(payload, "content")
		payload["embeds"], payload["components"] = card.render()
	}
	return discordPost(ctx, client, api+"/channels/"+channel.ID+"/messages", token, payload, nil)
}

func discordPost(ctx context.Context, client *http.Client, endpoint, token string, data, result any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/Crosis47/PaperMCDash, 1.0)")
	step := "send message"
	if result != nil {
		step = "open DM"
	}
	if token != "" {
		req.Header.Set("Authorization", "Bot "+token)
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		var dns *net.DNSError
		var cert *tls.CertificateVerificationError
		var timeout net.Error
		reason := "Check outbound HTTPS access to discord.com."
		switch {
		case errors.As(err, &dns):
			reason = "The dashboard could not resolve discord.com. Check container DNS."
		case errors.As(err, &cert):
			reason = "TLS certificate verification failed for discord.com."
		case errors.As(err, &timeout) && timeout.Timeout():
			reason = "The request to discord.com timed out."
		}
		return discordFailure("Discord (" + step + ") failed. " + reason)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var response struct {
			Code int `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&response)
		return discordRejection(step, resp.StatusCode, response.Code)
	}
	if result != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(result); err != nil {
			return discordFailure("Discord returned an unreadable response while opening the DM.")
		}
	}
	return nil
}

func sendMail(conn net.Conn, c notificationConfig, body string, config *tls.Config) error {
	if c.Port == 465 {
		conn = tls.Client(conn, config)
	}
	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return err
	}
	defer client.Close()
	if c.Port != 465 {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server requires STARTTLS support")
		}
		if err = client.StartTLS(config); err != nil {
			return err
		}
	}
	if c.Username != "" {
		if err = client.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return err
		}
	}
	if err = client.Mail(c.From); err != nil {
		return err
	}
	if err = client.Rcpt(c.To); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	subject := []rune(strings.Join(strings.Fields(body), " "))
	if len(subject) > 90 {
		subject = append(subject[:89], '…')
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nDate: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", c.From, c.To, time.Now().Format(time.RFC1123Z), mime.QEncoding.Encode("UTF-8", string(subject)), body)
	if err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}
