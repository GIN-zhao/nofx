package notify

import "testing"

func TestFlattenMarkdown(t *testing.T) {
	got := flattenMarkdown("📈 *开仓 BTCUSDT*\n\n信心: *85%*\n`code`")
	want := "📈 开仓 BTCUSDT\n\n信心: 85%\ncode"
	if got != want {
		t.Fatalf("flattenMarkdown = %q, want %q", got, want)
	}
}

func TestNewEmailDefaultsAndEnabled(t *testing.T) {
	e := NewEmail("", "", "", nil)
	if e.Enabled() {
		t.Fatal("empty token should be disabled")
	}
	if e.accountID != defaultEmailAccountID || e.from != defaultEmailFrom {
		t.Fatalf("defaults not applied: account=%q from=%q", e.accountID, e.from)
	}

	e2 := NewEmail("tok", "", "", []string{" a@b.com ", "", "c@d.com"})
	if !e2.Enabled() {
		t.Fatal("token+recipients should be enabled")
	}
	if len(e2.to) != 2 || e2.to[0] != "a@b.com" || e2.to[1] != "c@d.com" {
		t.Fatalf("recipients = %v", e2.to)
	}
}
