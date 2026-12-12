package acpsvc

import (
	"context"
	"testing"
	"time"

	"github.com/contenox/runtime/libacp"
	"github.com/contenox/runtime/runtime/hitlservice"
	"github.com/contenox/runtime/runtime/nativeturn"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/stretchr/testify/require"
)

func TestExplicitStopRetiresOnlyTheTurnApproval(t *testing.T) {
	h := newOracleHarness(t, oracleTestPolicyHumanOnly, &fakeOracle{})
	reg := nativeturn.New(nativeturn.Config{})
	defer reg.Close()
	h.tr.deps.NativeTurns = reg
	hold := make(chan struct{})
	defer close(hold)
	h.lc.holdPermissions(hold)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	sid := h.askCtx.Value(runtimetypes.SessionIDContextKey)
	turn, _, err := reg.Start(h.session, func(turnCtx context.Context, _ func(context.Context, libacp.SessionNotification)) nativeturn.Result {
		askCtx := context.WithValue(turnCtx, runtimetypes.SessionIDContextKey, sid)
		allowed, err := h.router.AskApproval(askCtx, hitlservice.ApprovalRequest{
			ToolsName: "fixture", ToolName: "preview", ToolCallID: "test-stop", PolicyName: "hitl-policy-default.json",
		})
		if allowed {
			t.Error("a stopped turn must not receive permission")
		}
		return nativeturn.Result{Err: err}
	}, newNativeTurnViewer(h.tr, h.session))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return permissionRequestCount(h.lc) == 1 }, 3*time.Second, 10*time.Millisecond)
	rows, err := h.store.ListHITLApprovals(ctx, runtimetypes.HITLApprovalPending, nil, 20)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	id := rows[0].ID
	other, err := h.svc.OpenApproval(h.askCtx, hitlservice.ApprovalRequest{
		ToolsName: "fixture", ToolName: "preview", ToolCallID: "different-request", PolicyName: "hitl-policy-default.json",
	}, taskengine.NoopTaskEventSink{})
	require.NoError(t, err)
	defer other.Close()
	require.NotEqual(t, id, other.ID)
	require.NoError(t, h.tr.Cancel(ctx, libacp.CancelNotification{SessionID: h.session}))
	_, ok := turn.Await(ctx)
	require.True(t, ok)
	row, err := h.store.GetHITLApproval(ctx, id)
	require.NoError(t, err)
	require.Equal(t, runtimetypes.HITLApprovalDenied, row.State)
	require.Contains(t, string(row.Resolution), "cancelled")
	require.ErrorIs(t, h.svc.Respond(ctx, id, true), hitlservice.ErrApprovalAlreadyResolved)
	remaining, err := h.store.GetHITLApproval(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, runtimetypes.HITLApprovalPending, remaining.State)
}
