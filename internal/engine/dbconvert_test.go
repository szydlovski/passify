package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/container"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"passify/internal/spec"
)

func TestCarryOverVariables(t *testing.T) {
	img := &dockerspec.DockerOCIImageConfig{ImageConfig: ocispec.ImageConfig{Env: []string{"PATH=/bin", "LANG=C.UTF-8"}, Entrypoint: []string{"entry.sh"}}}
	in := container.InspectResponse{
		Config: &container.Config{Entrypoint: []string{"entry.sh"}, User: "999", Env: []string{
			"PATH=/bin", "LANG=pl_PL.UTF-8", "TZ=Asia/Tokyo", "EMPTY=", "MYSQL_ROOT_HOST=10.%", "MYSQL_INITDB_SKIP_TZINFO=1",
			"MYSQL_ROOT_PASSWORD=a", "MYSQL_ROOT_PASSWORD_FILE=/run/a", "MARIADB_RANDOM_ROOT_PASSWORD=1", "MYSQL_USER=u", "POSTGRES_DB=x", "PGDATA=/x",
			"POSTGRES_INITDB_WALDIR=/wal", "BACKUP_KEY_FILE=/run/key", "MARIADB_MASTER_HOST=db1", "ODD=${{db.url}}"}},
		HostConfig: &container.HostConfig{ShmSize: 64 << 20, Sysctls: map[string]string{"net.core.somaxconn": "1"}},
	}
	sp := &spec.Service{}
	lost := carryOver(sp, in, img)
	if want := map[string]string{"LANG": "pl_PL.UTF-8", "TZ": "Asia/Tokyo", "EMPTY": "", "MYSQL_ROOT_HOST": "10.%", "MYSQL_INITDB_SKIP_TZINFO": "1"}; !maps.Equal(sp.Env, want) {
		t.Errorf("carried %v", sp.Env)
	}
	if want := []string{"its variable BACKUP_KEY_FILE, MARIADB_MASTER_HOST, ODD, POSTGRES_INITDB_WALDIR", "its user 999", "its sysctls"}; !slices.Equal(lost, want) {
		t.Errorf("lost %q", lost)
	}
}

// A syntax error quotes the statement, which may hold a password hash.
func TestUnquoted(t *testing.T) {
	err := errors.New(`exit status 1: ERROR 1064 (42000) at line 3: You have an error in your SQL syntax near 'THING ON *.* TO app IDENTIFIED BY PASSWORD '*6B4F'' at line 1`)
	if got := unquoted(err).Error(); strings.Contains(got, "6B4F") || !strings.Contains(got, "ERROR 1064") {
		t.Errorf("%s", got)
	}
	if err := unquoted(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}
