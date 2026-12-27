package delivery_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only the direct integration commands are expected here. The CLI journeys
// own packaging, synchronization and durable publication.
type integrationFacts struct {
	delivery.DirectGit
	ref, remote      string
	refs, trees      map[string]string
	ancestor         string
	dirty            bool
	pushes, forwards int
	pushedBranch     string
	ambiguousPushErr error
}

func (*integrationFacts) CheckRefFormat(context.Context, string, string) error       { return nil }
func (*integrationFacts) WorktreeRoot(_ context.Context, dir string) (string, error) { return dir, nil }
func (g *integrationFacts) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return gitmeta.CheckoutIdentity{Ref: g.ref, Commit: g.refs[g.ref]}, nil
}

func (g *integrationFacts) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return g.dirty, nil
}

func (g *integrationFacts) CommitTree(_ context.Context, _, commit string) (string, error) {
	return g.trees[commit], nil
}

func (g *integrationFacts) FetchDestination(context.Context, string, string) (string, error) {
	return g.remote, nil
}

func (g *integrationFacts) ObserveRemoteBranch(context.Context, string, string) (string, error) {
	return g.remote, nil
}

func (g *integrationFacts) Contains(_ context.Context, _, tip, ancestor string) (bool, error) {
	return tip == ancestor || (tip == g.refs["refs/heads/task"] && ancestor == g.ancestor), nil
}

func (g *integrationFacts) LocalBranchExists(_ context.Context, _, branch string) (bool, error) {
	_, ok := g.refs["refs/heads/"+branch]
	return ok, nil
}

func (g *integrationFacts) Resolve(_ context.Context, _, ref string) (string, error) {
	return g.refs[ref], nil
}

func (g *integrationFacts) CheckoutTrackingBranch(_ context.Context, _, branch string) error {
	g.ref = "refs/heads/" + branch
	return nil
}

func (g *integrationFacts) HeadCommit(context.Context, string) (string, error) {
	return g.refs[g.ref], nil
}

func (g *integrationFacts) FastForward(_ context.Context, _, _, commit string) error {
	g.forwards++
	g.refs[g.ref] = commit
	return nil
}

func (g *integrationFacts) PushExactCommit(_ context.Context, _, branch, commit string) (string, error) {
	g.pushes++
	g.pushedBranch = branch
	g.remote = commit
	return g.remote, g.ambiguousPushErr
}

const (
	taskRef = "refs/heads/task"
	destRef = "refs/heads/release"
)

func directIntegrationFixture() (*integrationFacts, delivery.DirectIntegrationRequest) {
	const dir = "/fixture/repo"
	parent := strings.Repeat("a", 40)
	source := revision.Record{Commit: strings.Repeat("c", 40), Tree: strings.Repeat("d", 40)}
	return &integrationFacts{
		ref: taskRef, remote: parent, ancestor: parent,
		refs:  map[string]string{taskRef: source.Commit, destRef: parent},
		trees: map[string]string{source.Commit: source.Tree, parent: strings.Repeat("e", 40)},
	}, delivery.DirectIntegrationRequest{
		Repository: task.Repository{Path: dir}, Directory: dir,
		Branch: "task", Destination: "release", DestinationCommit: parent, Source: source,
	}
}

type integrationCase struct {
	*integrationFacts
	req    delivery.DirectIntegrationRequest
	result revision.Record
}

