package app

import (
	"context"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

func TestBudgetGateRechecksHeldPolicyWithoutWriter(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO config(key,value) VALUES('settings',json_patch(?,'{"budgetExperimentEnabled":true,"budgetMode":"best_effort"}'))
    ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(contract.DefaultSettingsInput()))
	if err != nil {
		t.Fatal(err)
	}
	router, err := app.models.Router(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer router.CloseAndWait(context.Background())
	gate, err := router.Client.Budgets.Current(ctx)
	if err != nil || gate == nil {
		t.Fatalf("read budget: %v", err)
	}
	policy := gate.(*providertransport.NativeGate).Policy
	check := func(want string) {
		t.Helper()
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer c.ExecContext(context.Background(), "ROLLBACK")
		short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, err = policy(short)
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Fatalf("policy check want %q got %v", want, err)
		}
	}
	check("")
	_, err = db.ExecContext(ctx, `CREATE TABLE recovery_model_hold(id INTEGER PRIMARY KEY,restore_id TEXT,status TEXT);
 INSERT INTO recovery_model_hold VALUES(1,'12345678-1234-4123-8123-123456789012','held')`)
	if err != nil {
		t.Fatal(err)
	}
	check("budget_restore_accounting_hold")
}
