package modeldconn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestUnit_WorkerStartupWaitsForReadyFilePublisher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ready.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"instance":"wrong"}`), 0o600))
	name, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	require.NoError(t, err)
	status, err := ownedWorkerStatus(t.Context(), path, "expected", "cpu")
	require.NoError(t, windows.CloseHandle(handle))
	require.NoError(t, err)
	require.Empty(t, status)

	_, err = ownedWorkerStatus(t.Context(), path, "expected", "cpu")
	require.ErrorContains(t, err, "identity mismatch")
}
