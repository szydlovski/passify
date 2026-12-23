package engine

import (
	"slices"
	"strings"
	"testing"
)

func TestComposeWithout(t *testing.T) {
	file := `# my shop
x-env: &env
  CACHE: redis:6379
  DATABASE_URL: postgres://app:db@db:5432/db?sslmode=disable
services:
  web:
    image: shop
    environment:
      <<: *env
      DB_HOST: "db"   # the database
      DB_NAME: db
      DSN: 'host=db user=app dbname=db'
      JDBC: jdbc:postgresql://db/app
      DEFAULTED: ${DB_HOST:-db}
      OTHER: mydb:5432
      NOTE: the db is slow
    depends_on:
      db:
        condition: service_healthy
      redis:
        condition: service_started
  # keeps things running
  worker:
    image: shop
    command: ["./wait-for-it.sh", "db:5432", "--", "work"]
    environment:
      - PGHOST=db
      - DATABASE_URL=postgres://app:x@database/app
    links:
      - db:database
    depends_on: [db, redis]

  # the database
  db:
    image: postgres:16
    volumes:
      - data:/var/lib/postgresql/data

  # the cache
  redis:
    image: redis:7

  only:
    image: x
    depends_on:
      - db
    restart: always

volumes:
  data:
`
	got, err := composeWithout(file, "db", "shop-db")
	if err != nil {
		t.Fatal(err)
	}
	want := `# my shop
x-env: &env
  CACHE: redis:6379
  DATABASE_URL: postgres://app:db@shop-db:5432/db?sslmode=disable
services:
  web:
    image: shop
    environment:
      <<: *env
      DB_HOST: "shop-db"   # the database
      DB_NAME: db
      DSN: 'host=shop-db user=app dbname=db'
      JDBC: jdbc:postgresql://shop-db/app
      DEFAULTED: ${DB_HOST:-shop-db}
      OTHER: mydb:5432
      NOTE: the db is slow
    depends_on:
      redis:
        condition: service_started
  # keeps things running
  worker:
    image: shop
    command: ["./wait-for-it.sh", "shop-db:5432", "--", "work"]
    environment:
      - PGHOST=shop-db
      - DATABASE_URL=postgres://app:x@shop-db/app
    depends_on: [redis]

  # the database

  # the cache
  redis:
    image: redis:7

  only:
    image: x
    restart: always

volumes:
  data:
`
	if got.File != want {
		t.Errorf("file:\n%s", got.File)
		w, g := strings.Split(want, "\n"), strings.Split(got.File, "\n")
		for i := range min(len(w), len(g)) {
			if w[i] != g[i] {
				t.Fatalf("line %d: %q, want %q", i+1, g[i], w[i])
			}
		}
	}
	if !slices.Contains(got.Check, "service web: environment NOTE") {
		t.Errorf("check %v", got.Check)
	}
	for _, c := range append(got.Changes, got.Check...) {
		if strings.Contains(c, "app:") {
			t.Errorf("a value is shown: %s", c)
		}
	}

	// Several on one line, and names that hold the host themselves.
	for in, want := range map[string]string{
		`- db_host=db`:               `- db_host=long-shop-db`,
		`- "db_url=pg://db:5432/db"`: `- "db_url=pg://long-shop-db:5432/db"`,
	} {
		file := "services:\n  db:\n    image: postgres\n  web:\n    image: x\n    environment:\n      "
		if got, err := composeWithout(file+in+"\n", "db", "long-shop-db"); err != nil {
			t.Errorf("%s: %v", in, err)
		} else if !strings.Contains(got.File, want+"\n") {
			t.Errorf("%s: %s", in, got.File)
		}
	}
	got, err = composeWithout("services:\n  web:\n    image: x\n    command: [\"db:5432\", \"ż\", \"db:5432\"]\n    environment: {A_HOST: db, B_HOST: db, ZÓŁW: ż, C_HOST: db}\n    build:\n      args: [\"H=db\"]\n  db:\n    image: postgres\n", "db", "storefront-db")
	if err != nil || !strings.Contains(got.File, `["storefront-db:5432", "ż", "storefront-db:5432"]`) || !strings.Contains(got.File, "{A_HOST: storefront-db, B_HOST: storefront-db, ZÓŁW: ż, C_HOST: storefront-db}") {
		t.Errorf("one line: %v\n%s", err, got.File)
	}
	if !slices.Contains(got.Check, "service web: build args") {
		t.Errorf("check %v", got.Check)
	}

	for file, why := range map[string]string{
		"services:\n  web:\n    image: x\n  db:\n    image: postgres\n---\nservices:\n  more:\n    image: x\n":         "more than one",
		"services:\n  db:\n    image: postgres\n":                                                                      "only service",
		"services:\n  db: &d\n    image: postgres\n  web:\n    <<: *d\n":                                               "automatically",
		"services:\n  db:\n    image: postgres\n  web:\n    image: x\n    network_mode: service:db\n":                  "network_mode",
		"services:\n  other:\n    image: postgres\n  web:\n    image: x\n":                                             "no service db",
		"services: {db: {image: postgres}, web: {image: x}}\n":                                                         "own block",
		"services:\n  db:\n    image: postgres\n  web:\n    image: x\n    extends:\n      service: db\n":               "extends",
		"services:\n  db:\n    image: postgres\n  web:\n    image: x\n    volumes_from:\n      - db:ro\nvolumes: {}\n": "volumes",
	} {
		if _, err := composeWithout(file, "db", "shop-db"); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want %q", file, err, why)
		}
	}
}
