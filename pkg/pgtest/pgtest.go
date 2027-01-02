// Package pgtest gives a package's tests a database that is only theirs.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Fresh makes a database with the migrations of one service applied, and a
// function that drops it. It ends the process if DATABASE_URL is not set.
//
// The database sorts text the way people do, because that is what the postgres
// image gives and what a sort key must not depend on.
func Fresh(name, migrations string) (*pgxpool.Pool, func()) {
	ctx := context.Background()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is not set; see docs/10-local-setup.md")
		if os.Getenv("CI") != "" {
			os.Exit(1)
		}
		os.Exit(0)
	}
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	admin, err := pgxpool.New(ctx, url)
	must(err)
	db := admin.Config().ConnConfig.Database + "_" + name + "_test"
	_, err = admin.Exec(ctx, `drop database if exists `+db+` with (force)`)
	must(err)
	_, err = admin.Exec(ctx, `create database `+db+
		` template template0 locale_provider icu icu_locale 'en-US' locale 'C.UTF-8'`)
	must(err)

	cfg, err := pgxpool.ParseConfig(url)
	must(err)
	cfg.ConnConfig.Database = db
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	files, _ := filepath.Glob(filepath.Join(migrations, "*.sql"))
	if len(files) == 0 {
		panic("no migrations in " + migrations)
	}
	for _, f := range files {
		sql, err := os.ReadFile(f)
		must(err)
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			panic(fmt.Sprintf("%s: %v", f, err))
		}
	}
	return pool, func() {
		pool.Close()
		_, _ = admin.Exec(ctx, `drop database if exists `+db+` with (force)`)
		admin.Close()
	}
}
