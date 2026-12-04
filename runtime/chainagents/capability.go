package chainagents

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/contenox/runtime/runtime/missiontools"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/taskengine"
)

func MissionCapable(agent *runtimetypes.Agent) bool {
	_, ok := missionAgent(agent)
	return ok
}

func missionAgent(agent *runtimetypes.Agent) (missiontools.MissionAgent, bool) {
	if agent == nil || agent.Kind != runtimetypes.AgentKindChain {
		return missiontools.MissionAgent{}, false
	}
	cfg, err := agent.ChainConfig()
	if err != nil || cfg.Path == "" || cfg.Refused != "" {
		return missiontools.MissionAgent{}, false
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		return missiontools.MissionAgent{}, false
	}
	var chain taskengine.TaskChainDefinition
	if err := json.Unmarshal(data, &chain); err != nil {
		return missiontools.MissionAgent{}, false
	}
	if shippedAgentChains[chain.ID] || shippedAgentChains[agent.Name] || !ChainGrantsMissionTools(&chain) {
		return missiontools.MissionAgent{}, false
	}
	return missiontools.MissionAgent{Name: agent.Name, Description: chain.Description}, true
}

// MissionAgents lists the enabled mission declarations visible in a workspace.
func MissionAgents(ctx context.Context, store runtimetypes.Store, workspaceID string) ([]missiontools.MissionAgent, error) {
	agents := []missiontools.MissionAgent{}
	var cursor *time.Time
	var afterID string
	for {
		page, err := store.ListAgents(ctx, cursor, runtimetypes.MAXLIMIT, afterID)
		if err != nil {
			return nil, err
		}
		for _, agent := range page {
			if !agent.Enabled || (agent.WorkspaceID != nil && *agent.WorkspaceID != "" && *agent.WorkspaceID != workspaceID) {
				continue
			}
			if entry, ok := missionAgent(agent); ok {
				agents = append(agents, entry)
			}
		}
		if len(page) < runtimetypes.MAXLIMIT {
			break
		}
		last := page[len(page)-1]
		cursor, afterID = &last.CreatedAt, last.ID
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].Name < agents[j].Name })
	return agents, nil
}

func ChainGrantsMissionTools(chain *taskengine.TaskChainDefinition) bool {
	if chain == nil {
		return false
	}
	for _, task := range chain.Tasks {
		if task.ExecuteConfig == nil || len(task.ExecuteConfig.Tools) == 0 {
			continue
		}
		if slices.Contains(task.ExecuteConfig.Tools, missiontools.ToolsProviderName) {
			return true
		}
	}
	return false
}

func WithMissionCapability(agents []*runtimetypes.Agent) []*runtimetypes.Agent {
	for _, a := range agents {
		if a != nil {
			a.MissionCapable = MissionCapable(a)
		}
	}
	return agents
}
