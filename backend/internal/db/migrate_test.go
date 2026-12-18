package db

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/clearset/backend/migrations"
)

func TestLatestVersionIsTwelve(t *testing.T) {
	v, err := LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v != 12 {
		t.Fatalf("LatestVersion = %d, want 12", v)
	}
}

func TestEveryUpMigrationHasADown(t *testing.T) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	ups := 0
	for n := range names {
		if base, ok := strings.CutSuffix(n, ".up.sql"); ok {
			ups++
			if !names[base+".down.sql"] {
				t.Errorf("%s has no matching down migration", n)
			}
		}
	}
	if ups != 12 {
		t.Errorf("found %d up migrations, want 12", ups)
	}
}

func TestToPgx5URL(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@h:5432/d?sslmode=disable": "pgx5://u:p@h:5432/d?sslmode=disable",
		"postgresql://u@h/d":                      "pgx5://u@h/d",
	}
	for in, want := range cases {
		if got := toPgx5URL(in); got != want {
			t.Errorf("toPgx5URL(%q) = %q, want %q", in, got, want)
		}
	}
}
