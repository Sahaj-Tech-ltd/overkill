package automation

import (
	"database/sql"
	"os"
	"testing"
	"time"
)

// Runs only when OVERKILL_TEST_DATABASE_URL points at a disposable Postgres.
func TestPostgresAlarmStoreUpgradesLegacyTable(t *testing.T) {
	dsn := os.Getenv("OVERKILL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OVERKILL_TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE IF EXISTS automation_alarms`); err != nil {
		t.Fatal(err)
	}
	// The schema internal/db used to create before the store's own.
	if _, err := db.Exec(`CREATE TABLE automation_alarms (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', schedule TEXT NOT NULL, action TEXT NOT NULL DEFAULT '', enabled BOOLEAN NOT NULL DEFAULT true, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatal(err)
	}
	store, err := NewPostgresAlarmStore(db)
	if err != nil {
		t.Fatalf("migrate legacy table: %v", err)
	}
	a := &Alarm{ID: "a1", Name: "check", FireAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second), Prompt: "check the deploy"}
	if err := store.Save(a); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := store.Load()
	if err != nil || len(got) != 1 || got[0].Prompt != "check the deploy" || !got[0].FireAt.Equal(a.FireAt) {
		t.Fatalf("load = %+v, %v", got, err)
	}
	if _, err := NewPostgresAlarmStore(db); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	_, _ = db.Exec(`DROP TABLE automation_alarms`)
}
