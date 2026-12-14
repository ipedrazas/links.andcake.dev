//go:build integration

package objectstore_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
)

// image is the S3-compatible server tests run against. Keep it in step with
// compose.yaml.
const image = "versity/versitygw:v1.12.0"

func startStore(t *testing.T) *objectstore.Store {
	t.Helper()
	ctx := context.Background()

	container, err := testcontainers.Run(ctx, image,
		testcontainers.WithExposedPorts("7070/tcp"),
		testcontainers.WithEnv(map[string]string{"ROOT_ACCESS_KEY": "test", "ROOT_SECRET_KEY": "test-secret"}),
		testcontainers.WithCmd("posix", "/tmp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("7070/tcp")),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start object store container: %v", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "7070/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}

	store := objectstore.New(objectstore.Config{
		Endpoint: endpoint, Region: "us-east-1", Bucket: "snapshots",
		AccessKey: "test", SecretKey: "test-secret",
	})
	if err := store.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	return store
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	store := startStore(t)

	t.Run("an object can be read back", func(t *testing.T) {
		body := []byte("\x00binary\xff and text")
		if err := store.Put(ctx, "assets/abc", "image/png", body); err != nil {
			t.Fatalf("Put: %v", err)
		}
		reader, err := store.Get(ctx, "assets/abc")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		defer reader.Close() //nolint:errcheck // test
		got, err := io.ReadAll(reader)
		if err != nil || string(got) != string(body) {
			t.Errorf("read %q (%v), want %q", got, err, body)
		}
	})

	t.Run("a missing key is reported as not found", func(t *testing.T) {
		_, err := store.Get(ctx, "assets/nope")
		if !errors.Is(err, objectstore.ErrNotFound) {
			t.Errorf("error = %v, want ErrNotFound", err)
		}
	})

	t.Run("creating the bucket again is fine", func(t *testing.T) {
		if err := store.EnsureBucket(ctx); err != nil {
			t.Errorf("second EnsureBucket: %v", err)
		}
	})

	t.Run("putting the same key twice replaces it", func(t *testing.T) {
		for _, body := range []string{"one", "two"} {
			if err := store.Put(ctx, "k", "text/plain", []byte(body)); err != nil {
				t.Fatalf("Put: %v", err)
			}
		}
		reader, err := store.Get(ctx, "k")
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close() //nolint:errcheck // test
		if got, _ := io.ReadAll(reader); string(got) != "two" {
			t.Errorf("read %q, want two", got)
		}
	})
}
