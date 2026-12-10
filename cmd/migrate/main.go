// Command migrate applies the embedded schema migrations: `migrate`. Run it once before
// rolling out new API containers. With APP_DATABASE_USER and APP_DATABASE_PASSWORD set, it also
// sets up that login as a member of the restricted app role, for the API and jobs to connect as.
package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	dbfiles "payoutreview/db"
	"payoutreview/internal/store"
)

func main() {
	if err := run(os.Getenv("DATABASE_URL")); err != nil {
		slog.Error("migrate failed", "error", err)
		os.Exit(1)
	}
}

func run(databaseURL string) error {
	conn, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close()
	goose.SetBaseFS(dbfiles.Migrations)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if err := goose.Up(conn, "migrations"); err != nil {
		return err
	}
	user, password := os.Getenv("APP_DATABASE_USER"), os.Getenv("APP_DATABASE_PASSWORD")
	if user == "" && password == "" {
		slog.Warn("APP_DATABASE_USER not set: the API will connect as whatever DATABASE_URL it is given")
		return nil
	}
	return store.EnsureAppLogin(context.Background(), conn, user, password)
}
