package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

func openStore(ctx context.Context, directory string) (*sql.DB, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(directory, "inventory.sqlite"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS source_choices (
		server_path TEXT NOT NULL,
		plugin_key TEXT NOT NULL,
		provider TEXT NOT NULL,
		project TEXT NOT NULL,
		url TEXT NOT NULL,
		jenkins_jar TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (server_path, plugin_key)
	);
	CREATE TABLE IF NOT EXISTS file_versions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		root TEXT NOT NULL,
		path TEXT NOT NULL,
		saved TEXT NOT NULL,
		content BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS versions_by_file ON file_versions(root, path, id);
	CREATE TABLE IF NOT EXISTS provider_credentials (
		provider TEXT PRIMARY KEY,
		secret BLOB NOT NULL
	);
	CREATE TABLE IF NOT EXISTS assistant_settings (
		scope TEXT PRIMARY KEY, config BLOB NOT NULL, last_attempt INTEGER NOT NULL DEFAULT 0, report BLOB
	);
	CREATE TABLE IF NOT EXISTS assistant_ticks (
		scope TEXT NOT NULL, kind INTEGER NOT NULL, stamp INTEGER NOT NULL,
		payload BLOB NOT NULL, PRIMARY KEY(scope,kind,stamp)
	);
	CREATE INDEX IF NOT EXISTS assistant_ticks_expiry ON assistant_ticks(stamp);
	CREATE INDEX IF NOT EXISTS assistant_tick_profiles ON assistant_ticks(scope, stamp / 900000, stamp) WHERE kind=1;
	CREATE TRIGGER IF NOT EXISTS remove_assistant_ticks AFTER DELETE ON assistant_settings
	BEGIN DELETE FROM assistant_ticks WHERE scope=OLD.scope; END;
	CREATE TABLE IF NOT EXISTS assistant_chats (
		scope TEXT NOT NULL, owner TEXT NOT NULL, id TEXT NOT NULL,
		version INTEGER NOT NULL, updated INTEGER NOT NULL, expires INTEGER NOT NULL,
		title BLOB NOT NULL, transcript BLOB NOT NULL,
		PRIMARY KEY(scope,owner,id)
	);
	CREATE INDEX IF NOT EXISTS chats_expiry ON assistant_chats(expires);
	CREATE TRIGGER IF NOT EXISTS remove_assistant_chats AFTER DELETE ON assistant_settings
	BEGIN DELETE FROM assistant_chats WHERE scope=OLD.scope; END;
	CREATE TABLE IF NOT EXISTS notification_settings (
		scope TEXT NOT NULL, owner TEXT NOT NULL, channel TEXT NOT NULL, events TEXT NOT NULL,
		config BLOB NOT NULL, last_result TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(scope,owner,channel)
	);
	CREATE TABLE IF NOT EXISTS notification_queue (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		scope TEXT NOT NULL, owner TEXT NOT NULL, channel TEXT NOT NULL, event_id TEXT NOT NULL,
		body TEXT NOT NULL, tries INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL DEFAULT 0,
		UNIQUE(scope,owner,channel,event_id)
	);
	CREATE INDEX IF NOT EXISTS notifications_due ON notification_queue(scope,due) WHERE tries < 3;
	CREATE TABLE IF NOT EXISTS discord_links (
		scope TEXT NOT NULL, guild TEXT NOT NULL, owner TEXT NOT NULL, recipient TEXT NOT NULL, identity BLOB NOT NULL,
		PRIMARY KEY(scope,guild,owner), UNIQUE(scope,guild,recipient)
	);
	CREATE TABLE IF NOT EXISTS discord_preferences (
		scope TEXT NOT NULL, recipient TEXT NOT NULL, setting TEXT NOT NULL, value TEXT NOT NULL,
		PRIMARY KEY(scope,recipient,setting)
	);
	CREATE TABLE IF NOT EXISTS maria_analysis (
		instance TEXT NOT NULL, checked INTEGER NOT NULL, report TEXT NOT NULL,
		PRIMARY KEY(instance,checked)
	);
	CREATE INDEX IF NOT EXISTS maria_analysis_expiry ON maria_analysis(checked);
	CREATE TABLE IF NOT EXISTS maria_schemas (
		instance TEXT NOT NULL, name TEXT NOT NULL, checked INTEGER NOT NULL, stats TEXT NOT NULL,
		PRIMARY KEY(instance,name,checked)
	);
	CREATE INDEX IF NOT EXISTS maria_schemas_expiry ON maria_schemas(checked);
	CREATE TABLE IF NOT EXISTS maria_history (
		instance TEXT NOT NULL, checked INTEGER NOT NULL, report TEXT NOT NULL,
		PRIMARY KEY(instance,checked)
	);
	CREATE INDEX IF NOT EXISTS maria_history_expiry ON maria_history(checked);
	CREATE TABLE IF NOT EXISTS notification_metrics (
		scope TEXT NOT NULL, minute INTEGER NOT NULL, players INTEGER, tps REAL, mspt REAL,
		entities INTEGER, chunks INTEGER, PRIMARY KEY(scope,minute)
	);
	CREATE TABLE IF NOT EXISTS skipped_updates (
		server_path TEXT NOT NULL,
		update_id TEXT NOT NULL,
		PRIMARY KEY (server_path, update_id)
	);
	CREATE TABLE IF NOT EXISTS update_attempts (
		server_path TEXT NOT NULL,
		id TEXT NOT NULL,
		plugin TEXT NOT NULL,
		status TEXT NOT NULL,
		created INTEGER NOT NULL,
		record BLOB NOT NULL,
		PRIMARY KEY (server_path, id)
	);
	CREATE UNIQUE INDEX IF NOT EXISTS active_update_per_plugin ON update_attempts (server_path, plugin)
		WHERE status IN ('publishing', 'queued');
	-- Older records lack a confirmation time. Start their two weeks once,
	-- without treating the queue date as evidence of successful startup.
	UPDATE update_attempts SET record = CAST(json_set(CAST(record AS TEXT),
		'$.observedAt', strftime('%Y-%m-%dT%H:%M:%SZ','now')) AS BLOB)
		WHERE status = 'verified' AND json_extract(CAST(record AS TEXT), '$.verifiedAt') IS NULL
		AND json_extract(CAST(record AS TEXT), '$.observedAt') IS NULL`)
	// Existing jobs retain automatic artifact matching until an operator selects a JAR.
	if err == nil {
		var present bool
		err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('source_choices') WHERE name='jenkins_jar')`).Scan(&present)
		if err == nil && !present {
			_, err = db.ExecContext(ctx, `ALTER TABLE source_choices ADD COLUMN jenkins_jar TEXT NOT NULL DEFAULT ''`)
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func sourceChoices(ctx context.Context, db *sql.DB, serverPath string) (map[string]Source, error) {
	rows, err := db.QueryContext(ctx, `SELECT plugin_key, provider, project, url, jenkins_jar FROM source_choices WHERE server_path = ?`, serverPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	choices := make(map[string]Source)
	for rows.Next() {
		var key string
		var source Source
		if err := rows.Scan(&key, &source.Provider, &source.Project, &source.URL, &source.JenkinsJar); err != nil {
			return nil, err
		}
		// Older versions saved job and JAR links as generic websites.
		if source.Provider == "Publisher website" {
			if tracked, ok := customSource(source.URL, false); ok {
				source = tracked
			}
		}
		choices[key] = source
	}
	return choices, rows.Err()
}

func saveChoice(ctx context.Context, db *sql.DB, serverPath, key string, source *Source) error {
	if source == nil {
		_, err := db.ExecContext(ctx, `DELETE FROM source_choices WHERE server_path = ? AND plugin_key = ?`, serverPath, key)
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO source_choices (server_path, plugin_key, provider, project, url, jenkins_jar)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(server_path, plugin_key) DO UPDATE SET provider = excluded.provider,
		project = excluded.project, url = excluded.url, jenkins_jar = excluded.jenkins_jar`,
		serverPath, key, source.Provider, source.Project, source.URL, source.JenkinsJar)
	return err
}
