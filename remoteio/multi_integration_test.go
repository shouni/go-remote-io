package remoteio_test

import (
	"context"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shouni/go-remote-io/remoteio"
	"github.com/shouni/go-remote-io/remoteio/gcs"
	"github.com/shouni/go-remote-io/remoteio/memio"
)

// This file is an external test package (remoteio_test).
// It is the boundary that keeps cloud SDKs out of the dependencies of remoteio itself,
// so tests importing gcs go here or in the scheme's own package.

const bucket = "test-bucket"

// newMultiStore returns one Store bundling the GCS fake and an in-memory handler,
// so routing and cross-scheme copies are exercised with a real cloud SDK on one side.
func newMultiStore(t *testing.T) remoteio.Store {
	t.Helper()

	gcsServer, err := fakestorage.NewServerWithOptions(fakestorage.Options{BucketsLocation: "US"})
	require.NoError(t, err)
	t.Cleanup(gcsServer.Stop)
	gcsServer.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: bucket})

	gcsFactory, err := gcs.New(context.Background(), gcs.WithClient(gcsServer.Client()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gcsFactory.Close() })

	gcsHandler, err := gcsFactory.Handler()
	require.NoError(t, err)

	return remoteio.NewStore(gcsHandler, memio.New())
}

func gcsURI(name string) string { return remoteio.BuildURI(gcs.Scheme, bucket, name) }
func memURI(name string) string { return remoteio.BuildURI(memio.DefaultScheme, bucket, name) }

func TestMultiSchemeStore(t *testing.T) {
	ctx := context.Background()
	store := newMultiStore(t)

	t.Run("both schemes are registered", func(t *testing.T) {
		router, ok := store.(*remoteio.Router)
		require.True(t, ok)
		assert.Equal(t, []string{"file", "gs", "mem"}, router.Schemes(), "stable in lexical order")
	})

	t.Run("one store reads and writes both", func(t *testing.T) {
		require.NoError(t, remoteio.WriteAll(ctx, store, gcsURI("a.txt"), []byte("from gcs")))
		require.NoError(t, remoteio.WriteAll(ctx, store, memURI("a.txt"), []byte("from mem")))

		got, err := remoteio.ReadAll(ctx, store, gcsURI("a.txt"))
		require.NoError(t, err)
		assert.Equal(t, "from gcs", string(got))

		got, err = remoteio.ReadAll(ctx, store, memURI("a.txt"))
		require.NoError(t, err)
		assert.Equal(t, "from mem", string(got))
	})

	// In a cross-scheme copy, the source stream is not an io.Seeker.
	t.Run("copies from GCS to another scheme", func(t *testing.T) {
		require.NoError(t, remoteio.WriteAll(ctx, store, gcsURI("src/payload.bin"), []byte("cross-scheme")))
		require.NoError(t, store.Copy(ctx, gcsURI("src/payload.bin"), memURI("dst/payload.bin")))

		got, err := remoteio.ReadAll(ctx, store, memURI("dst/payload.bin"))
		require.NoError(t, err)
		assert.Equal(t, "cross-scheme", string(got))
	})

	t.Run("copies from another scheme to GCS", func(t *testing.T) {
		require.NoError(t, remoteio.WriteAll(ctx, store, memURI("src/back.bin"), []byte("back")))
		require.NoError(t, store.Copy(ctx, memURI("src/back.bin"), gcsURI("dst/back.bin")))

		got, err := remoteio.ReadAll(ctx, store, gcsURI("dst/back.bin"))
		require.NoError(t, err)
		assert.Equal(t, "back", string(got))
	})

	t.Run("same store handles local paths", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, remoteio.WriteAll(ctx, store, dir+"/local.txt", []byte("local")))

		got, err := remoteio.ReadAll(ctx, store, dir+"/local.txt")
		require.NoError(t, err)
		assert.Equal(t, "local", string(got))
	})

	t.Run("unregistered scheme returns ErrUnsupportedScheme", func(t *testing.T) {
		_, err := store.Open(ctx, "azure://container/blob")
		assert.ErrorIs(t, err, remoteio.ErrUnsupportedScheme)
	})
}

// Checks that narrowing the scope with Sub works the same way for every scheme.
func TestSubAcrossSchemes(t *testing.T) {
	ctx := context.Background()
	store := newMultiStore(t)

	for name, base := range map[string]string{"gcs": gcsURI("jobs"), "mem": memURI("jobs")} {
		t.Run(name, func(t *testing.T) {
			jobs := store.Sub(base)

			require.NoError(t, remoteio.WriteAll(ctx, jobs, "j1/status.json", []byte(`{"state":"done"}`)))

			data, err := remoteio.ReadAll(ctx, jobs, "j1/status.json")
			require.NoError(t, err)
			assert.JSONEq(t, `{"state":"done"}`, string(data))

			// The same object can be read from the root store with the full URI too.
			data, err = remoteio.ReadAll(ctx, store, base+"/j1/status.json")
			require.NoError(t, err)
			assert.JSONEq(t, `{"state":"done"}`, string(data))

			var ids []string
			for entry, err := range jobs.List(ctx, "", remoteio.WithDelimiter("/")) {
				require.NoError(t, err)
				if entry.IsPrefix {
					ids = append(ids, entry.Name)
				}
			}
			assert.Equal(t, []string{"j1/"}, ids)
		})
	}
}
