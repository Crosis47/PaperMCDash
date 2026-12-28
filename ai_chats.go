package main

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const chatLimit = 50
const chatSize = 1 << 20

// Keep this projection separate from provider requests, attachments and activity.
type chatTurn struct {
	Suggestion string `json:"suggestion,omitempty"`
	Question   string `json:"question"`
	Answer     string `json:"answer"`
	Model      string `json:"model"`
	Effort     string `json:"effort,omitempty"`
}

type chatInfo struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Title   string `json:"title"`
	Days    int    `json:"days"`
	Updated int64  `json:"updated"`
	Expires int64  `json:"expires"`
}

type savedChat struct {
	chatInfo
	Turns []chatTurn `json:"turns,omitempty"`
}

func (app *dashboard) purgeExpiredChats(ctx context.Context) error {
	if err := app.purgeTickHistory(ctx, time.Now()); err != nil {
		return err
	}
	_, err := app.db.ExecContext(ctx, "DELETE FROM assistant_chats WHERE expires<=?", time.Now().Unix())
	return err
}

func (app *dashboard) expireChats(ctx context.Context) {
	timer := time.NewTicker(time.Hour)
	defer timer.Stop()
	for {
		if err := app.purgeExpiredChats(ctx); err != nil && ctx.Err() == nil {
			log.Print("Cannot clean up Ask AI chats and tick history")
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

var chatConflict = errors.New("Chat changed, expired or deleted. Reopen it or save a new copy.")
var chatFull = errors.New("Chat is full. Start a new chat to continue saving.")
var chatQuota = errors.New("You have 50 saved chats. Delete a chat before saving another.")

func (a *assistant) chatOwner(r *http.Request) (string, bool) {
	owner, admin := a.app.notifications.identity(r)
	return owner, admin && owner != "" && a.app.notifications.auth == a.app.oidc
}

func (a *assistant) chats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	owner, admin := a.chatOwner(r)
	if !admin {
		writeError(w, 403, "Administrator identity required.")
		return
	}
	ctx := r.Context()
	var input struct {
		ID       string     `json:"id"`
		Version  int64      `json:"version"`
		Revision string     `json:"revision"`
		Title    string     `json:"title"`
		Days     int        `json:"days"`
		Turns    []chatTurn `json:"turns"`
	}
	if r.Method != "GET" {
		ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*chatSize))
		d.DisallowUnknownFields()
		if ct != "application/json" || d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
			writeError(w, 400, "Invalid or oversized chat.")
			return
		}
	}
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if cfg.Revision == "" || r.Method != "GET" && input.Revision != cfg.Revision {
		writeError(w, 409, "Provider settings changed. Reload before managing chats.")
		return
	}
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		writeError(w, 500, "Cannot access the chat encryption key.")
		return
	}
	var result any
	switch r.Method {
	case "GET":
		if id := r.URL.Query().Get("id"); id != "" {
			result, err = a.readChat(ctx, key, owner, id)
		} else {
			result, err = a.listChats(ctx, key, owner)
		}
	case "DELETE":
		var res sql.Result
		res, err = a.app.db.ExecContext(ctx, "DELETE FROM assistant_chats WHERE scope=? AND owner=? AND id=? AND version=?", a.scope, owner, input.ID, input.Version)
		if err == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				err = chatConflict
			}
		}
		result = true
	case "PUT":
		title := strings.TrimSpace(input.Title)
		if title == "" || utf8.RuneCountInString(title) > 80 || strings.ContainsAny(title, "\r\n") || (input.Days != 7 && input.Days != 30 && input.Days != 90) || (input.ID == "" && (input.Version != 0 || len(input.Turns) == 0)) {
			writeError(w, 400, "Choose a name, retention period and completed conversation.")
			return
		}
		for i, t := range input.Turns {
			if validateNote(t.Suggestion, 300) != nil || strings.TrimSpace(t.Question) == "" || strings.TrimSpace(t.Answer) == "" || len(t.Question) > 48000 || len(t.Answer) > 64<<10 || len(t.Model) > 200 || !validEffort("chat", t.Effort) {
				writeError(w, 400, "Invalid chat text or model.")
				return
			}
			input.Turns[i].Question = redactAI(t.Question)
		}
		info := chatInfo{ID: input.ID, Version: input.Version, Title: title, Days: input.Days}
		result, err = a.saveChat(ctx, key, owner, cfg.Revision, info, input.Turns)
	}
	switch err {
	case nil:
		writeJSON(w, 200, result)
	case chatConflict, chatFull, chatQuota:
		writeError(w, 409, err.Error())
	default:
		writeError(w, 500, "Cannot access encrypted chat history.")
	}
}

