package alert

import (
	"strings"
	"testing"
)

func TestInstanceNameInEmail(t *testing.T) {
	a := Alert{Title: "Deploy of web failed", Message: "boom"}
	if got := subjectOf(a); got != "[Passify] Deploy of web failed" {
		t.Errorf("default subject: %q", got)
	}
	a.Instance = "Client sites"
	if got := subjectOf(a); got != "[Client sites] Deploy of web failed" {
		t.Errorf("named subject: %q", got)
	}
	if !strings.Contains(textOf(a), "Sent by Client sites (Passify).") {
		t.Errorf("footer: %q", textOf(a))
	}
}
