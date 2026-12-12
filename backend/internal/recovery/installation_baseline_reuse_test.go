package recovery

import (
	"strings"
	"testing"
)

func TestInstallationBaselineReusesOnlyCurrentCompleteAudit(t *testing.T) {
	f := newWriterFixture(t)
	ctx := t.Context()
	first := func(*MainRead) ([]EligibilityChange, error) { return nil, nil }
	if err := f.authority.EnsureInstallationBaseline(ctx, f.main, first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.authority.Write(ctx, f.main, []Revocation{Source{"scene", "after-baseline"}}, 1, noMutation); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenWriter(ctx, f.gate.Authority)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	reject := func(*MainRead) ([]EligibilityChange, error) { t.Fatal("unexpected census"); return nil, nil }
	if err = opened.EnsureInstallationBaseline(ctx, f.main, reject); err != nil || opened.Scans() != 1 {
		t.Fatal("repeated unchanged audit", opened.Scans(), err)
	}
	if _, err = f.external.Exec("UPDATE revocations SET payload='{}' WHERE sequence=2"); err != nil {
		t.Fatal(err)
	}
	err = opened.EnsureInstallationBaseline(ctx, f.main, reject)
	if err == nil || !strings.Contains(err.Error(), "chain_invalid") || opened.Scans() != 2 {
		t.Fatal("baseline hid an invalid suffix", opened.Scans(), err)
	}
}
