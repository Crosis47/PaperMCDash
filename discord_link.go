package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"strings"
	"time"
)

type discordIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type discordChallenge struct {
	digest    [32]byte
	expires   time.Time
	candidate discordIdentity
}

type linkState struct {
	Linked    *discordIdentity `json:"linked,omitempty"`
	Candidate *discordIdentity `json:"candidate,omitempty"`
	Code      string           `json:"code,omitempty"`
	Expires   time.Time        `json:"expires,omitempty,omitzero"`
	Access    string           `json:"access,omitempty"`
}

func (g *discordGateway) recipientKey(user string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(g.app.notifications.scope+":"+g.guild+":"+user)))
}

func (g *discordGateway) identityAAD(owner, recipient string) []byte {
	return []byte("discord-link:" + g.app.notifications.scope + ":" + g.guild + ":" + owner + ":" + recipient)
}

func (g *discordGateway) linkedIdentity(ctx context.Context, owner string) (*discordIdentity, error) {
	n := g.app.notifications
	var key string
	var encrypted []byte
	err := n.store.db.QueryRowContext(ctx, "SELECT recipient,identity FROM discord_links WHERE scope=? AND guild=? AND owner=?", n.scope, g.guild, owner).Scan(&key, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	aead, err := n.store.protector(ctx, false)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, encrypted, g.identityAAD(owner, key))
	if err != nil {
		return nil, err
	}
	var who discordIdentity
	if err = json.Unmarshal(plain, &who); err != nil {
		return nil, err
	}
	return &who, nil
}

func (g *discordGateway) linkedOwner(ctx context.Context, user string) string {
	n := g.app.notifications
	var owner string
	if !validDiscordID(user) || n.store.db.QueryRowContext(ctx, "SELECT owner FROM discord_links WHERE scope=? AND guild=? AND recipient=?", n.scope, g.guild, g.recipientKey(user)).Scan(&owner) != nil {
		return ""
	}
	who, err := g.linkedIdentity(ctx, owner)
	if err != nil || who == nil || who.ID != user {
		return ""
	}
	return owner
}

// Bindings carry no cached privileges. OIDC access requires a current session.
func (g *discordGateway) linkAccess(ctx context.Context, user string) (bool, bool) {
	return g.ownerAccess(g.linkedOwner(ctx, user), user)
}

func (g *discordGateway) ownerAccess(owner, user string) (bool, bool) {
	n := g.app.notifications
	ok, canAdmin := g.idAccess(user)
	if !ok || owner == "" {
		return false, false
	}
	if n.auth == nil {
		return n.basic && owner == "admin", canAdmin && n.basic && owner == "admin"
	}
	n.auth.mu.Lock()
	defer n.auth.mu.Unlock()
	var role oidcRole
	for _, s := range n.auth.sessions {
		if time.Since(s.renewedAt) >= sessionCookieLifetime || fmt.Sprintf("%x", sha256.Sum256([]byte(s.subject))) != owner {
			continue
		}
		if s.role == oidcViewer {
			return true, false
		}
		role = s.role
	}
	return role == oidcAdmin, role == oidcAdmin && canAdmin
}

func (g *discordGateway) claimCode(ctx context.Context, user, name, code string) botReply {
	g.linkMu.Lock()
	defer g.linkMu.Unlock()
	g.expireChallenges()
	sum := sha256.Sum256([]byte(strings.TrimSpace(code)))
	for owner, c := range g.challenges {
		if c.candidate.ID != "" || c.digest != sum {
			continue
		}
		var exists bool
		n := g.app.notifications
		if err := n.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM discord_links WHERE scope=? AND guild=? AND recipient=?)", n.scope, g.guild, g.recipientKey(user)).Scan(&exists); err != nil || exists {
			return note("This Discord account cannot be linked. Check your existing link in Notifications.")
		}
		c.candidate = discordIdentity{ID: user, Name: name}
		c.digest = [32]byte{}
		g.challenges[owner] = c
		g.app.live.publish("link:" + owner)
		return note("Return to Notifications and confirm your Discord username and ID before the code expires. No access has been granted yet.")
	}
	return note("This code is invalid, expired or already used. Generate a new code in Notifications.")
}

func (g *discordGateway) expireChallenges() {
	now := time.Now()
	maps.DeleteFunc(g.challenges, func(_ string, c discordChallenge) bool { return !now.Before(c.expires) })
}

