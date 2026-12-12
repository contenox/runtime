package ragtest

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/contenox/runtime/libdbexec"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// DB creates an isolated schema for each PostgreSQL test or a temporary SQLite file.
func DB(t testing.TB) libdbexec.DBManager {
	t.Helper()
	ctx := context.Background()
	var db libdbexec.DBManager
	var err error
	if dsn := os.Getenv("CONTENOX_TEST_RAG_POSTGRES"); dsn != "" {
		admin, err := libdbexec.NewPostgresDBManager(ctx, dsn, "")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, admin.Close()) })
		schema := "rag_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		_, err = admin.WithoutTransaction().ExecContext(ctx, "CREATE SCHEMA "+schema)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := admin.WithoutTransaction().ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
			require.NoError(t, err)
		})
		u, err := url.Parse(dsn)
		require.NoError(t, err)
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		db, err = libdbexec.NewPostgresDBManager(ctx, u.String(), runtimetypes.Schema)
		require.NoError(t, err)
	} else {
		db, err = libdbexec.NewSQLiteDBManager(ctx, filepath.Join(t.TempDir(), "index.db"), runtimetypes.SchemaSQLite)
		require.NoError(t, err)
	}
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func Store(t *testing.T) (context.Context, runtimetypes.Store) {
	t.Helper()
	return context.Background(), runtimetypes.New(DB(t).WithoutTransaction())
}
