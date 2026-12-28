package app

import (
	"database/sql"
	"encoding/json"
	"errors"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS settings (k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE IF NOT EXISTS login_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, kind TEXT NOT NULL, ip TEXT NOT NULL, device TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS trim_login_events AFTER INSERT ON login_events BEGIN
	DELETE FROM login_events WHERE id <= NEW.id - 500;
END;
CREATE TABLE IF NOT EXISTS hosts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL, folder_id INTEGER NOT NULL DEFAULT 0, host TEXT NOT NULL, port INTEGER NOT NULL, user TEXT NOT NULL,
	auth TEXT NOT NULL, password BLOB, key_id INTEGER NOT NULL DEFAULT 0, jump_id INTEGER NOT NULL DEFAULT 0, proxy_id INTEGER NOT NULL DEFAULT 0, direct INTEGER NOT NULL DEFAULT 0,
	agent INTEGER NOT NULL DEFAULT 0, agent_dir TEXT NOT NULL DEFAULT '', tags TEXT NOT NULL DEFAULT '',
	note TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, last_used INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS keys (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL, content BLOB NOT NULL, passphrase BLOB, public TEXT NOT NULL, fingerprint TEXT NOT NULL,
	created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS host_keys (host_id INTEGER PRIMARY KEY, key BLOB NOT NULL, first_seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS forwards (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	host_id INTEGER NOT NULL, kind TEXT NOT NULL, listen TEXT NOT NULL, target TEXT NOT NULL DEFAULT '',
	note TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1
);
`

type Store struct {
	db  *sql.DB
	box *secretBox
}

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + foldersSchema + proxiesSchema + geoSchema + mcpCodesSchema + clientsSchema + favDirsSchema); err != nil {
		return nil, err
	}
	if err := migrateSessions(db); err != nil {
		return nil, err
	}
	if err := migrateForwards(db); err != nil {
		return nil, err
	}
	if err := migrateGroups(db); err != nil {
		return nil, err
	}
	if err := migrateHosts(db); err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Get(k string, dest any) (bool, error) {
	return getSetting(s.db, k, dest)
}

func getSetting(db queryer, k string, dest any) (bool, error) {
	var v string
	err := db.QueryRow(`SELECT v FROM settings WHERE k = ?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(v), dest)
}

func (s *Store) Set(k string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, string(b))
	return err
}