func (g *discordGateway) saveLink(ctx context.Context, owner string, who discordIdentity) error {
	n := g.app.notifications
	n.store.mu.Lock()
	defer n.store.mu.Unlock()
	aead, err := n.store.protector(ctx, true)
	if err != nil {
		return err
	}
	key := g.recipientKey(who.ID)
	data, err := json.Marshal(who)
	if err != nil {
		return err
	}
	encrypted := aead.Seal(nil, nil, data, g.identityAAD(owner, key))
	_, err = n.store.db.ExecContext(ctx, "INSERT INTO discord_links(scope,guild,owner,recipient,identity) VALUES(?,?,?,?,?)", n.scope, g.guild, owner, key, encrypted)
	return err
}

func (g *discordGateway) unlink(ctx context.Context, owner, user string) error {
	n := g.app.notifications
	n.store.mu.Lock()
	defer n.store.mu.Unlock()
	tx, err := n.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM discord_links WHERE scope=? AND guild=? AND owner=? AND recipient=?", n.scope, g.guild, owner, g.recipientKey(user)); err != nil {
		return err
	}
	for _, table := range []string{"notification_queue", "notification_settings"} {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE scope=? AND owner=? AND channel='discord_dm'", n.scope, owner); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM discord_preferences WHERE scope=? AND recipient=?", n.scope, fmt.Sprintf("%x", sha256.Sum256([]byte(n.scope+user)))); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	g.mu.Lock()
	maps.DeleteFunc(g.pending, func(_ string, c discordConfirmation) bool { return c.user == user })
	g.mu.Unlock()
	return nil
}

func (g *discordGateway) handleLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	n := g.app.notifications
	owner, admin := n.identity(r)
	if owner == "" {
		writeError(w, 403, "Sign in to link Discord.")
		return
	}
	ctx := r.Context()
	var input struct {
		Action string `json:"action"`
		ID     string `json:"id"`
	}
	if r.Method == "POST" {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if media != "application/json" || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Action == "" {
			writeError(w, 400, "Invalid link request.")
			return
		}
	}
	g.linkMu.Lock()
	defer g.linkMu.Unlock()
	g.expireChallenges()
	who, err := g.linkedIdentity(ctx, owner)
	if err != nil {
		writeError(w, 500, "Discord link unavailable. Check the dashboard encryption key.")
		return
	}
	state := linkState{Linked: who}
	c := g.challenges[owner]
	switch input.Action {
	case "":
	case "start":
		if who != nil {
			writeError(w, 409, "Unlink your existing account first.")
			return
		}
		if g.challenges == nil {
			g.challenges = make(map[string]discordChallenge)
		}
		state.Code = rand.Text()
		c = discordChallenge{digest: sha256.Sum256([]byte(state.Code)), expires: time.Now().Add(5 * time.Minute)}
		g.challenges[owner] = c
	case "cancel":
		delete(g.challenges, owner)
		c = discordChallenge{}
	case "confirm":
		if who != nil || !validDiscordID(input.ID) || c.candidate.ID != input.ID {
			writeError(w, 409, "This request expired or changed. Check your link again.")
			return
		}
		config, _, err := n.load(ctx, owner, "discord_dm")
		if err != nil {
			writeError(w, 500, "Could not verify your saved DM destination.")
			return
		}
		if config.To != "" && config.To != input.ID {
			writeError(w, 409, "Your saved DM recipient is different. Remove that destination before confirming.")
			return
		}
		if err = g.saveLink(ctx, owner, c.candidate); err != nil {
			writeError(w, 409, "Could not save the link. Make sure this Discord account is not already linked.")
			return
		}
		delete(g.challenges, owner)
		state.Linked = &c.candidate
	case "unlink":
		if who == nil || who.ID != input.ID {
			writeError(w, 409, "Your linked account changed. Reload Notifications.")
			return
		}
		if err = g.unlink(ctx, owner, input.ID); err != nil {
			writeError(w, 500, "Could not unlink Discord.")
			return
		}
		state.Linked = nil
	default:
		writeError(w, 400, "Unknown Discord link action.")
		return
	}
	if input.Action != "" {
		g.app.live.publish("link:" + owner)
	}
	if state.Linked != nil {
		allowed, canAdmin := g.idAccess(state.Linked.ID)
		state.Access = "Viewer"
		if !allowed {
			state.Access = "Restricted"
		} else if admin && canAdmin {
			state.Access = "Administrator"
		}
	} else if !c.expires.IsZero() {
		state.Expires = c.expires
		if c.candidate.ID != "" {
			state.Candidate = &c.candidate
		}
	}
	writeJSON(w, 200, state)
}
