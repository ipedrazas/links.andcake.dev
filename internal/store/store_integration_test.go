//go:build integration

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ipedrazas/links.andcake.dev/internal/store"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
	"github.com/ipedrazas/links.andcake.dev/internal/testdb"
)

func TestUsers(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	queries := dbgen.New(pool)

	name := "Ada"
	created, err := queries.CreateUser(ctx, dbgen.CreateUserParams{Email: "Ada@Example.com", DisplayName: &name})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if created.ID.Version() != 7 {
		t.Errorf("id version = %d, want 7", created.ID.Version())
	}
	if created.CreatedAt.IsZero() {
		t.Error("created_at was not set")
	}

	t.Run("lookup ignores email case", func(t *testing.T) {
		got, err := queries.GetUserByEmail(ctx, "ada@example.COM")
		if err != nil {
			t.Fatalf("GetUserByEmail: %v", err)
		}
		if got.ID != created.ID {
			t.Errorf("id = %s, want %s", got.ID, created.ID)
		}
		if got.DisplayName == nil || *got.DisplayName != name {
			t.Errorf("display name = %v, want %q", got.DisplayName, name)
		}
		if got.DisabledAt != nil {
			t.Errorf("disabled_at = %v, want nil", got.DisabledAt)
		}
	})

	t.Run("email is unique regardless of case", func(t *testing.T) {
		_, err := queries.CreateUser(ctx, dbgen.CreateUserParams{Email: "ADA@example.com"})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Errorf("error = %v, want unique violation", err)
		}
	})

	t.Run("unknown email is not found", func(t *testing.T) {
		_, err := queries.GetUserByEmail(ctx, "nobody@example.com")
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("error = %v, want pgx.ErrNoRows", err)
		}
	})

	t.Run("migrating again changes nothing", func(t *testing.T) {
		if err := store.Migrate(ctx, pool); err != nil {
			t.Errorf("second Migrate: %v", err)
		}
	})
}
