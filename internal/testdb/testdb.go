// Package testdb gives each test a database of its own. Tests use SQLite,
// or PostgreSQL when FLAKETRAP_TEST_POSTGRES holds the URL of a server.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// New returns the -db value of an empty database.
func New(t testing.TB) string {
	t.Helper()
	server := os.Getenv("FLAKETRAP_TEST_POSTGRES")
	if server == "" {
		return filepath.Join(t.TempDir(), "ft.db")
	}
	return newSchema(t, server)
}

// Postgres is New for tests that only make sense on PostgreSQL.
func Postgres(t testing.TB) string {
	t.Helper()
	server := os.Getenv("FLAKETRAP_TEST_POSTGRES")
	if server == "" {
		t.Skip("FLAKETRAP_TEST_POSTGRES is not set")
	}
	return newSchema(t, server)
}

func newSchema(t testing.TB, server string) string {
	t.Helper()
	name := "ft_test_" + strings.ToLower(rand.Text())
	query(t, server, `CREATE SCHEMA `+name)
	t.Cleanup(func() { query(t, server, `DROP SCHEMA `+name+` CASCADE`) })
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal("FLAKETRAP_TEST_POSTGRES is not a URL")
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

func query(t testing.TB, server, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatalf("connect to the test PostgreSQL: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
