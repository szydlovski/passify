package github

import (
	"reflect"
	"testing"
)

func TestParseEnvExample(t *testing.T) {
	got := ParseEnvExample(`# Database
DATABASE_URL=postgres://user:pass@localhost:5432/app

# Stripe secret key, from the Stripe dashboard
STRIPE_KEY=
export PORT=3000 # where the app listens
NAME="My App"
# OLD_FLAG=1
PORT=4000
not a line
`)
	want := []EnvHint{
		{Name: "DATABASE_URL", Example: "postgres://user:pass@localhost:5432/app", Description: "Database"},
		{Name: "STRIPE_KEY", Description: "Stripe secret key, from the Stripe dashboard"},
		{Name: "PORT", Example: "3000", Description: "where the app listens"},
		{Name: "NAME", Example: "My App"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
}