func TestDirectIntegrationPreservesUnapprovedLocalAndRemoteHistory(t *testing.T) {
	other := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, want string
		push       bool
		change     func(*integrationCase)
	}{
		{"unsafe at", "safe Git branch name", false, func(c *integrationCase) { c.req.Destination = "@" }},
		{"unsafe HEAD", "safe Git branch name", false, func(c *integrationCase) { c.req.Destination = "HEAD" }},
		{"same branch", "is the task branch", false, func(c *integrationCase) { c.req.Destination = c.req.Branch }},
		{"wrong synchronized tree", "synchronized public checkout changed", false, func(c *integrationCase) { c.req.Source.Tree = c.trees[c.req.DestinationCommit] }},
		{"destination moved before integration", "destination advanced after sync", false, func(c *integrationCase) { c.remote = other }},
		{"unmerged destination", "does not contain the recorded destination", false, func(c *integrationCase) { c.ancestor = other }},
		{"unrelated local commit before preparation", "local destination has unrecorded work", false, func(c *integrationCase) { c.refs[destRef] = other }},
		{"reset prepared destination", "differs from recorded integration", true, func(c *integrationCase) { c.refs[destRef] = c.req.DestinationCommit }},
		{"unrelated local commit after preparation", "differs from recorded integration", true, func(c *integrationCase) { c.refs[destRef] = other }},
		{"same-tree substitution", "differs from the synchronized task commit", true, func(c *integrationCase) {
			c.result.Commit = other
			c.refs[destRef] = other
			c.trees[other] = c.result.Tree
		}},
		{"wrong recorded tree after delivery", "differs from the synchronized task commit or tree", true, func(c *integrationCase) {
			c.result.Tree = c.trees[c.req.DestinationCommit]
			c.remote = c.req.Source.Commit
		}},
		{"wrong native tree", "tree differs from the synchronized task tree", true, func(c *integrationCase) { c.trees[c.req.Source.Commit] = c.trees[c.req.DestinationCommit] }},
		{"destination moved before push", "destination advanced after synchronization", true, func(c *integrationCase) { c.remote = other }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, req := directIntegrationFixture()
			result := req.Source
			g.trees[other] = g.trees[req.DestinationCommit]
			if tc.push {
				g.ref = destRef
				g.refs[destRef] = result.Commit
			}
			c := &integrationCase{g, req, result}
			tc.change(c)
			before, ref, remote := maps.Clone(g.refs), g.ref, g.remote

			var err error
			if tc.push {
				_, err = delivery.PushDirectIntegration(t.Context(), g, c.req, c.result)
			} else {
				_, err = delivery.PrepareDirectIntegration(t.Context(), g, c.req)
			}

			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, before, g.refs)
			assert.Equal(t, ref, g.ref)
			assert.Equal(t, remote, g.remote)
			assert.Zero(t, g.forwards)
			assert.Zero(t, g.pushes)
		})
	}
}

func TestDirectIntegrationRetriesReusePreparedAndDeliveredTips(t *testing.T) {
	for _, tc := range []struct {
		name             string
		writes           int
		ambiguousPushErr error
		firstPushStatus  delivery.DirectDestinationPush
	}{
		{name: "identical tips", writes: 0, firstPushStatus: delivery.DirectDestinationConfirmed},
		{name: "advance release", writes: 1, firstPushStatus: delivery.DirectDestinationPushed},
		{name: "ambiguous push reconciled", writes: 1, ambiguousPushErr: errors.New("connection reset after push"), firstPushStatus: delivery.DirectDestinationConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g, req := directIntegrationFixture()
			g.ambiguousPushErr = tc.ambiguousPushErr
			if tc.writes == 0 {
				g.remote = req.Source.Commit
				req.DestinationCommit = req.Source.Commit
				g.refs[destRef] = req.Source.Commit
			}

			for range 2 {
				result, err := delivery.PrepareDirectIntegration(ctx, g, req)
				require.NoError(t, err)
				assert.Equal(t, req.Source, result)
				assert.Equal(t, req.DestinationCommit, g.remote)
				assert.Zero(t, g.pushes)
				assert.Equal(t, destRef, g.ref)
				assert.Equal(t, req.Source.Commit, g.refs[destRef])
			}
			for attempt := range 2 {
				delivered, err := delivery.PushDirectIntegration(ctx, g, req, req.Source)
				require.NoError(t, err)
				assert.Equal(t, req.Source, delivered.Revision)
				wantStatus := delivery.DirectDestinationConfirmed
				if attempt == 0 {
					wantStatus = tc.firstPushStatus
				}
				assert.Equal(t, wantStatus, delivered.Status)
				g.dirty = true // Later edits do not invalidate observed delivery.
			}
			assert.Equal(t, req.Source.Commit, g.remote)
			assert.Equal(t, req.Source.Commit, g.refs[taskRef])
			assert.Equal(t, tc.writes, g.forwards)
			assert.Equal(t, tc.writes, g.pushes)
			if tc.writes > 0 {
				assert.Equal(t, "release", g.pushedBranch)
			}
		})
	}
}
