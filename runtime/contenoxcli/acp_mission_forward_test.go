package contenoxcli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/contenox/runtime/runtime/fleetservice"
	"github.com/contenox/runtime/runtime/missionservice"
	"github.com/contenox/runtime/runtime/missiontools"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/stretchr/testify/require"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func newTestForwarder(t *testing.T, env map[string]string) *missionForwarder {
	t.Helper()
	f := newMissionForwarder()
	f.getenv = envMap(env)
	return f
}

func TestUnit_MissionForwarder_DiscoveryIsEnvOnly(t *testing.T) {
	ctx := context.Background()

	f := newTestForwarder(t, map[string]string{envServeURL: "http://serve.example:8080"})
	u, _ := f.discover(ctx)
	require.Equal(t, "http://serve.example:8080", u, "the target is exactly CONTENOX_SERVER_URL")

	f = newTestForwarder(t, map[string]string{envServeURL: "serve.example:8080"})
	u, _ = f.discover(ctx)
	require.Equal(t, "http://serve.example:8080", u, "a bare host:port defaults to http")

	f = newTestForwarder(t, map[string]string{})
	u, _ = f.discover(ctx)
	require.Equal(t, "", u, "no presence fallback, no loopback default: an unset env resolves to empty")
}

type fakeServe struct {
	srv          *httptest.Server
	healthHits   int32
	lastDispatch fleetservice.DispatchRequest
	lastAuth     string
	knownAgents  map[string]bool
	healthDown   bool
}

func newFakeServe(t *testing.T) *fakeServe {
	t.Helper()
	fs := &fakeServe{knownAgents: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fs.healthHits, 1)
		if fs.healthDown {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /api/fleet/dispatch", func(w http.ResponseWriter, r *http.Request) {
		fs.lastAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&fs.lastDispatch)
		_ = json.NewEncoder(w).Encode(fleetservice.DispatchResult{
			InstanceID: "inst-remote", SessionID: "sess-remote", MissionID: "m-remote",
		})
	})
	mux.HandleFunc("GET /api/agents/by-name/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !fs.knownAgents[name] {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "agent not found"}})
			return
		}
		_ = json.NewEncoder(w).Encode(runtimetypes.Agent{Name: name, Enabled: true})
	})
	fs.srv = httptest.NewServer(mux)
	t.Cleanup(fs.srv.Close)
	return fs
}

func TestUnit_MissionForwarder_ReachableProbesHealthAndCaches(t *testing.T) {
	fs := newFakeServe(t)
	f := newTestForwarder(t, map[string]string{envServeURL: fs.srv.URL})
	now := time.Unix(0, 0)
	f.now = func() time.Time { return now }
	f.probeTTL = time.Second

	require.True(t, f.Reachable(), "a live serve /health(200) must read reachable")
	require.Equal(t, int32(1), atomic.LoadInt32(&fs.healthHits))

	require.True(t, f.Reachable())
	require.Equal(t, int32(1), atomic.LoadInt32(&fs.healthHits), "within TTL the probe is cached")

	now = now.Add(2 * time.Second)
	require.True(t, f.Reachable())
	require.Equal(t, int32(2), atomic.LoadInt32(&fs.healthHits), "past TTL the probe re-runs")

	fs.healthDown = true
	now = now.Add(2 * time.Second)
	require.False(t, f.Reachable(), "a non-200 /health must read unreachable")
}

func TestUnit_MissionForwarder_Reachable_ConnectionRefused(t *testing.T) {
	fs := newFakeServe(t)
	url := fs.srv.URL
	fs.srv.Close()
	f := newTestForwarder(t, map[string]string{envServeURL: url})
	require.False(t, f.Reachable(), "a serve with nothing listening reads unreachable")
	require.Equal(t, url, f.TargetURL(), "TargetURL still names the configured serve for the teaching error")
}

func TestUnit_MissionForwarder_Dispatch(t *testing.T) {
	fs := newFakeServe(t)
	f := newTestForwarder(t, map[string]string{envServeURL: fs.srv.URL, envServeToken: "sekret"})

	res, err := f.Dispatch(context.Background(), fleetservice.DispatchRequest{
		AgentName:       "reporter",
		Intent:          "triage the failing run",
		HITLPolicyName:  "hitl-policy-default.json",
		ParentSessionID: "acp-parent-session",
	})
	require.NoError(t, err)
	require.Equal(t, "m-remote", res.MissionID)
	require.Equal(t, "reporter", fs.lastDispatch.AgentName)
	require.Equal(t, "triage the failing run", fs.lastDispatch.Intent)
	require.Equal(t, "acp-parent-session", fs.lastDispatch.ParentSessionID,
		"the firing session id must ride the dispatch as the supervision edge")
	require.Equal(t, "Bearer sekret", fs.lastAuth,
		"the token comes from CONTENOX_SERVER_TOKEN and authenticates the forwarded dispatch")
}

func TestUnit_MissionForwarder_GetByName(t *testing.T) {
	fs := newFakeServe(t)
	fs.knownAgents["planner"] = true
	f := newTestForwarder(t, map[string]string{envServeURL: fs.srv.URL})

	agent, err := f.GetByName(context.Background(), "planner")
	require.NoError(t, err)
	require.Equal(t, "planner", agent.Name)

	_, err = f.GetByName(context.Background(), "not-an-agent")
	require.Error(t, err, "an unknown agent must surface as an error (read as 'not a named agent')")
}

func TestMissionForwarderDiscoversAgentsAndReadsResultsOnTheDispatchHost(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agents/mission-catalog", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("workspaceId") != "project A" || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unexpected workspace or credential", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]missiontools.MissionAgent{{Name: "editor", Description: "Edit code."}})
	})
	mux.HandleFunc("GET /api/missions/child", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(missionservice.Mission{ID: "child", Status: missionservice.StatusLanded})
	})
	mux.HandleFunc("GET /api/missions/child/reports", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]missionservice.Report{{Summary: "Applied the patch."}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	f := newTestForwarder(t, map[string]string{envServeURL: server.URL, envServeToken: "test-token"})
	agents, err := f.forwardConfig().Agents(t.Context(), "project A")
	require.NoError(t, err)
	require.Equal(t, []missiontools.MissionAgent{{Name: "editor", Description: "Edit code."}}, agents)
	mission, err := f.Get(t.Context(), "child")
	require.NoError(t, err)
	require.Equal(t, missionservice.StatusLanded, mission.Status)
	reports, err := f.ListReports(t.Context(), "child", 20)
	require.NoError(t, err)
	require.Len(t, reports, 1)
	require.Equal(t, "Applied the patch.", reports[0].Summary)
}

func TestUnit_NormalizeBaseURL(t *testing.T) {
	require.Equal(t, "http://host:8080", normalizeBaseURL("host:8080"), "a bare host:port defaults to http")
	require.Equal(t, "https://host:8443", normalizeBaseURL("https://host:8443/"), "a scheme is kept; trailing slash trimmed")
}
