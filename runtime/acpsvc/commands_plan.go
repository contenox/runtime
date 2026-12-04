package acpsvc

import (
	"fmt"
	"strings"

	"github.com/contenox/runtime/runtime/missiontools"
)

const missionStartTool = missiontools.ToolsProviderName + "." + missiontools.ToolNameStartMission

const planCommandName = "plan"

const planUsageLine = "usage: /plan <what you want done>"

func parsePlanCommand(input string) (string, bool) {
	name, args, ok := parseCommand(input)
	if !ok || name != planCommandName {
		return "", false
	}
	return strings.TrimSpace(args), true
}

func planPreamble(goal string) string {
	return fmt.Sprintf(`Plan the following work, then carry it out one step at a time using subagents.

GOAL: %s

Run it like this:

1. State the plan first: a short, ordered list of steps. Each step must be one self-contained unit of work - something a fresh agent could do knowing nothing but what you write down.
2. Work through the steps IN ORDER. For each one, choose the agent whose description fits the work. Call %s with its "agent" name and an "intent" that fully describes that step. You can omit "agent" to use the configured default. The subagent shares none of this conversation: restate the goal, the exact paths, and what a finished step looks like.
3. Read each subagent's reports when it returns. If it landed, move to the next step. If it derailed or got stuck, STOP and tell me what happened - do not push on past a failed step.
4. When every step is done, summarise what actually changed.

Run the steps as subagents rather than doing them yourself. If a step turns out to be trivial or already done, say so and skip it rather than starting a subagent for nothing.`, goal, missionStartTool)
}

func planPreambleForMissingFleet() error {
	return fmt.Errorf("/plan needs subagents, which this session cannot start: it requires a configured model and the in-process fleet. Configure a provider and model with `contenox-runtime setup`, then run /plan from an editor session that hosts the fleet")
}