func (c chatInfo) kind(owner string) string {
	return fmt.Sprintf("chat:%s:%s:%d:", owner, c.ID, c.Version)
}

func (a *assistant) openChat(key cipher.AEAD, owner string, c *savedChat, title, body []byte) error {
	prefix := c.kind(owner)
	plain, err := key.Open(nil, nil, title, a.aad(prefix+"title"))
	if err != nil {
		return err
	}
	if err = json.Unmarshal(plain, &c.Title); err != nil {
		return err
	}
	c.Days = int((c.Expires - c.Updated) / 86400)
	if body != nil {
		plain, err = key.Open(nil, nil, body, a.aad(prefix+"turns"))
		if err != nil {
			return err
		}
		return json.Unmarshal(plain, &c.Turns)
	}
	return nil
}

func (a *assistant) listChats(ctx context.Context, key cipher.AEAD, owner string) ([]chatInfo, error) {
	rows, err := a.app.db.QueryContext(ctx, "SELECT id,version,updated,expires,title FROM assistant_chats WHERE scope=? AND owner=? AND expires>? ORDER BY updated DESC,id", a.scope, owner, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []chatInfo{}
	for rows.Next() {
		var c savedChat
		var title []byte
		if err := rows.Scan(&c.ID, &c.Version, &c.Updated, &c.Expires, &title); err != nil {
			return nil, err
		}
		if err := a.openChat(key, owner, &c, title, nil); err != nil {
			return nil, err
		}
		list = append(list, c.chatInfo)
	}
	return list, rows.Err()
}

func (a *assistant) readChat(ctx context.Context, key cipher.AEAD, owner, id string) (savedChat, error) {
	var c savedChat
	var title, body []byte
	c.ID = id
	err := a.app.db.QueryRowContext(ctx, "SELECT version,updated,expires,title,transcript FROM assistant_chats WHERE scope=? AND owner=? AND id=? AND expires>?", a.scope, owner, id, time.Now().Unix()).Scan(&c.Version, &c.Updated, &c.Expires, &title, &body)
	if err == sql.ErrNoRows {
		return c, chatConflict
	}
	if err != nil {
		return c, err
	}
	err = a.openChat(key, owner, &c, title, body)
	return c, err
}

// Append only the new completed exchanges. Compare versions on the final write
// so another tab's edits, deletes and expiry cannot silently be overwritten.
func (a *assistant) saveChat(ctx context.Context, key cipher.AEAD, owner, revision string, c chatInfo, turns []chatTurn) (chatInfo, error) {
	create := c.ID == ""
	if create {
		c.ID = rand.Text()
	} else {
		old, err := a.readChat(ctx, key, owner, c.ID)
		if err != nil {
			return c, err
		}
		if old.Version != c.Version {
			return c, chatConflict
		}
		turns = append(old.Turns, turns...)
	}
	c.Version++
	prefix := c.kind(owner)
	if len(turns) > 100 {
		return c, chatFull
	}
	body := a.seal(key, prefix+"turns", turns)
	if len(body) > chatSize {
		return c, chatFull
	}
	title := a.seal(key, prefix+"title", c.Title)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Revision != revision {
		return c, chatConflict
	}
	c.Updated = time.Now().Unix()
	c.Expires = c.Updated + int64(c.Days)*86400
	var res sql.Result
	var err error
	if create {
		res, err = a.app.db.ExecContext(ctx, `INSERT INTO assistant_chats(scope,owner,id,version,updated,expires,title,transcript)
   SELECT ?,?,?,?,?,?,?,? WHERE (SELECT count(*) FROM assistant_chats WHERE scope=? AND owner=? AND expires>?)<?`,
			a.scope, owner, c.ID, c.Version, c.Updated, c.Expires, title, body, a.scope, owner, c.Updated, chatLimit)
	} else {
		res, err = a.app.db.ExecContext(ctx, `UPDATE assistant_chats SET version=?,updated=?,expires=?,title=?,transcript=?
   WHERE scope=? AND owner=? AND id=? AND version=? AND expires>?`,
			c.Version, c.Updated, c.Expires, title, body, a.scope, owner, c.ID, c.Version-1, c.Updated)
	}
	if err != nil {
		return c, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if create {
			return c, chatQuota
		}
		return c, chatConflict
	}
	return c, nil
}
