package pluginmanager

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	_ "github.com/mattn/go-sqlite3"
)

func queueManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	authorityPath := filepath.Join(root, "authority")
	if err := os.Mkdir(authorityPath, 0700); err != nil {
		t.Fatal(err)
	}
	ledger, err := sql.Open("sqlite3", filepath.Join(authorityPath, "authority.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ledger.Exec(`CREATE TABLE identity(id TEXT PRIMARY KEY,format INTEGER NOT NULL);INSERT INTO identity VALUES('12345678-1234-4123-8123-123456789012',1);CREATE TABLE revocations(sequence INTEGER PRIMARY KEY,previous_hash TEXT NOT NULL,payload TEXT NOT NULL,hash TEXT NOT NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	_ = ledger.Close()
	data := filepath.Join(root, "data")
	if err = os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	main, err := sql.Open("sqlite3", filepath.Join(data, "main.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { main.Close() })
	_, err = main.Exec(`PRAGMA journal_mode=WAL;CREATE TABLE recovery_gate(id INTEGER PRIMARY KEY,value TEXT NOT NULL);CREATE TABLE config(key TEXT PRIMARY KEY,value TEXT NOT NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	gate, _ := json.Marshal(recovery.Gate{Head: recovery.Head{InstanceID: "12345678-1234-4123-8123-123456789012", Hash: strings.Repeat("0", 64)}, Authority: authorityPath, MinimumReader: 1, State: "ready"})
	if _, err = main.Exec("INSERT INTO recovery_gate VALUES(1,?)", string(gate)); err != nil {
		t.Fatal(err)
	}
	authority, err := recovery.OpenWriter(context.Background(), authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { authority.Close() })
	manager, err := New(main, authority, new(botruntime.Runtime), root, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close(context.Background()) })
	return manager, root
}
