package acpsvc

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/contenox/runtime/libacp"
	"github.com/contenox/runtime/runtime/agentservice"
	"github.com/contenox/runtime/runtime/missionservice"
	"github.com/contenox/runtime/runtime/missiontools"
	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/stretchr/testify/require"
)

func TestUnit_ParsePlanCommand(t *testing.T) {
	goal, ok := parsePlanCommand("/plan build the parser")
	require.True(t, ok)
	require.Equal(t, "build the parser", goal)

	goal, ok = parsePlanCommand("/plan")
	require.True(t, ok)
	require.Empty(t, goal)

	_, ok = parsePlanCommand("/planning is not a command")
	require.False(t, ok)

	_, ok = parsePlanCommand("plan build it")
	require.False(t, ok)
}

func TestUnit_PlanPreambleNamesTheStartTool(t *testing.T) {
	preamble := planPreamble("ship v1")
	require.Contains(t, preamble, "GOAL: ship v1")
	require.Contains(t, preamble, "mission_start")
	require.Contains(t, preamble, "IN ORDER")
}

func TestUnit_PlanCommandIsRegistered(t *testing.T) {
	found := false
	for _, command := range allACPCommands() {
		if command.Name == planCommandName {
			found = true
			require.Contains(t, command.Description, "subagent")
		}
	}
	require.True(t, found, "/plan must be advertised")
}

func TestUnit_PlanMissingFleetExplainsWhatIsNeeded(t *testing.T) {
	err := planPreambleForMissingFleet()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "/plan"))
	require.True(t, strings.Contains(err.Error(), "fleet"))
}

type planSpawner struct {
	spec missiontools.SubagentSpec
}

func (s *planSpawner) Spawn(_ context.Context, spec missiontools.SubagentSpec) (missiontools.SubagentHandle, error) {
	s.spec = spec
	return missiontools.SubagentHandle{MissionID: "child"}, nil
}

func TestFirstPlanTurnCanDiscoverAndDispatchANamedMission(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("nativeTurnRegistry=%t", registered), func(t *testing.T) {
			fleet, db := missionCommandTransport(t, &fakeDispatcher{})
			missions := missionservice.New(db)
			ctx := t.Context()
			require.NoError(t, missions.Create(ctx, &missionservice.Mission{ID: "child", AgentName: "agent-planner", Intent: "inspect code", HITLPolicyName: "read_only"}))
			_, err := missions.Finish(ctx, "child", missionservice.StatusLanded, "done")
			require.NoError(t, err)
			spawn := &planSpawner{}
			repo := missiontools.New(missions, nil, missiontools.WithSpawner(spawn, missions, func(context.Context) (string, string) {
				return "agent-reviewer", "read_only"
			}))
			var schemas []taskengine.Tool
			model := &loopbackAgent{promptFunc: func(ctx context.Context, req agentservice.PromptRequest) (*agentservice.PromptResponse, error) {
				var err error
				schemas, err = repo.GetToolsForToolsByName(ctx, missiontools.ToolsProviderName)
				if err != nil {
					return nil, err
				}
				_, _, err = repo.Exec(ctx, time.Now(), map[string]any{"agent": "agent-planner", "intent": "inspect code"}, false,
					&taskengine.ToolsCall{Name: missiontools.ToolsProviderName, ToolName: missiontools.ToolNameStartMission})
				return &agentservice.PromptResponse{StopReason: agentservice.StopEndTurn}, err
			}}
			tr, sid, _ := transportWithFakeAgent(model)
			if registered {
				withRegistry, id, registry := transportWithRegistry(model)
				defer registry.Close()
				tr, sid = withRegistry, id
			}
			tr.deps.DB, tr.deps.Fleet, tr.deps.Agents = db, fleet.deps.Fleet, fleet.deps.Agents
			tr.sessions[sid].Cwd = t.TempDir()
			req := libacp.PromptRequest{SessionID: sid, Prompt: []libacp.ContentBlock{libacp.NewTextContent("/plan inspect code")}}
			_, err = tr.Prompt(ctx, req)
			require.NoError(t, err)
			require.Len(t, schemas, 1)
			require.Equal(t, missiontools.ToolNameStartMission, schemas[0].Function.Name)
			require.Contains(t, schemas[0].Function.Description, "agent-planner")
			require.NotContains(t, schemas[0].Function.Description, "agent-off")
			require.Equal(t, missiontools.SubagentSpec{AgentName: "agent-planner", Intent: "inspect code", HITLPolicyName: "read_only",
				ParentSessionID: tr.sessions[sid].InternalSessionID, Cwd: tr.sessions[sid].Cwd}, spawn.spec)
		})
	}
}
